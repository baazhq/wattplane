// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager_test

import (
	"context"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres/postgrestest"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// _t0 is when every test's clock starts. Postgres keeps microseconds, so
// test times carry nothing finer.
var _t0 = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

// clock is a clock tests move by hand.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// harness is an inventory manager on its own database, reached over gRPC the
// way real callers reach it.
type harness struct {
	clock   *clock
	agent   inventoryv1.AgentServiceClient
	control inventoryv1.ControlServiceClient
	query   inventoryv1.QueryServiceClient
	recs    inventoryv1.RecommendationServiceClient
	sets    inventoryv1.SettingsServiceClient
	runs    inventoryv1.RunServiceClient
	sites   inventoryv1.SiteServiceClient
	// budgets carries the budget token.
	budgets inventoryv1.BudgetServiceClient
	// dial makes another connection to the same server.
	dial func(t *testing.T, opts ...grpc.DialOption) *grpc.ClientConn
}

// _agentToken is the token the harness's agent calls carry: the server's
// Config.AgentToken.
const _agentToken = "wp_test-agent-token"

// _budgetToken is the server's Config.BudgetToken.
const _budgetToken = "test-budget-token"

func newHarness(t *testing.T) *harness {
	t.Helper()

	store := postgrestest.Open(t)
	clk := &clock{now: _t0}

	inv := inventorymanager.New(store, inventorymanager.Config{Now: clk.Now, AgentToken: _agentToken, BudgetToken: _budgetToken})
	srv := grpc.NewServer(grpc.UnaryInterceptor(inv.Interceptor()))
	inv.Register(srv)
	lis := bufconn.Listen(1 << 20)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		<-done
	})

	dial := func(t *testing.T, opts ...grpc.DialOption) *grpc.ClientConn {
		t.Helper()
		opts = append([]grpc.DialOption{
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		}, opts...)
		conn, err := grpc.NewClient("passthrough:///inventory", opts...)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	conn := dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(_agentToken)))

	return &harness{
		clock:   clk,
		agent:   inventoryv1.NewAgentServiceClient(conn),
		control: inventoryv1.NewControlServiceClient(conn),
		query:   inventoryv1.NewQueryServiceClient(conn),
		recs:    inventoryv1.NewRecommendationServiceClient(conn),
		sets:    inventoryv1.NewSettingsServiceClient(conn),
		runs:    inventoryv1.NewRunServiceClient(conn),
		sites:   inventoryv1.NewSiteServiceClient(conn),
		budgets: inventoryv1.NewBudgetServiceClient(dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(_budgetToken)))),
		dial:    dial,
	}
}

func gpuInfo(uuid string, index int32) *inventoryv1.GpuInfo {
	return &inventoryv1.GpuInfo{
		Uuid:           uuid,
		Index:          index,
		Model:          "Test GPU 300W",
		PciBusId:       "0000:01:00.0",
		MemoryBytes:    24 << 30,
		MinLimitMw:     100_000,
		MaxLimitMw:     300_000,
		DefaultLimitMw: 300_000,
		SafeLimitMw:    120_000,
		SlowdownTempC:  90,
	}
}

// register registers a node with one GPU per UUID.
func (h *harness) register(t *testing.T, cluster, name string, uuids ...string) {
	t.Helper()
	req := &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{
			Cluster:       cluster,
			Name:          name,
			Labels:        map[string]string{"zone": "a"},
			KernelVersion: "6.8.0",
			DriverVersion: "550.54",
			AgentVersion:  "test",
			BasePowerMw:   200_000,
		},
	}
	for i, u := range uuids {
		req.Gpus = append(req.Gpus, gpuInfo(u, int32(i)))
	}
	if _, err := h.agent.RegisterNode(context.Background(), req); err != nil {
		t.Fatalf("register %s/%s: %v", cluster, name, err)
	}
}

func (h *harness) listNodes(t *testing.T, includeRemoved bool) []*inventoryv1.Node {
	t.Helper()
	resp, err := h.query.ListNodes(context.Background(),
		&inventoryv1.ListNodesRequest{IncludeRemovedGpus: includeRemoved})
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	return resp.GetNodes()
}

func (h *harness) snapshot(t *testing.T) *inventoryv1.GetClusterSnapshotResponse {
	t.Helper()
	resp, err := h.control.GetClusterSnapshot(context.Background(), &inventoryv1.GetClusterSnapshotRequest{})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return resp
}

func goodReading(at time.Time) *inventoryv1.SupplyReading {
	return &inventoryv1.SupplyReading{
		ReadAt:         timestamppb.New(at),
		AvailableNowMw: 5_000_000,
		PvMw:           4_000_000,
		BatteryMw:      -500_000,
		LoadMw:         1_200_000,
		RatedAcMw:      10_000_000,
		MaxDischargeMw: 6_000_000,
		MinSocPct:      62.5,
		MaxReservePct:  20,
		Inverters: []*inventoryv1.InverterReading{
			{
				Inverter:       "inverter-a:502",
				ReadAt:         timestamppb.New(at.Add(-100 * time.Millisecond)),
				BatteryState:   inventoryv1.BatteryState_BATTERY_STATE_CHARGING,
				PvMw:           2_500_000,
				BatteryMw:      -500_000,
				LoadMw:         700_000,
				SocPct:         62.5,
				ReservePct:     20,
				RatedAcMw:      5_000_000,
				CapacityWh:     13_500,
				MaxChargeMw:    3_000_000,
				MaxDischargeMw: 3_000_000,
			},
			{
				Inverter:       "inverter-b:502",
				BatteryState:   inventoryv1.BatteryState_BATTERY_STATE_FULL,
				PvMw:           1_500_000,
				LoadMw:         500_000,
				SocPct:         100,
				ReservePct:     10,
				RatedAcMw:      5_000_000,
				CapacityWh:     13_500,
				MaxChargeMw:    3_000_000,
				MaxDischargeMw: 3_000_000,
			},
		},
	}
}

func (h *harness) recordReading(t *testing.T, r *inventoryv1.SupplyReading) int64 {
	t.Helper()
	resp, err := h.control.RecordSupplyReading(context.Background(),
		&inventoryv1.RecordSupplyReadingRequest{Reading: r})
	if err != nil {
		t.Fatalf("record supply reading: %v", err)
	}
	if resp.GetSupplyReadingId() <= 0 {
		t.Fatalf("supply reading id = %d, want positive", resp.GetSupplyReadingId())
	}
	return resp.GetSupplyReadingId()
}

func (h *harness) recordDecisions(t *testing.T, decisions ...*inventoryv1.Decision) {
	t.Helper()
	_, err := h.control.RecordDecisions(context.Background(),
		&inventoryv1.RecordDecisionsRequest{Decisions: decisions})
	if err != nil {
		t.Fatalf("record decisions: %v", err)
	}
}

func (h *harness) listDecisions(t *testing.T, req *inventoryv1.ListDecisionsRequest) *inventoryv1.ListDecisionsResponse {
	t.Helper()
	resp, err := h.query.ListDecisions(context.Background(), req)
	if err != nil {
		t.Fatalf("list decisions: %v", err)
	}
	return resp
}

func (h *harness) report(t *testing.T, req *inventoryv1.ReportSamplesRequest) *inventoryv1.ReportSamplesResponse {
	t.Helper()
	resp, err := h.agent.ReportSamples(context.Background(), req)
	if err != nil {
		t.Fatalf("report samples: %v", err)
	}
	return resp
}

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if got := status.Code(err); got != want {
		t.Errorf("status = %s (%v), want %s", got, err, want)
	}
}

