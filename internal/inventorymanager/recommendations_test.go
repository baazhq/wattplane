// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

const (
	_pending    = inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_PENDING
	_applied    = inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_APPLIED
	_dismissed  = inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_DISMISSED
	_superseded = inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_SUPERSEDED
	_expired    = inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_EXPIRED
)

// registerMode registers a node in the given limit mode, with one GPU per
// UUID.
func (h *harness) registerMode(t *testing.T, mode inventoryv1.LimitMode, name string, uuids ...string) {
	t.Helper()
	req := &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{Cluster: "c1", Name: name, LimitMode: mode},
	}
	for i, u := range uuids {
		req.Gpus = append(req.Gpus, gpuInfo(u, int32(i)))
	}
	if _, err := h.agent.RegisterNode(context.Background(), req); err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
}

// tick is one tick of the site controller: a reading, then a limit for each
// GPU given as uuid, limit pairs.
func (h *harness) tick(t *testing.T, limits map[string]int64) {
	t.Helper()
	id := h.recordReading(t, goodReading(h.clock.Now()))
	var decisions []*inventoryv1.Decision
	for uuid, limit := range limits {
		decisions = append(decisions, &inventoryv1.Decision{
			GpuUuid: uuid, NewLimitMw: limit, Reason: "supply_follow", SupplyReadingId: id,
		})
	}
	h.recordDecisions(t, decisions...)
}

// reportEnforced reports one sample per GPU with the given enforced limit.
func (h *harness) reportEnforced(t *testing.T, node string, enforced map[string]int64) {
	t.Helper()
	req := &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: node}
	for uuid, limit := range enforced {
		req.Samples = append(req.Samples, &inventoryv1.GpuSample{Uuid: uuid, EnforcedLimitMw: limit})
	}
	h.report(t, req)
}

func (h *harness) listRecs(t *testing.T, req *inventoryv1.ListRecommendationsRequest) []*inventoryv1.Recommendation {
	t.Helper()
	resp, err := h.recs.ListRecommendations(context.Background(), req)
	if err != nil {
		t.Fatalf("list recommendations: %v", err)
	}
	return resp.GetRecommendations()
}

// wantRecs checks every recommendation, newest first, as "limit status".
func (h *harness) wantRecs(t *testing.T, when string, want ...recWant) []*inventoryv1.Recommendation {
	t.Helper()
	got := h.listRecs(t, &inventoryv1.ListRecommendationsRequest{})
	if len(got) != len(want) {
		t.Fatalf("%s: %d recommendations, want %d: %v", when, len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.GetGpuUuid() != w.uuid || g.GetRecommendedLimitMw() != w.limit || g.GetStatus() != w.status {
			t.Errorf("%s: recommendation %d = %s at %d %s, want %s at %d %s", when, i,
				g.GetGpuUuid(), g.GetRecommendedLimitMw(), g.GetStatus(), w.uuid, w.limit, w.status)
		}
		if pending := g.GetStatus() == _pending; pending != (g.GetResolvedAt() == nil) {
			t.Errorf("%s: recommendation %d is %s with resolved_at %v", when, i, g.GetStatus(), g.GetResolvedAt())
		}
	}
	return got
}

type recWant struct {
	uuid   string
	limit  int64
	status inventoryv1.RecommendationStatus
}

func TestRecommendModeStoresRecommendation(t *testing.T) {
	h := newHarness(t)
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, "node-1", "GPU-a", "GPU-b")

	if got := h.listNodes(t, false)[0].GetInfo().GetLimitMode(); got != inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND {
		t.Errorf("limit mode = %s, want recommend", got)
	}

	// No wanted limit yet: nothing to recommend.
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000, "GPU-b": 300_000})
	h.wantRecs(t, "before any decision")

	// GPU-a gets a limit it does not enforce; GPU-b one it already does,
	// to within the tolerance.
	h.tick(t, map[string]int64{"GPU-a": 150_000, "GPU-b": 299_500})
	h.clock.Advance(time.Second)
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000, "GPU-b": 300_000})
	recs := h.wantRecs(t, "after a decision", recWant{"GPU-a", 150_000, _pending})

	r := recs[0]
	if r.GetId() <= 0 || r.GetCluster() != "c1" || r.GetNodeName() != "node-1" ||
		r.GetCurrentLimitMw() != 300_000 || r.GetReason() != "supply_follow" || r.GetDecisionId() <= 0 ||
		!r.GetCreatedAt().AsTime().Equal(h.clock.Now()) {
		t.Errorf("recommendation = %v", r)
	}

	// Reporting again changes nothing.
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000, "GPU-b": 300_000})
	h.wantRecs(t, "after a second report", recWant{"GPU-a", 150_000, _pending})

	// The person applies it; the GPU reports it to within a watt.
	h.clock.Advance(time.Second)
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 150_400, "GPU-b": 300_000})
	recs = h.wantRecs(t, "after applying", recWant{"GPU-a", 150_000, _applied})
	if !recs[0].GetResolvedAt().AsTime().Equal(h.clock.Now()) {
		t.Errorf("resolved at %v, want %v", recs[0].GetResolvedAt().AsTime(), h.clock.Now())
	}

	// The limit is later changed away from the wanted one: recommended again.
	h.clock.Advance(time.Second)
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 250_000, "GPU-b": 300_000})
	h.wantRecs(t, "after drifting",
		recWant{"GPU-a", 150_000, _pending}, recWant{"GPU-a", 150_000, _applied})
}