func gpuUUIDs(n *inventoryv1.Node) []string {
	var out []string
	for _, g := range n.GetGpus() {
		out = append(out, g.GetInfo().GetUuid())
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRegisterNodeStoresNodeAndGPUs(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	req := &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{
			Cluster:       "c1",
			Name:          "node-1",
			Labels:        map[string]string{"zone": "a", "rack": "7"},
			KernelVersion: "6.8.0",
			DriverVersion: "550.54",
			AgentVersion:  "0.1.0",
			BasePowerMw:   200_000,
		},
		Gpus: []*inventoryv1.GpuInfo{gpuInfo("GPU-b", 1), gpuInfo("GPU-a", 0)},
	}
	resp, err := h.agent.RegisterNode(ctx, req)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if got := resp.GetReportInterval().AsDuration(); got != inventorymanager.DefaultReportInterval {
		t.Errorf("report interval = %s, want %s", got, inventorymanager.DefaultReportInterval)
	}

	nodes := h.listNodes(t, false)
	if len(nodes) != 1 {
		t.Fatalf("got %d nodes, want 1", len(nodes))
	}
	n := nodes[0]
	if !proto.Equal(n.GetInfo(), req.GetNode()) {
		t.Errorf("node info = %v, want %v", n.GetInfo(), req.GetNode())
	}
	if n.GetStatus() != inventoryv1.NodeStatus_NODE_STATUS_LIVE {
		t.Errorf("status = %s, want live", n.GetStatus())
	}
	if !n.GetRegisteredAt().AsTime().Equal(_t0) || !n.GetLastSeenAt().AsTime().Equal(_t0) {
		t.Errorf("registered at %s, last seen %s, want both %s",
			n.GetRegisteredAt().AsTime(), n.GetLastSeenAt().AsTime(), _t0)
	}

	// GPUs come back in index order, whatever order they were sent in.
	if len(n.GetGpus()) != 2 {
		t.Fatalf("got %d gpus, want 2", len(n.GetGpus()))
	}
	for i, want := range []*inventoryv1.GpuInfo{req.GetGpus()[1], req.GetGpus()[0]} {
		g := n.GetGpus()[i]
		if !proto.Equal(g.GetInfo(), want) {
			t.Errorf("gpu %d info = %v, want %v", i, g.GetInfo(), want)
		}
		if g.GetSample() != nil || g.GetSampledAt() != nil {
			t.Errorf("gpu %d has a sample before any report", i)
		}
		if g.GetDesiredLimitMw() != 0 || g.GetDesiredLimitSetAt() != nil {
			t.Errorf("gpu %d has a wanted limit before any decision", i)
		}
	}
}

func TestRegisterNodeReplacesEarlierRegistration(t *testing.T) {
	h := newHarness(t)

	h.register(t, "c1", "node-1", "GPU-a", "GPU-b")
	h.clock.Advance(time.Minute)
	removedAt := h.clock.Now()
	h.register(t, "c1", "node-1", "GPU-a")

	// The controller no longer sees the missing GPU.
	snap := h.snapshot(t)
	if got := gpuUUIDs(snap.GetNodes()[0]); !equalStrings(got, []string{"GPU-a"}) {
		t.Errorf("snapshot gpus = %v, want [GPU-a]", got)
	}
	if got := gpuUUIDs(h.listNodes(t, false)[0]); !equalStrings(got, []string{"GPU-a"}) {
		t.Errorf("listed gpus = %v, want [GPU-a]", got)
	}

	// It is marked, not deleted.
	all := h.listNodes(t, true)[0]
	if got := gpuUUIDs(all); !equalStrings(got, []string{"GPU-a", "GPU-b"}) {
		t.Fatalf("gpus with removed = %v, want [GPU-a GPU-b]", got)
	}
	if all.GetGpus()[0].GetRemovedAt() != nil {
		t.Error("GPU-a is marked removed")
	}
	if got := all.GetGpus()[1].GetRemovedAt(); got == nil || !got.AsTime().Equal(removedAt) {
		t.Errorf("GPU-b removed at %v, want %s", got, removedAt)
	}
	if !all.GetRegisteredAt().AsTime().Equal(removedAt) {
		t.Errorf("registered at %s, want the later registration %s", all.GetRegisteredAt().AsTime(), removedAt)
	}

	// It comes back when the node lists it again.
	h.register(t, "c1", "node-1", "GPU-a", "GPU-b")
	back := h.listNodes(t, false)[0]
	if got := gpuUUIDs(back); !equalStrings(got, []string{"GPU-a", "GPU-b"}) {
		t.Fatalf("gpus after return = %v, want [GPU-a GPU-b]", got)
	}
	if back.GetGpus()[1].GetRemovedAt() != nil {
		t.Error("GPU-b is still marked removed after it returned")
	}
}

func TestNodesAreIdentifiedByClusterAndName(t *testing.T) {
	h := newHarness(t)

	h.register(t, "c2", "node-1", "GPU-c2")
	h.register(t, "c1", "node-1", "GPU-c1")

	nodes := h.listNodes(t, false)
	if len(nodes) != 2 {
		t.Fatalf("got %d nodes, want 2: the same name in two clusters is two nodes", len(nodes))
	}
	// Ordered by cluster, then name.
	for i, want := range []struct{ cluster, gpu string }{{"c1", "GPU-c1"}, {"c2", "GPU-c2"}} {
		if got := nodes[i].GetInfo().GetCluster(); got != want.cluster {
			t.Errorf("node %d cluster = %q, want %q", i, got, want.cluster)
		}
		if got := gpuUUIDs(nodes[i]); !equalStrings(got, []string{want.gpu}) {
			t.Errorf("node %d gpus = %v, want [%s]", i, got, want.gpu)
		}
	}

	// A report reaches only the node of its own cluster.
	h.clock.Advance(10 * time.Second)
	h.report(t, &inventoryv1.ReportSamplesRequest{Cluster: "c2", NodeName: "node-1"})
	nodes = h.listNodes(t, false)
	if nodes[0].GetStatus() != inventoryv1.NodeStatus_NODE_STATUS_STALE {
		t.Errorf("c1/node-1 status = %s, want stale", nodes[0].GetStatus())
	}
	if nodes[1].GetStatus() != inventoryv1.NodeStatus_NODE_STATUS_LIVE {
		t.Errorf("c2/node-1 status = %s, want live", nodes[1].GetStatus())
	}
}

func TestGPUKeepsHistoryWhenItMovesNodes(t *testing.T) {
	h := newHarness(t)

	h.register(t, "c1", "node-1", "GPU-a", "GPU-b")
	h.recordDecisions(t, &inventoryv1.Decision{GpuUuid: "GPU-b", NewLimitMw: 150_000, Reason: "supply_follow"})

	// GPU-b is fitted to another node, which registers it.
	h.register(t, "c1", "node-2", "GPU-b")

	nodes := h.listNodes(t, false)
	if got := gpuUUIDs(nodes[0]); !equalStrings(got, []string{"GPU-a"}) {
		t.Errorf("node-1 gpus = %v, want [GPU-a]", got)
	}
	if got := gpuUUIDs(nodes[1]); !equalStrings(got, []string{"GPU-b"}) {
		t.Fatalf("node-2 gpus = %v, want [GPU-b]", got)
	}
	if got := nodes[1].GetGpus()[0].GetDesiredLimitMw(); got != 150_000 {
		t.Errorf("wanted limit after the move = %d, want 150000", got)
	}

	// The old decision still says where the GPU was at the time.
	decisions := h.listDecisions(t, &inventoryv1.ListDecisionsRequest{GpuUuid: "GPU-b"}).GetDecisions()
	if len(decisions) != 1 || decisions[0].GetNodeName() != "node-1" {
		t.Errorf("decisions = %v, want one on node-1", decisions)
	}

	// node-1 registering again without it does not disturb it on node-2.
	h.register(t, "c1", "node-1", "GPU-a")
	if got := gpuUUIDs(h.listNodes(t, false)[1]); !equalStrings(got, []string{"GPU-b"}) {
		t.Errorf("node-2 gpus = %v, want [GPU-b]", got)
	}
}

func TestReportSamplesStoresLatestSample(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a", "GPU-b")

	h.clock.Advance(2 * time.Second)
	sampledAt := h.clock.Now().Add(-50 * time.Millisecond)
	sample := &inventoryv1.GpuSample{
		Uuid:            "GPU-a",
		PowerDrawMw:     180_500,
		EnforcedLimitMw: 200_000,
		GpuTempC:        71,
		MemTempC:        68,
		UtilizationPct:  93.5,
		// The largest value NVML's unsigned 64-bit counter can hold.
		EnergyMj: math.MaxUint64,
	}
	resp := h.report(t, &inventoryv1.ReportSamplesRequest{
		Cluster:   "c1",
		NodeName:  "node-1",
		SampledAt: timestamppb.New(sampledAt),
		Samples:   []*inventoryv1.GpuSample{sample},
	})
	if resp.GetRegisterRequired() {
		t.Error("register required for a registered node")
	}

	n := h.listNodes(t, false)[0]
	if !n.GetLastSeenAt().AsTime().Equal(h.clock.Now()) {
		t.Errorf("last seen at %s, want %s", n.GetLastSeenAt().AsTime(), h.clock.Now())
	}
	a, b := n.GetGpus()[0], n.GetGpus()[1]
	if !proto.Equal(a.GetSample(), sample) {
		t.Errorf("GPU-a sample = %v, want %v", a.GetSample(), sample)
	}
	if !a.GetSampledAt().AsTime().Equal(sampledAt) {
		t.Errorf("GPU-a sampled at %s, want %s", a.GetSampledAt().AsTime(), sampledAt)
	}
	if b.GetSample() != nil {
		t.Errorf("GPU-b has a sample, but none was reported: %v", b.GetSample())
	}

	// A later report overwrites; only the latest is kept.
	h.clock.Advance(2 * time.Second)
	sample.PowerDrawMw = 99_000
	sample.EnergyMj = 12_345
	h.report(t, &inventoryv1.ReportSamplesRequest{
		Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{sample},
	})
	a = h.listNodes(t, false)[0].GetGpus()[0]
	if !proto.Equal(a.GetSample(), sample) {
		t.Errorf("GPU-a sample after second report = %v, want %v", a.GetSample(), sample)
	}
	// With no sampled_at, the inventory manager's clock is used.
	if !a.GetSampledAt().AsTime().Equal(h.clock.Now()) {
		t.Errorf("GPU-a sampled at %s, want %s", a.GetSampledAt().AsTime(), h.clock.Now())
	}
}

func TestNodeGoesStaleWhenReportsStop(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a")

	status := func() inventoryv1.NodeStatus {
		t.Helper()
		return h.snapshot(t).GetNodes()[0].GetStatus()
	}

	h.clock.Advance(inventorymanager.DefaultStaleAfter)
	if got := status(); got != inventoryv1.NodeStatus_NODE_STATUS_LIVE {
		t.Errorf("status at the stale window = %s, want live", got)
	}
	h.clock.Advance(time.Millisecond)
	if got := status(); got != inventoryv1.NodeStatus_NODE_STATUS_STALE {
		t.Errorf("status past the stale window = %s, want stale", got)
	}

	// The node is still in the snapshot, and a report brings it back.
	h.report(t, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1"})
	if got := status(); got != inventoryv1.NodeStatus_NODE_STATUS_LIVE {
		t.Errorf("status after a report = %s, want live", got)
	}
	if snap := h.snapshot(t); !snap.GetCapturedAt().AsTime().Equal(h.clock.Now()) {
		t.Errorf("captured at %s, want %s", snap.GetCapturedAt().AsTime(), h.clock.Now())
	}
}

func TestReportSamplesAsksUnknownNodeToRegister(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a")
	h.recordReading(t, goodReading(h.clock.Now()))
	h.recordDecisions(t, &inventoryv1.Decision{GpuUuid: "GPU-a", NewLimitMw: 150_000, Reason: "supply_follow"})

	// Right name, wrong cluster: not a node the inventory knows.
	resp := h.report(t, &inventoryv1.ReportSamplesRequest{
		Cluster: "c9", NodeName: "node-1",
		Samples: []*inventoryv1.GpuSample{{Uuid: "GPU-a", PowerDrawMw: 1}},
	})
	if !resp.GetRegisterRequired() {
		t.Error("register not required for an unknown node")
	}
	if len(resp.GetLimits()) != 0 || resp.GetLimitsValidFor().AsDuration() != 0 {
		t.Errorf("unknown node got limits %v valid for %s, want none",
			resp.GetLimits(), resp.GetLimitsValidFor().AsDuration())
	}
	if h.listNodes(t, false)[0].GetGpus()[0].GetSample() != nil {
		t.Error("a sample from an unknown node was stored")
	}
}

func TestReportSamplesAsksToRegisterForUnknownGPU(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a")
	h.register(t, "c1", "node-2", "GPU-other")

	for _, stray := range []string{"GPU-new", "GPU-other"} {
		resp := h.report(t, &inventoryv1.ReportSamplesRequest{
			Cluster: "c1", NodeName: "node-1",
			Samples: []*inventoryv1.GpuSample{
				{Uuid: "GPU-a", PowerDrawMw: 111_000},
				{Uuid: stray, PowerDrawMw: 222_000},
			},
		})
		if !resp.GetRegisterRequired() {
			t.Errorf("register not required after a sample for %s", stray)
		}
	}

	nodes := h.listNodes(t, false)
	// The known GPU's sample is stored all the same.
	if got := nodes[0].GetGpus()[0].GetSample().GetPowerDrawMw(); got != 111_000 {
		t.Errorf("GPU-a power draw = %d, want 111000", got)
	}
	// A node cannot write a sample onto another node's GPU.
	if nodes[1].GetGpus()[0].GetSample() != nil {
		t.Error("node-1 stored a sample on node-2's GPU")
	}
}

func TestLimitsReachAgentAndExpire(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a", "GPU-b", "GPU-gone")
	h.register(t, "c1", "node-2", "GPU-c")
	req := &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1"}

	// Before the controller has run there is nothing to apply.
	resp := h.report(t, req)
	if len(resp.GetLimits()) != 0 || resp.GetLimitsValidFor().AsDuration() != 0 {
		t.Errorf("before any decision: limits %v valid for %s, want none",
			resp.GetLimits(), resp.GetLimitsValidFor().AsDuration())
	}

	// One controller tick: reading, then decisions.
	id := h.recordReading(t, goodReading(h.clock.Now()))
	h.recordDecisions(t,
		&inventoryv1.Decision{GpuUuid: "GPU-a", NewLimitMw: 150_000, Reason: "supply_follow", SupplyReadingId: id},
		&inventoryv1.Decision{GpuUuid: "GPU-gone", NewLimitMw: 160_000, Reason: "supply_follow", SupplyReadingId: id},
		&inventoryv1.Decision{GpuUuid: "GPU-c", NewLimitMw: 170_000, Reason: "supply_follow", SupplyReadingId: id},
	)
	// The node then registers without one of its GPUs.
	h.register(t, "c1", "node-1", "GPU-a", "GPU-b")

	// The agent gets its own present GPUs' limits: not GPU-b (no limit
	// decided), not GPU-gone (removed), not GPU-c (another node).
	resp = h.report(t, req)
	if len(resp.GetLimits()) != 1 ||
		resp.GetLimits()[0].GetUuid() != "GPU-a" || resp.GetLimits()[0].GetLimitMw() != 150_000 {
		t.Errorf("limits = %v, want GPU-a at 150000 only", resp.GetLimits())
	}
	if got := resp.GetLimitsValidFor().AsDuration(); got != inventorymanager.DefaultLimitsValidFor {
		t.Errorf("valid for %s right after a reading, want %s", got, inventorymanager.DefaultLimitsValidFor)
	}

	// The validity runs down while the controller is silent...
	h.clock.Advance(10 * time.Second)
	if got := h.report(t, req).GetLimitsValidFor().AsDuration(); got != 5*time.Second {
		t.Errorf("valid for %s after 10s of silence, want 5s", got)
	}
	// ...to zero, never below.
	h.clock.Advance(10 * time.Second)
	if got := h.report(t, req).GetLimitsValidFor().AsDuration(); got != 0 {
		t.Errorf("valid for %s after 20s of silence, want 0", got)
	}

	// A failed supply read is still a tick: the controller is alive and
	// renews the limits.
	h.recordReading(t, &inventoryv1.SupplyReading{Error: "modbus: timeout"})
	if got := h.report(t, req).GetLimitsValidFor().AsDuration(); got != inventorymanager.DefaultLimitsValidFor {
		t.Errorf("valid for %s after a new tick, want %s", got, inventorymanager.DefaultLimitsValidFor)
	}
}

func TestRecordSupplyReadingRoundTrip(t *testing.T) {
	h := newHarness(t)

	good := goodReading(_t0)
	goodID := h.recordReading(t, good)

	h.clock.Advance(2 * time.Second)
	// A failed read carries no numbers; stray ones are not stored. With no
	// read_at it gets the inventory manager's time.
	failedID := h.recordReading(t, &inventoryv1.SupplyReading{Error: "modbus: timeout", PvMw: 123})
	if failedID <= goodID {
		t.Errorf("ids %d then %d, want increasing", goodID, failedID)
	}

	resp, err := h.query.ListSupplyReadings(context.Background(), &inventoryv1.ListSupplyReadingsRequest{})
	if err != nil {
		t.Fatalf("list supply readings: %v", err)
	}
	if len(resp.GetReadings()) != 2 || resp.GetNextPageToken() != "" {
		t.Fatalf("got %d readings and token %q, want 2 and no token",
			len(resp.GetReadings()), resp.GetNextPageToken())
	}

	// Newest first.
	wantFailed := &inventoryv1.SupplyReading{
		Id: failedID, ReadAt: timestamppb.New(h.clock.Now()), Error: "modbus: timeout",
		RecordedAt: timestamppb.New(h.clock.Now()),
	}
	if got := resp.GetReadings()[0]; !proto.Equal(got, wantFailed) {
		t.Errorf("failed reading = %v, want %v", got, wantFailed)
	}

	wantGood := proto.Clone(good).(*inventoryv1.SupplyReading)
	wantGood.Id = goodID
	// Stored on the inventory manager's clock, which here is the read time.
	wantGood.RecordedAt = good.GetReadAt()
	// An inverter with no read time of its own gets the reading's.
	wantGood.Inverters[1].ReadAt = timestamppb.New(_t0)
	if got := resp.GetReadings()[1]; !proto.Equal(got, wantGood) {
		t.Errorf("good reading = %v, want %v", got, wantGood)
	}

	resp, err = h.query.ListSupplyReadings(context.Background(),
		&inventoryv1.ListSupplyReadingsRequest{OmitInverters: true})
	if err != nil {
		t.Fatalf("list supply readings without inverters: %v", err)
	}
	wantGood.Inverters = nil
	if got := resp.GetReadings()[1]; !proto.Equal(got, wantGood) {
		t.Errorf("good reading without inverters = %v, want %v", got, wantGood)
	}
}

func TestListSupplyReadingsPagesAndRanges(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	// Five ticks 2s apart, then two more that share the last tick's time,
	// so a page boundary can fall between rows of equal time.
	var ids []int64
	for i := range 7 {
		at := _t0.Add(time.Duration(min(i, 4)) * 2 * time.Second)
		ids = append(ids, h.recordReading(t, &inventoryv1.SupplyReading{
			ReadAt: timestamppb.New(at), AvailableNowMw: int64(i),
		}))
	}

	var got []int64
	token := ""
	pages := 0
	for {
		resp, err := h.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{
			PageSize: 3, PageToken: token, OmitInverters: true,
		})
		if err != nil {
			t.Fatalf("page %d: %v", pages+1, err)
		}
		pages++
		if len(resp.GetReadings()) > 3 {
			t.Fatalf("page %d has %d readings, want at most 3", pages, len(resp.GetReadings()))
		}
		for _, r := range resp.GetReadings() {
			got = append(got, r.GetId())
		}
		token = resp.GetNextPageToken()
		if token == "" {
			break
		}
		if pages > 7 {
			t.Fatal("paging does not end")
		}
	}
	if pages != 3 {
		t.Errorf("got %d pages, want 3", pages)
	}
	// Every row once, newest first; equal times fall back to newest id.
	want := []int64{ids[6], ids[5], ids[4], ids[3], ids[2], ids[1], ids[0]}
	if len(got) != len(want) {
		t.Fatalf("paged ids = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("paged ids = %v, want %v", got, want)
		}
	}

	// start_time is inclusive, end_time exclusive.
	resp, err := h.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{
		StartTime: timestamppb.New(_t0.Add(2 * time.Second)),
		EndTime:   timestamppb.New(_t0.Add(6 * time.Second)),
	})
	if err != nil {
		t.Fatalf("list range: %v", err)
	}
	if rs := resp.GetReadings(); len(rs) != 2 || rs[0].GetId() != ids[2] || rs[1].GetId() != ids[1] {
		t.Errorf("range returned %v, want ids %d then %d", rs, ids[2], ids[1])
	}
}

func TestRecordDecisionsStoresAuditAndWantedLimit(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a", "GPU-b")
	readingID := h.recordReading(t, goodReading(_t0))

	decidedAt := _t0.Add(300 * time.Millisecond)
	first := &inventoryv1.Decision{
		DecidedAt:       timestamppb.New(decidedAt),
		Cluster:         "c1",
		NodeName:        "node-1",
		GpuUuid:         "GPU-a",
		OldLimitMw:      300_000,
		NewLimitMw:      180_000,
		Reason:          "supply_follow",
		AvailableSiteMw: 4_800_000,
		SupplyReadingId: readingID,
	}
	// A fallback with no reading behind it, and the node left for the
	// inventory manager to fill in.
	second := &inventoryv1.Decision{
		GpuUuid:    "GPU-b",
		OldLimitMw: 300_000,
		NewLimitMw: 120_000,
		Reason:     "supply_stale",
		Stale:      true,
	}
	h.clock.Advance(time.Second)
	h.recordDecisions(t, first, second)

	// Every limit change traces to its reading.
	decisions := h.listDecisions(t, &inventoryv1.ListDecisionsRequest{}).GetDecisions()
	if len(decisions) != 2 {
		t.Fatalf("got %d decisions, want 2", len(decisions))
	}
	wantSecond := proto.Clone(second).(*inventoryv1.Decision)
	wantSecond.Id = decisions[0].GetId()
	wantSecond.DecidedAt = timestamppb.New(h.clock.Now())
	wantSecond.Cluster, wantSecond.NodeName = "c1", "node-1"
	if !proto.Equal(decisions[0], wantSecond) {
		t.Errorf("newest decision = %v, want %v", decisions[0], wantSecond)
	}
	wantFirst := proto.Clone(first).(*inventoryv1.Decision)
	wantFirst.Id = decisions[1].GetId()
	if !proto.Equal(decisions[1], wantFirst) {
		t.Errorf("oldest decision = %v, want %v", decisions[1], wantFirst)
	}
	if decisions[0].GetId() <= 0 || decisions[1].GetId() <= 0 {
		t.Errorf("decision ids %d and %d, want positive", decisions[0].GetId(), decisions[1].GetId())
	}

	// The wanted state agrees with the record.
	gpus := h.snapshot(t).GetNodes()[0].GetGpus()
	if got := gpus[0].GetDesiredLimitMw(); got != 180_000 {
		t.Errorf("GPU-a wanted limit = %d, want 180000", got)
	}
	if got := gpus[0].GetDesiredLimitSetAt().AsTime(); !got.Equal(decidedAt) {
		t.Errorf("GPU-a wanted limit set at %s, want %s", got, decidedAt)
	}
	if got := gpus[1].GetDesiredLimitMw(); got != 120_000 {
		t.Errorf("GPU-b wanted limit = %d, want 120000", got)
	}
}