func TestRecommendationIsSupersededByNewLimit(t *testing.T) {
	h := newHarness(t)
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, "node-1", "GPU-a")

	h.tick(t, map[string]int64{"GPU-a": 150_000})
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})

	h.clock.Advance(time.Second)
	h.tick(t, map[string]int64{"GPU-a": 200_000})
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})
	h.wantRecs(t, "after a new limit",
		recWant{"GPU-a", 200_000, _pending}, recWant{"GPU-a", 150_000, _superseded})

	// A new limit the GPU already enforces leaves nothing pending.
	h.clock.Advance(time.Second)
	h.tick(t, map[string]int64{"GPU-a": 300_000})
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})
	h.wantRecs(t, "after a limit already enforced",
		recWant{"GPU-a", 200_000, _superseded}, recWant{"GPU-a", 150_000, _superseded})
}

func TestRecommendationsOnlyInRecommendMode(t *testing.T) {
	h := newHarness(t)
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, "node-auto", "GPU-a")
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_UNSPECIFIED, "node-old", "GPU-b")
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, "node-rec", "GPU-c")

	h.tick(t, map[string]int64{"GPU-a": 150_000, "GPU-b": 150_000, "GPU-c": 150_000})
	h.reportEnforced(t, "node-auto", map[string]int64{"GPU-a": 300_000})
	h.reportEnforced(t, "node-old", map[string]int64{"GPU-b": 300_000})
	h.reportEnforced(t, "node-rec", map[string]int64{"GPU-c": 300_000})
	h.wantRecs(t, "three modes", recWant{"GPU-c", 150_000, _pending})

	// The node's agent restarts in autonomous mode.
	h.clock.Advance(time.Second)
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, "node-rec", "GPU-c")
	h.reportEnforced(t, "node-rec", map[string]int64{"GPU-c": 300_000})
	h.wantRecs(t, "after leaving recommend mode", recWant{"GPU-c", 150_000, _superseded})
}

// An agent in restore mode acts on no wanted limit, as one in recommend
// mode, so what is wanted for its GPUs is kept for a person too.
func TestRecommendationsAreKeptInRestoreMode(t *testing.T) {
	h := newHarness(t)
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RESTORE, "node-1", "GPU-a")
	if got := h.listNodes(t, false)[0].GetInfo().GetLimitMode(); got != inventoryv1.LimitMode_LIMIT_MODE_RESTORE {
		t.Errorf("stored limit mode: got %v, want restore", got)
	}

	h.tick(t, map[string]int64{"GPU-a": 150_000})
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})
	h.wantRecs(t, "in restore mode", recWant{"GPU-a", 150_000, _pending})
}