func TestRecordDecisionsIsAllOrNothing(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a")
	readingID := h.recordReading(t, goodReading(_t0))
	ok := &inventoryv1.Decision{GpuUuid: "GPU-a", NewLimitMw: 180_000, Reason: "supply_follow", SupplyReadingId: readingID}

	tests := []struct {
		name string
		bad  *inventoryv1.Decision
	}{
		{
			name: "unknown gpu",
			bad:  &inventoryv1.Decision{GpuUuid: "GPU-nope", NewLimitMw: 1, Reason: "supply_follow"},
		},
		{
			name: "unknown supply reading",
			bad:  &inventoryv1.Decision{GpuUuid: "GPU-a", NewLimitMw: 1, Reason: "supply_follow", SupplyReadingId: readingID + 1000},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := h.control.RecordDecisions(context.Background(),
				&inventoryv1.RecordDecisionsRequest{Decisions: []*inventoryv1.Decision{ok, tt.bad}})
			wantCode(t, err, codes.NotFound)

			// The good decision before the bad one was not kept.
			if got := h.listDecisions(t, &inventoryv1.ListDecisionsRequest{}).GetDecisions(); len(got) != 0 {
				t.Errorf("%d decisions stored, want none", len(got))
			}
			if got := h.snapshot(t).GetNodes()[0].GetGpus()[0].GetDesiredLimitMw(); got != 0 {
				t.Errorf("wanted limit = %d, want none", got)
			}
		})
	}

	// An empty request is a tick with nothing to change.
	h.recordDecisions(t)
}