func TestNodesKeepWhatTheirAgentsSayTheyAre(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	table, driver := gpuInfo("GPU-a", 0), gpuInfo("GPU-b", 1)
	table.LimitRangeSource = inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_TABLE
	driver.LimitRangeSource = inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_DRIVER
	for _, req := range []*inventoryv1.RegisterNodeRequest{
		{Node: &inventoryv1.NodeInfo{Cluster: "c1", Name: "node-real", CanSetLimits: true}, Gpus: []*inventoryv1.GpuInfo{table, driver}},
		{Node: &inventoryv1.NodeInfo{Cluster: "c1", Name: "node-sim", SimulatedPower: true}, Gpus: []*inventoryv1.GpuInfo{gpuInfo("GPU-c", 0)}},
		{Node: &inventoryv1.NodeInfo{Cluster: "c1", Name: "node-switch", CanSetLimits: true, TestSwitch: true}, Gpus: []*inventoryv1.GpuInfo{gpuInfo("GPU-d", 0)}},
	} {
		if _, err := h.agent.RegisterNode(ctx, req); err != nil {
			t.Fatalf("register %s: %v", req.GetNode().GetName(), err)
		}
	}

	nodes := h.listNodes(t, false)
	if len(nodes) != 3 {
		t.Fatalf("got %d nodes, want 3", len(nodes))
	}
	realNode, sim, withSwitch := nodes[0], nodes[1], nodes[2]
	if realNode.GetInfo().GetTestSwitch() || sim.GetInfo().GetTestSwitch() {
		t.Error("a node whose agent has no test switch is listed with it")
	}
	if info := withSwitch.GetInfo(); info.GetSimulatedPower() || !info.GetTestSwitch() {
		t.Errorf("the node with the test switch: simulated %v, test switch %v; want false and true", info.GetSimulatedPower(), info.GetTestSwitch())
	}
	if info := realNode.GetInfo(); info.GetSimulatedPower() || !info.GetCanSetLimits() {
		t.Errorf("the real node: simulated %v, can set limits %v; want false and true", info.GetSimulatedPower(), info.GetCanSetLimits())
	}
	if info := sim.GetInfo(); !info.GetSimulatedPower() || info.GetCanSetLimits() {
		t.Errorf("the simulated node: simulated %v, can set limits %v; want true and false", info.GetSimulatedPower(), info.GetCanSetLimits())
	}
	if a, b := realNode.GetGpus()[0].GetInfo().GetLimitRangeSource(), realNode.GetGpus()[1].GetInfo().GetLimitRangeSource(); a != inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_TABLE || b != inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_DRIVER {
		t.Errorf("limit range sources: got %v and %v, want table and driver", a, b)
	}
	if got := sim.GetGpus()[0].GetInfo().GetLimitRangeSource(); got != inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_UNSPECIFIED {
		t.Errorf("an agent that names no source: got %v, want unspecified", got)
	}

	bad := gpuInfo("GPU-d", 0)
	bad.LimitRangeSource = 42
	_, err := h.agent.RegisterNode(ctx, &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{Cluster: "c1", Name: "node-bad"}, Gpus: []*inventoryv1.GpuInfo{bad},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("an unknown limit range source: got %v, want InvalidArgument", err)
	}
}

func TestRefusedLimitIsKeptWithTheLatestSample(t *testing.T) {
	h := newHarness(t)
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, "node-1", "GPU-a", "GPU-b")

	refused := func() []string {
		var out []string
		for _, g := range h.listNodes(t, false)[0].GetGpus() {
			out = append(out, g.GetSample().GetLimitError())
		}
		return out
	}
	h.report(t, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{
		{Uuid: "GPU-a", EnforcedLimitMw: 300_000, LimitError: "Insufficient Permissions"},
		{Uuid: "GPU-b", EnforcedLimitMw: 300_000},
	}})
	if got := refused(); !slices.Equal(got, []string{"Insufficient Permissions", ""}) {
		t.Errorf("after a refusal: got %q", got)
	}

	// The next set went through: the message is gone.
	h.report(t, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{
		{Uuid: "GPU-a", EnforcedLimitMw: 200_000},
		{Uuid: "GPU-b", EnforcedLimitMw: 300_000},
	}})
	if got := refused(); !slices.Equal(got, []string{"", ""}) {
		t.Errorf("after a set that went through: got %q", got)
	}
}