func TestListDecisionsFiltersAndPages(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a", "GPU-b")
	h.register(t, "c1", "node-2", "GPU-c")
	h.register(t, "c2", "node-1", "GPU-d")

	// Four ticks; each changes every GPU, so each tick's four decisions
	// share one time.
	gpus := []string{"GPU-a", "GPU-b", "GPU-c", "GPU-d"}
	for tick := range 4 {
		at := timestamppb.New(_t0.Add(time.Duration(tick) * 2 * time.Second))
		var batch []*inventoryv1.Decision
		for _, g := range gpus {
			batch = append(batch, &inventoryv1.Decision{
				DecidedAt: at, GpuUuid: g, NewLimitMw: int64(100_000 + tick), Reason: "supply_follow",
			})
		}
		h.recordDecisions(t, batch...)
	}

	tests := []struct {
		name string
		req  *inventoryv1.ListDecisionsRequest
		want int
	}{
		{"everything", &inventoryv1.ListDecisionsRequest{}, 16},
		{"one gpu", &inventoryv1.ListDecisionsRequest{GpuUuid: "GPU-b"}, 4},
		{"node name in every cluster", &inventoryv1.ListDecisionsRequest{NodeName: "node-1"}, 12},
		{"one node", &inventoryv1.ListDecisionsRequest{Cluster: "c1", NodeName: "node-1"}, 8},
		{"one cluster", &inventoryv1.ListDecisionsRequest{Cluster: "c1"}, 12},
		{"gpu on another node", &inventoryv1.ListDecisionsRequest{NodeName: "node-2", GpuUuid: "GPU-a"}, 0},
		{
			"time range",
			&inventoryv1.ListDecisionsRequest{
				StartTime: timestamppb.New(_t0.Add(2 * time.Second)),
				EndTime:   timestamppb.New(_t0.Add(6 * time.Second)),
			},
			8,
		},
		{
			"gpu and time range",
			&inventoryv1.ListDecisionsRequest{GpuUuid: "GPU-d", StartTime: timestamppb.New(_t0.Add(6 * time.Second))},
			1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Walk the pages three rows at a time; a boundary falls
			// inside a tick's equal times.
			tt.req.PageSize = 3
			seen := make(map[int64]bool)
			var lastAt time.Time
			var lastID int64
			for page := 0; ; page++ {
				if page > 16 {
					t.Fatal("paging does not end")
				}
				resp := h.listDecisions(t, tt.req)
				for _, d := range resp.GetDecisions() {
					if seen[d.GetId()] {
						t.Fatalf("decision %d returned twice", d.GetId())
					}
					at := d.GetDecidedAt().AsTime()
					if len(seen) > 0 && (at.After(lastAt) || (at.Equal(lastAt) && d.GetId() > lastID)) {
						t.Fatalf("decision %d at %s follows %d at %s: not newest first",
							d.GetId(), at, lastID, lastAt)
					}
					seen[d.GetId()] = true
					lastAt, lastID = at, d.GetId()
				}
				tt.req.PageToken = resp.GetNextPageToken()
				if tt.req.GetPageToken() == "" {
					break
				}
			}
			if len(seen) != tt.want {
				t.Errorf("got %d decisions, want %d", len(seen), tt.want)
			}
		})
	}
}

func TestPageSizeDefaultsAndCap(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a")

	// 1,005 decisions: more than the largest page.
	const total = 1005
	batch := make([]*inventoryv1.Decision, 0, total)
	for i := range total {
		batch = append(batch, &inventoryv1.Decision{
			DecidedAt: timestamppb.New(_t0.Add(time.Duration(i) * time.Second)),
			GpuUuid:   "GPU-a", NewLimitMw: int64(100_000 + i), Reason: "supply_follow",
		})
	}
	h.recordDecisions(t, batch...)

	tests := []struct {
		size int32
		want int
	}{
		{size: 0, want: 100},
		{size: 7, want: 7},
		{size: 1000, want: 1000},
		{size: 5000, want: 1000},
	}
	for _, tt := range tests {
		resp := h.listDecisions(t, &inventoryv1.ListDecisionsRequest{PageSize: tt.size})
		if len(resp.GetDecisions()) != tt.want {
			t.Errorf("page_size %d returned %d decisions, want %d", tt.size, len(resp.GetDecisions()), tt.want)
		}
		if resp.GetNextPageToken() == "" {
			t.Errorf("page_size %d: no next page token with rows left", tt.size)
		}
	}
}