func TestRecommendationForRemovedGPUIsSuperseded(t *testing.T) {
	h := newHarness(t)
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, "node-1", "GPU-a", "GPU-b")
	h.tick(t, map[string]int64{"GPU-a": 150_000, "GPU-b": 150_000})
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000, "GPU-b": 300_000})

	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, "node-1", "GPU-a")
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})

	got := map[string]inventoryv1.RecommendationStatus{}
	for _, r := range h.listRecs(t, &inventoryv1.ListRecommendationsRequest{}) {
		got[r.GetGpuUuid()] = r.GetStatus()
	}
	if len(got) != 2 || got["GPU-a"] != _pending || got["GPU-b"] != _superseded {
		t.Errorf("statuses = %v, want GPU-a pending and GPU-b superseded", got)
	}
}

func TestRecommendationExpiresWhenControllerStops(t *testing.T) {
	h := newHarness(t)
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, "node-1", "GPU-a")
	h.tick(t, map[string]int64{"GPU-a": 150_000})
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})

	// The controller goes silent for longer than limits stay valid.
	h.clock.Advance(20 * time.Second)
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})
	h.wantRecs(t, "after the controller stopped", recWant{"GPU-a", 150_000, _expired})

	// Nothing new is recommended while it is silent.
	h.clock.Advance(time.Second)
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})
	h.wantRecs(t, "still stopped", recWant{"GPU-a", 150_000, _expired})

	// It returns: the same limit is recommended again.
	h.clock.Advance(time.Second)
	h.recordReading(t, goodReading(h.clock.Now()))
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})
	h.wantRecs(t, "after the controller returned",
		recWant{"GPU-a", 150_000, _pending}, recWant{"GPU-a", 150_000, _expired})
}

func TestDismissRecommendation(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, "node-1", "GPU-a")
	h.tick(t, map[string]int64{"GPU-a": 150_000})
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})
	id := h.wantRecs(t, "before dismissing", recWant{"GPU-a", 150_000, _pending})[0].GetId()

	h.clock.Advance(time.Second)
	dismissedAt := h.clock.Now()
	for range 2 { // the second call changes nothing
		resp, err := h.recs.DismissRecommendation(ctx, &inventoryv1.DismissRecommendationRequest{Id: id})
		if err != nil {
			t.Fatalf("dismiss: %v", err)
		}
		r := resp.GetRecommendation()
		if r.GetId() != id || r.GetStatus() != _dismissed || !r.GetResolvedAt().AsTime().Equal(dismissedAt) {
			t.Errorf("dismissed recommendation = %v", r)
		}
		h.clock.Advance(time.Second)
	}

	// The same limit is not recommended again...
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})
	h.wantRecs(t, "after dismissing", recWant{"GPU-a", 150_000, _dismissed})

	// ...but a new one is.
	h.tick(t, map[string]int64{"GPU-a": 180_000})
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000})
	recs := h.wantRecs(t, "after a new limit",
		recWant{"GPU-a", 180_000, _pending}, recWant{"GPU-a", 150_000, _dismissed})

	// Only a pending recommendation can be dismissed.
	h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 180_000})
	_, err := h.recs.DismissRecommendation(ctx, &inventoryv1.DismissRecommendationRequest{Id: recs[0].GetId()})
	wantCode(t, err, codes.FailedPrecondition)
	_, err = h.recs.DismissRecommendation(ctx, &inventoryv1.DismissRecommendationRequest{Id: 999_999})
	wantCode(t, err, codes.NotFound)
	_, err = h.recs.DismissRecommendation(ctx, &inventoryv1.DismissRecommendationRequest{})
	wantCode(t, err, codes.InvalidArgument)
}

func TestListRecommendationsFiltersAndPages(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, "node-1", "GPU-a", "GPU-b")
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, "node-2", "GPU-c")

	// Three ticks: each supersedes the one before on all three GPUs.
	for i := range 3 {
		limit := int64(150_000 + 10_000*i)
		h.tick(t, map[string]int64{"GPU-a": limit, "GPU-b": limit, "GPU-c": limit})
		h.reportEnforced(t, "node-1", map[string]int64{"GPU-a": 300_000, "GPU-b": 300_000})
		h.reportEnforced(t, "node-2", map[string]int64{"GPU-c": 300_000})
		h.clock.Advance(time.Second)
	}

	count := func(req *inventoryv1.ListRecommendationsRequest) int { return len(h.listRecs(t, req)) }
	for _, tc := range []struct {
		name string
		req  *inventoryv1.ListRecommendationsRequest
		want int
	}{
		{"all", &inventoryv1.ListRecommendationsRequest{}, 9},
		{"pending", &inventoryv1.ListRecommendationsRequest{Statuses: []inventoryv1.RecommendationStatus{_pending}}, 3},
		{"two statuses", &inventoryv1.ListRecommendationsRequest{Statuses: []inventoryv1.RecommendationStatus{_pending, _superseded}}, 9},
		{"applied", &inventoryv1.ListRecommendationsRequest{Statuses: []inventoryv1.RecommendationStatus{_applied}}, 0},
		{"node", &inventoryv1.ListRecommendationsRequest{Cluster: "c1", NodeName: "node-1"}, 6},
		{"other cluster", &inventoryv1.ListRecommendationsRequest{Cluster: "c2"}, 0},
		{"gpu", &inventoryv1.ListRecommendationsRequest{GpuUuid: "GPU-c"}, 3},
		{"pending of gpu", &inventoryv1.ListRecommendationsRequest{GpuUuid: "GPU-c", Statuses: []inventoryv1.RecommendationStatus{_pending}}, 1},
		{"from the second tick", &inventoryv1.ListRecommendationsRequest{StartTime: timestamppb.New(_t0.Add(time.Second))}, 6},
		{"before the second tick", &inventoryv1.ListRecommendationsRequest{EndTime: timestamppb.New(_t0.Add(time.Second))}, 3},
	} {
		if got := count(tc.req); got != tc.want {
			t.Errorf("%s: %d recommendations, want %d", tc.name, got, tc.want)
		}
	}

	// Pages of four: newest first, every row once.
	seen := map[int64]bool{}
	var lastID int64
	token := ""
	for page := 0; ; page++ {
		resp, err := h.recs.ListRecommendations(ctx, &inventoryv1.ListRecommendationsRequest{PageSize: 4, PageToken: token})
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		for _, r := range resp.GetRecommendations() {
			if seen[r.GetId()] {
				t.Errorf("recommendation %d returned twice", r.GetId())
			}
			if lastID != 0 && r.GetId() > lastID {
				t.Errorf("recommendation %d after %d: not newest first", r.GetId(), lastID)
			}
			seen[r.GetId()] = true
			lastID = r.GetId()
		}
		token = resp.GetNextPageToken()
		if token == "" {
			break
		}
		if page > 5 {
			t.Fatal("paging does not end")
		}
	}
	if len(seen) != 9 {
		t.Errorf("paging returned %d recommendations, want 9", len(seen))
	}

	_, err := h.recs.ListRecommendations(ctx, &inventoryv1.ListRecommendationsRequest{
		Statuses: []inventoryv1.RecommendationStatus{inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_UNSPECIFIED},
	})
	wantCode(t, err, codes.InvalidArgument)
	_, err = h.recs.ListRecommendations(ctx, &inventoryv1.ListRecommendationsRequest{
		Statuses: []inventoryv1.RecommendationStatus{42},
	})
	wantCode(t, err, codes.InvalidArgument)
}

func TestRegisterNodeRejectsUnknownLimitMode(t *testing.T) {
	h := newHarness(t)
	_, err := h.agent.RegisterNode(context.Background(), &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{Cluster: "c1", Name: "node-1", LimitMode: 42},
	})
	wantCode(t, err, codes.InvalidArgument)
}