func TestInvalidRequestsAreRejected(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.register(t, "c1", "node-1", "GPU-a")

	node := func() *inventoryv1.NodeInfo { return &inventoryv1.NodeInfo{Cluster: "c1", Name: "node-9"} }
	badTime := &timestamppb.Timestamp{Seconds: 1, Nanos: -5}

	registerNode := func(n *inventoryv1.NodeInfo, edit func(*inventoryv1.GpuInfo)) func() error {
		return func() error {
			req := &inventoryv1.RegisterNodeRequest{Node: n}
			if edit != nil {
				g := gpuInfo("GPU-x", 0)
				edit(g)
				req.Gpus = []*inventoryv1.GpuInfo{g}
			}
			_, err := h.agent.RegisterNode(ctx, req)
			return err
		}
	}
	report := func(req *inventoryv1.ReportSamplesRequest) func() error {
		return func() error {
			_, err := h.agent.ReportSamples(ctx, req)
			return err
		}
	}
	reading := func(r *inventoryv1.SupplyReading) func() error {
		return func() error {
			_, err := h.control.RecordSupplyReading(ctx, &inventoryv1.RecordSupplyReadingRequest{Reading: r})
			return err
		}
	}
	decision := func(d *inventoryv1.Decision) func() error {
		return func() error {
			_, err := h.control.RecordDecisions(ctx,
				&inventoryv1.RecordDecisionsRequest{Decisions: []*inventoryv1.Decision{d}})
			return err
		}
	}

	newReading := func(edit func(*inventoryv1.SupplyReading)) func() error {
		return func() error {
			r := goodReading(_t0)
			edit(r)
			_, err := h.control.RecordSupplyReading(ctx, &inventoryv1.RecordSupplyReadingRequest{Reading: r})
			return err
		}
	}
	tests := []struct {
		name string
		call func() error
	}{
		{"register: no node", registerNode(nil, nil)},
		{"register: no cluster", registerNode(&inventoryv1.NodeInfo{Name: "node-9"}, nil)},
		{"register: no name", registerNode(&inventoryv1.NodeInfo{Cluster: "c1"}, nil)},
		{"register: negative base power", registerNode(&inventoryv1.NodeInfo{Cluster: "c1", Name: "node-9", BasePowerMw: -1}, nil)},
		{"register: gpu without uuid", registerNode(node(), func(g *inventoryv1.GpuInfo) { g.Uuid = "" })},
		{"register: gpu without model", registerNode(node(), func(g *inventoryv1.GpuInfo) { g.Model = "" })},
		{"register: gpu with negative index", registerNode(node(), func(g *inventoryv1.GpuInfo) { g.Index = -1 })},
		{"register: gpu with negative minimum", registerNode(node(), func(g *inventoryv1.GpuInfo) { g.MinLimitMw = -1 })},
		{"register: gpu maximum below minimum", registerNode(node(), func(g *inventoryv1.GpuInfo) { g.MaxLimitMw = g.MinLimitMw - 1 })},
		{"register: gpu safe limit below minimum", registerNode(node(), func(g *inventoryv1.GpuInfo) { g.SafeLimitMw = g.MinLimitMw - 1 })},
		{"register: gpu safe limit above maximum", registerNode(node(), func(g *inventoryv1.GpuInfo) { g.SafeLimitMw = g.MaxLimitMw + 1 })},
		{"register: gpu listed twice", func() error {
			_, err := h.agent.RegisterNode(ctx, &inventoryv1.RegisterNodeRequest{
				Node: node(), Gpus: []*inventoryv1.GpuInfo{gpuInfo("GPU-x", 0), gpuInfo("GPU-x", 1)},
			})
			return err
		}},

		{"report: no cluster", report(&inventoryv1.ReportSamplesRequest{NodeName: "node-1"})},
		{"report: no node name", report(&inventoryv1.ReportSamplesRequest{Cluster: "c1"})},
		{"report: bad sample time", report(&inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1", SampledAt: badTime})},
		{"report: sample without uuid", report(&inventoryv1.ReportSamplesRequest{
			Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{{}},
		})},
		{"report: gpu sampled twice", report(&inventoryv1.ReportSamplesRequest{
			Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{{Uuid: "GPU-a"}, {Uuid: "GPU-a"}},
		})},
		{"report: utilisation not a number", report(&inventoryv1.ReportSamplesRequest{
			Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{{Uuid: "GPU-a", UtilizationPct: math.NaN()}},
		})},

		{"reading: none", reading(nil)},
		{"reading: bad time", reading(&inventoryv1.SupplyReading{ReadAt: badTime})},
		{"reading: charge level not a number", reading(&inventoryv1.SupplyReading{MinSocPct: math.Inf(1)})},
		{"reading: inverter without address", reading(&inventoryv1.SupplyReading{
			Inverters: []*inventoryv1.InverterReading{{}},
		})},
		{"reading: unknown battery state", reading(&inventoryv1.SupplyReading{
			Inverters: []*inventoryv1.InverterReading{{Inverter: "a:502", BatteryState: 42}},
		})},

		{"decision: no gpu", decision(&inventoryv1.Decision{Reason: "supply_follow"})},
		{"decision: no reason", decision(&inventoryv1.Decision{GpuUuid: "GPU-a"})},
		{"decision: negative limit", decision(&inventoryv1.Decision{GpuUuid: "GPU-a", Reason: "supply_follow", NewLimitMw: -1})},
		{"decision: negative reading id", decision(&inventoryv1.Decision{GpuUuid: "GPU-a", Reason: "supply_follow", SupplyReadingId: -1})},
		{"decision: node name without cluster", decision(&inventoryv1.Decision{GpuUuid: "GPU-a", Reason: "supply_follow", NodeName: "node-1"})},
		{"decision: cluster without node name", decision(&inventoryv1.Decision{GpuUuid: "GPU-a", Reason: "supply_follow", Cluster: "c1"})},
		{"decision: bad time", decision(&inventoryv1.Decision{GpuUuid: "GPU-a", Reason: "supply_follow", DecidedAt: badTime})},

		{"decision: unknown class", decision(&inventoryv1.Decision{GpuUuid: "GPU-a", Reason: "supply_follow", WorkloadClass: 9})},
		{"report: unknown class", report(&inventoryv1.ReportSamplesRequest{
			Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{{Uuid: "GPU-a", WorkloadClass: 9}},
		})},
		{"reading: bad site time", newReading(func(r *inventoryv1.SupplyReading) { r.SiteTime = badTime })},
		{"reading: bad site time on an inverter", newReading(func(r *inventoryv1.SupplyReading) { r.Inverters[0].SiteTime = badTime })},
		{"reading: negative night need", newReading(func(r *inventoryv1.SupplyReading) { r.NightNeedWh = proto.Float64(-1) })},
		{"reading: negative usable energy", newReading(func(r *inventoryv1.SupplyReading) { r.UsableWh = proto.Float64(-1) })},
		{"reading: usable energy not a number", newReading(func(r *inventoryv1.SupplyReading) { r.UsableWh = proto.Float64(math.NaN()) })},
		{"reading: negative battery share", newReading(func(r *inventoryv1.SupplyReading) { r.BatteryShareMw = proto.Int64(-1) })},
		{"reading: negative budget", newReading(func(r *inventoryv1.SupplyReading) { r.BudgetMw = proto.Int64(-1) })},
		{"reading: made-up budget rule", newReading(func(r *inventoryv1.SupplyReading) { r.BudgetRule = "whatever" })},

		{"list samples: negative page size", func() error {
			_, err := h.query.ListSamples(ctx, &inventoryv1.ListSamplesRequest{PageSize: -1})
			return err
		}},
		{"list samples: made-up page token", func() error {
			_, err := h.query.ListSamples(ctx, &inventoryv1.ListSamplesRequest{PageToken: "not a token"})
			return err
		}},
		{"list node power: bad start time", func() error {
			_, err := h.query.ListNodePower(ctx, &inventoryv1.ListNodePowerRequest{StartTime: badTime})
			return err
		}},
		{"list readings: negative page size", func() error {
			_, err := h.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{PageSize: -1})
			return err
		}},
		{"list readings: made-up page token", func() error {
			_, err := h.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{PageToken: "not a token"})
			return err
		}},
		{"list readings: bad start time", func() error {
			_, err := h.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{StartTime: badTime})
			return err
		}},
		{"list decisions: negative page size", func() error {
			_, err := h.query.ListDecisions(ctx, &inventoryv1.ListDecisionsRequest{PageSize: -1})
			return err
		}},
		{"list decisions: made-up page token", func() error {
			_, err := h.query.ListDecisions(ctx, &inventoryv1.ListDecisionsRequest{PageToken: "bm90LWEtdG9rZW4"})
			return err
		}},
		{"list decisions: bad end time", func() error {
			_, err := h.query.ListDecisions(ctx, &inventoryv1.ListDecisionsRequest{EndTime: badTime})
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantCode(t, tt.call(), codes.InvalidArgument)
		})
	}

	// None of it left a trace.
	nodes := h.listNodes(t, true)
	if len(nodes) != 1 || len(nodes[0].GetGpus()) != 1 || nodes[0].GetGpus()[0].GetSample() != nil {
		t.Errorf("inventory changed by rejected requests: %v", nodes)
	}
	readings, err := h.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{})
	if err != nil {
		t.Fatalf("list supply readings: %v", err)
	}
	if len(readings.GetReadings()) != 0 {
		t.Errorf("%d supply readings stored by rejected requests", len(readings.GetReadings()))
	}
	if got := h.listDecisions(t, &inventoryv1.ListDecisionsRequest{}).GetDecisions(); len(got) != 0 {
		t.Errorf("%d decisions stored by rejected requests", len(got))
	}
}

func TestNodePowerFromTheBMCReplacesTheBasePower(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	// Registered before the BMC gave a reading: the configured value.
	req := &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{
			Cluster: "c1", Name: "node-1", BasePowerMw: 200_000,
			BasePowerSource: inventoryv1.BasePowerSource_BASE_POWER_SOURCE_STATIC,
		},
		Gpus: []*inventoryv1.GpuInfo{gpuInfo("GPU-a", 0)},
	}
	if _, err := h.agent.RegisterNode(ctx, req); err != nil {
		t.Fatalf("register: %v", err)
	}
	info := h.listNodes(t, false)[0].GetInfo()
	if info.GetBasePowerMw() != 200_000 || info.GetBasePowerSource() != inventoryv1.BasePowerSource_BASE_POWER_SOURCE_STATIC ||
		info.GetTotalPowerMw() != 0 || info.GetBasePowerReadAt() != nil {
		t.Errorf("after registration: %v, want the static 200000 and no reading", info)
	}

	// A report with no reading leaves it alone.
	report := &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1"}
	if _, err := h.agent.ReportSamples(ctx, report); err != nil {
		t.Fatalf("report: %v", err)
	}
	if got := h.listNodes(t, false)[0].GetInfo().GetBasePowerMw(); got != 200_000 {
		t.Errorf("after a report with no reading: base power %d, want 200000", got)
	}

	// A report with a reading replaces it.
	readAt := _t0.Add(-3 * time.Second)
	report.NodePower = &inventoryv1.NodePower{BasePowerMw: 374_000, TotalPowerMw: 1_250_000, ReadAt: timestamppb.New(readAt)}
	if _, err := h.agent.ReportSamples(ctx, report); err != nil {
		t.Fatalf("report: %v", err)
	}
	info = h.listNodes(t, false)[0].GetInfo()
	if info.GetBasePowerMw() != 374_000 || info.GetTotalPowerMw() != 1_250_000 ||
		info.GetBasePowerSource() != inventoryv1.BasePowerSource_BASE_POWER_SOURCE_BMC ||
		!info.GetBasePowerReadAt().AsTime().Equal(readAt) {
		t.Errorf("after a reading: %v, want 374000 of 1250000 from the BMC at %s", info, readAt)
	}

	// The site controller sees the same value in its snapshot.
	snap, err := h.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if got := snap.GetNodes()[0].GetInfo().GetBasePowerMw(); got != 374_000 {
		t.Errorf("snapshot: base power %d, want 374000", got)
	}

	// A registration that carries the reading keeps it.
	req.Node.BasePowerMw, req.Node.TotalPowerMw = 380_000, 1_260_000
	req.Node.BasePowerSource = inventoryv1.BasePowerSource_BASE_POWER_SOURCE_BMC
	req.Node.BasePowerReadAt = timestamppb.New(readAt)
	if _, err := h.agent.RegisterNode(ctx, req); err != nil {
		t.Fatalf("register again: %v", err)
	}
	info = h.listNodes(t, false)[0].GetInfo()
	if !proto.Equal(info, req.GetNode()) {
		t.Errorf("after registering again: %v, want %v", info, req.GetNode())
	}
}

func TestNodePowerIsChecked(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.register(t, "c1", "node-1", "GPU-a")

	at := timestamppb.New(_t0)
	for name, p := range map[string]*inventoryv1.NodePower{
		"negative base power":  {BasePowerMw: -1, TotalPowerMw: 1, ReadAt: at},
		"negative total power": {BasePowerMw: 1, TotalPowerMw: -1, ReadAt: at},
		"no time":              {BasePowerMw: 1, TotalPowerMw: 1},
	} {
		_, err := h.agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1", NodePower: p})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: got %v, want InvalidArgument", name, err)
		}
	}
	if got := h.listNodes(t, false)[0].GetInfo().GetBasePowerMw(); got != 200_000 {
		t.Errorf("base power %d after refused reports, want 200000", got)
	}
}

// A reading carries the site's own time and the battery pacing behind the
// tick's budget. A reading without them stores NULLs: see
// TestRecordSupplyReadingRoundTrip.
func TestSupplyReadingKeepsSiteTimeAndBudget(t *testing.T) {
	h := newHarness(t)

	// The site's clock is far from the controller's: a replayed day.
	siteTime := time.Date(2000, 3, 20, 4, 0, 0, 0, time.UTC)
	paced := goodReading(_t0)
	paced.SiteTime = timestamppb.New(siteTime)
	paced.Inverters[0].SiteTime = timestamppb.New(siteTime)
	paced.UsableWh = proto.Float64(11_475.5)
	paced.BatteryShareMw = proto.Int64(1_150_000)
	paced.BudgetMw = proto.Int64(5_150_000)
	paced.BudgetRule = "night_saving"
	paced.NightNeedWh = proto.Float64(23_040)
	pacedID := h.recordReading(t, paced)

	// Zeros are values, not "unset": an empty battery has nothing usable.
	h.clock.Advance(2 * time.Second)
	empty := goodReading(h.clock.Now())
	empty.UsableWh = proto.Float64(0)
	empty.BatteryShareMw = proto.Int64(0)
	empty.BudgetMw = proto.Int64(0)
	empty.BudgetRule = "held"
	emptyID := h.recordReading(t, empty)

	// A failed read can still say what time the site's clock showed.
	h.clock.Advance(2 * time.Second)
	failedID := h.recordReading(t, &inventoryv1.SupplyReading{Error: "modbus: timeout", SiteTime: timestamppb.New(siteTime)})

	resp, err := h.query.ListSupplyReadings(context.Background(), &inventoryv1.ListSupplyReadingsRequest{})
	if err != nil {
		t.Fatalf("list supply readings: %v", err)
	}
	if len(resp.GetReadings()) != 3 {
		t.Fatalf("got %d readings, want 3", len(resp.GetReadings()))
	}

	wantFailed := &inventoryv1.SupplyReading{
		Id: failedID, ReadAt: timestamppb.New(h.clock.Now()), Error: "modbus: timeout", SiteTime: timestamppb.New(siteTime),
		RecordedAt: timestamppb.New(h.clock.Now()),
	}
	if got := resp.GetReadings()[0]; !proto.Equal(got, wantFailed) {
		t.Errorf("failed reading = %v, want %v", got, wantFailed)
	}
	wantEmpty := proto.Clone(empty).(*inventoryv1.SupplyReading)
	wantEmpty.Id = emptyID
	// Stored on the inventory manager's clock, which here is the read time.
	wantEmpty.RecordedAt = empty.GetReadAt()
	wantEmpty.Inverters[1].ReadAt = empty.GetReadAt()
	if got := resp.GetReadings()[1]; !proto.Equal(got, wantEmpty) {
		t.Errorf("reading of an empty battery = %v, want %v", got, wantEmpty)
	}
	wantPaced := proto.Clone(paced).(*inventoryv1.SupplyReading)
	wantPaced.Id = pacedID
	// Stored on the inventory manager's clock, which here is the read time.
	wantPaced.RecordedAt = paced.GetReadAt()
	wantPaced.Inverters[1].ReadAt = timestamppb.New(_t0)
	if got := resp.GetReadings()[2]; !proto.Equal(got, wantPaced) {
		t.Errorf("paced reading = %v, want %v", got, wantPaced)
	}
}

// A sample says what the GPU is working for, and a decision keeps the class
// the GPU had when it was made.
func TestWorkloadClassIsStoredAndCopiedToDecisions(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a", "GPU-b", "GPU-c")

	firm := &inventoryv1.GpuSample{
		Uuid: "GPU-a", PowerDrawMw: 350_000, EnforcedLimitMw: 350_000, UtilizationPct: 100,
		WorkloadClass: inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM, PodNamespace: "demo", PodName: "work-1",
	}
	flexible := &inventoryv1.GpuSample{
		Uuid: "GPU-b", PowerDrawMw: 35_000, EnforcedLimitMw: 350_000,
		WorkloadClass: inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE,
	}
	h.report(t, &inventoryv1.ReportSamplesRequest{
		Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{firm, flexible},
	})

	gpus := h.listNodes(t, false)[0].GetGpus()
	if !proto.Equal(gpus[0].GetSample(), firm) {
		t.Errorf("GPU-a sample = %v, want %v", gpus[0].GetSample(), firm)
	}
	if !proto.Equal(gpus[1].GetSample(), flexible) {
		t.Errorf("GPU-b sample = %v, want %v", gpus[1].GetSample(), flexible)
	}

	// GPU-a's decision says nothing and gets the class of the latest
	// sample. GPU-b's names a class, which wins. GPU-c has no sample.
	h.recordDecisions(t,
		&inventoryv1.Decision{GpuUuid: "GPU-a", NewLimitMw: 350_000, Reason: "supply_follow"},
		&inventoryv1.Decision{
			GpuUuid: "GPU-b", NewLimitMw: 100_000, Reason: "supply_follow",
			WorkloadClass: inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM,
		},
		&inventoryv1.Decision{GpuUuid: "GPU-c", NewLimitMw: 100_000, Reason: "supply_follow"},
	)

	// The pod leaves GPU-a. The decision made before keeps its class.
	firm.WorkloadClass = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE
	firm.PodNamespace, firm.PodName = "", ""
	h.report(t, &inventoryv1.ReportSamplesRequest{
		Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{firm},
	})
	if got := h.listNodes(t, false)[0].GetGpus()[0].GetSample(); !proto.Equal(got, firm) {
		t.Errorf("GPU-a sample after its pod left = %v, want %v", got, firm)
	}

	want := map[string]inventoryv1.WorkloadClass{
		"GPU-a": inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM,
		"GPU-b": inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM,
		"GPU-c": inventoryv1.WorkloadClass_WORKLOAD_CLASS_UNSPECIFIED,
	}
	decisions := h.listDecisions(t, &inventoryv1.ListDecisionsRequest{}).GetDecisions()
	if len(decisions) != len(want) {
		t.Fatalf("got %d decisions, want %d", len(decisions), len(want))
	}
	for _, d := range decisions {
		if d.GetWorkloadClass() != want[d.GetGpuUuid()] {
			t.Errorf("decision for %s has class %s, want %s", d.GetGpuUuid(), d.GetWorkloadClass(), want[d.GetGpuUuid()])
		}
	}
}

// Every report appends to the history: one row for each GPU it has a sample
// of, and one of the node's power when it carries a BMC reading.
func TestReportSamplesAppendsToTheHistory(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.register(t, "c1", "node-1", "GPU-a", "GPU-b")
	h.recordDecisions(t, &inventoryv1.Decision{
		Cluster: "c1", NodeName: "node-1", GpuUuid: "GPU-a", OldLimitMw: 350_000, NewLimitMw: 225_000, Reason: "supply_follow",
	})

	// Three reports, a second apart. The first and the last carry a BMC
	// reading; the second has none, and names a GPU the node does not have.
	start := h.clock.Now()
	for i := range 3 {
		req := &inventoryv1.ReportSamplesRequest{
			Cluster: "c1", NodeName: "node-1", SampledAt: timestamppb.New(h.clock.Now().Add(-50 * time.Millisecond)),
			Samples: []*inventoryv1.GpuSample{
				{
					Uuid: "GPU-a", PowerDrawMw: 200_000 + int64(i), EnforcedLimitMw: 225_000, GpuTempC: 61, UtilizationPct: 100,
					EnergyMj: math.MaxUint64, WorkloadClass: inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM,
				},
				{Uuid: "GPU-b", PowerDrawMw: 35_000, EnforcedLimitMw: 350_000},
			},
		}
		if i != 1 {
			req.NodePower = &inventoryv1.NodePower{
				BasePowerMw: 250_000 + int64(i), TotalPowerMw: 900_000, ReadAt: timestamppb.New(h.clock.Now().Add(-time.Second)),
			}
		} else {
			req.Samples = append(req.Samples, &inventoryv1.GpuSample{Uuid: "GPU-gone", PowerDrawMw: 1})
		}
		h.report(t, req)
		h.clock.Advance(time.Second)
	}

	samples, err := h.query.ListSamples(ctx, &inventoryv1.ListSamplesRequest{PageSize: 100})
	if err != nil {
		t.Fatalf("list samples: %v", err)
	}
	if len(samples.GetSamples()) != 6 {
		t.Fatalf("got %d samples, want 6: three reports of two GPUs", len(samples.GetSamples()))
	}
	// Newest first: the last report's two samples, stamped with the
	// inventory manager's clock at that report.
	for _, sm := range samples.GetSamples()[:2] {
		if !sm.GetRecordedAt().AsTime().Equal(start.Add(2*time.Second)) ||
			!sm.GetSampledAt().AsTime().Equal(start.Add(2*time.Second-50*time.Millisecond)) {
			t.Errorf("sample %v: recorded at %s, sampled at %s", sm.GetGpuUuid(), sm.GetRecordedAt().AsTime(), sm.GetSampledAt().AsTime())
		}
	}
	a, err := h.query.ListSamples(ctx, &inventoryv1.ListSamplesRequest{GpuUuid: "GPU-a", PageSize: 100})
	if err != nil {
		t.Fatalf("list samples of GPU-a: %v", err)
	}
	if len(a.GetSamples()) != 3 {
		t.Fatalf("got %d samples of GPU-a, want 3", len(a.GetSamples()))
	}
	want := &inventoryv1.GpuSampleRecord{
		Id: a.GetSamples()[0].GetId(), Cluster: "c1", NodeName: "node-1", GpuUuid: "GPU-a",
		SampledAt:   timestamppb.New(start.Add(2*time.Second - 50*time.Millisecond)),
		RecordedAt:  timestamppb.New(start.Add(2 * time.Second)),
		PowerDrawMw: 200_002, EnforcedLimitMw: 225_000, DesiredLimitMw: 225_000, GpuTempC: 61, UtilizationPct: 100,
		EnergyMj: math.MaxUint64, WorkloadClass: inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM,
	}
	if !proto.Equal(a.GetSamples()[0], want) {
		t.Errorf("newest sample of GPU-a:\n got %v\nwant %v", a.GetSamples()[0], want)
	}

	power, err := h.query.ListNodePower(ctx, &inventoryv1.ListNodePowerRequest{NodeName: "node-1"})
	if err != nil {
		t.Fatalf("list node power: %v", err)
	}
	if len(power.GetReadings()) != 2 {
		t.Fatalf("got %d node power readings, want 2: the reports that carried one", len(power.GetReadings()))
	}
	newest := power.GetReadings()[0]
	if newest.GetBasePowerMw() != 250_002 || newest.GetTotalPowerMw() != 900_000 ||
		!newest.GetRecordedAt().AsTime().Equal(start.Add(2*time.Second)) || !newest.GetReadAt().AsTime().Equal(start.Add(time.Second)) {
		t.Errorf("newest node power: %v", newest)
	}
}

// The pod an agent reports with a sample is kept in the history and comes
// back from ListSamples; a sample reported with no pod has none.
func TestListSamplesGivesThePodAnAgentReported(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c1", "node-1", "GPU-a", "GPU-b")
	h.report(t, &inventoryv1.ReportSamplesRequest{
		Cluster: "c1", NodeName: "node-1",
		Samples: []*inventoryv1.GpuSample{
			{Uuid: "GPU-a", PowerDrawMw: 300_000, PodNamespace: "demo", PodName: "work-1"},
			{Uuid: "GPU-b", PowerDrawMw: 30_000},
		},
	})

	resp, err := h.query.ListSamples(context.Background(), &inventoryv1.ListSamplesRequest{PageSize: 10})
	if err != nil {
		t.Fatalf("list samples: %v", err)
	}
	pods := map[string]string{}
	for _, sm := range resp.GetSamples() {
		pods[sm.GetGpuUuid()] = sm.GetPodNamespace() + "/" + sm.GetPodName()
	}
	if len(pods) != 2 || pods["GPU-a"] != "demo/work-1" || pods["GPU-b"] != "/" {
		t.Errorf("pods by GPU = %v, want demo/work-1 on GPU-a and none on GPU-b", pods)
	}
}

// A meter's reading keeps the other load and the connection limit, and a
// connection limit is only taken with a meter's reading.
func TestRecordSupplyReadingOfAMeter(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	meter := &inventoryv1.SupplyReading{
		ReadAt: timestamppb.New(_t0), AvailableNowMw: 2_000_000, BudgetMw: proto.Int64(2_000_000), BudgetRule: "supply",
		OtherLoadMw: proto.Int64(4_000_000), ConnectionLimitMw: proto.Int64(6_000_000),
	}
	meterID := h.recordReading(t, meter)
	h.clock.Advance(2 * time.Second)
	// No limit stored: the other load alone, and the rule that says so.
	bare := &inventoryv1.SupplyReading{
		ReadAt: timestamppb.New(h.clock.Now()), OtherLoadMw: proto.Int64(0), BudgetRule: "connection_limit_missing",
	}
	bareID := h.recordReading(t, bare)

	resp, err := h.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{})
	if err != nil {
		t.Fatalf("list supply readings: %v", err)
	}
	if len(resp.GetReadings()) != 2 {
		t.Fatalf("got %d readings, want 2", len(resp.GetReadings()))
	}
	for i, want := range []*inventoryv1.SupplyReading{bare, meter} {
		want = proto.Clone(want).(*inventoryv1.SupplyReading)
		want.Id, want.RecordedAt = []int64{bareID, meterID}[i], want.GetReadAt()
		if got := resp.GetReadings()[i]; !proto.Equal(got, want) {
			t.Errorf("reading %d = %v, want %v", i, got, want)
		}
	}

	for name, r := range map[string]*inventoryv1.SupplyReading{
		"a limit of zero":           {OtherLoadMw: proto.Int64(0), ConnectionLimitMw: proto.Int64(0)},
		"a limit on an inverter's":  {PvMw: 1000, ConnectionLimitMw: proto.Int64(3_000_000)},
		"a rule that is not a rule": {OtherLoadMw: proto.Int64(0), BudgetRule: "connection"},
	} {
		_, err := h.control.RecordSupplyReading(ctx, &inventoryv1.RecordSupplyReadingRequest{Reading: r})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: err = %v, want InvalidArgument", name, err)
		}
	}
}
