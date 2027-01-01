// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package nodeagent_test

import (
	"context"
	"errors"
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
	"google.golang.org/protobuf/types/known/durationpb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/gpu"
	"github.com/baazhq/wattplane/internal/kube"
	"github.com/baazhq/wattplane/internal/nodeagent"
)

const (
	// _tick is the report interval the test servers hand out.
	_tick = 5 * time.Millisecond
	// _wait bounds how long a test waits for the agent to do something.
	_wait = 10 * time.Second
)

var _t0 = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

// recorder is an AgentService that records every call and answers as a test
// tells it to.
type recorder struct {
	inventoryv1.UnimplementedAgentServiceServer

	mu        sync.Mutex
	registers []*inventoryv1.RegisterNodeRequest
	reports   []*inventoryv1.ReportSamplesRequest
	// failRegisters and failReports are how many of the next calls fail.
	failRegisters int
	failReports   int
	// registerRequired makes the next report ask for a registration.
	registerRequired bool
	// reportInterval is sent to the agent. Zero sends none.
	reportInterval time.Duration
	// limits and limitsValidFor are sent with every report's answer.
	limits         []*inventoryv1.GpuLimit
	limitsValidFor time.Duration
	// settings is sent with every answer. Nil sends none.
	settings *inventoryv1.AgentSettings
}

// set changes what the recorder answers from now on.
func (r *recorder) set(change func(r *recorder)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change(r)
}

func (r *recorder) RegisterNode(_ context.Context, req *inventoryv1.RegisterNodeRequest) (*inventoryv1.RegisterNodeResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failRegisters > 0 {
		r.failRegisters--
		return nil, status.Error(codes.Unavailable, "not yet")
	}
	r.registers = append(r.registers, req)
	resp := &inventoryv1.RegisterNodeResponse{Settings: r.settings}
	if r.reportInterval > 0 {
		resp.ReportInterval = durationpb.New(r.reportInterval)
	}
	return resp, nil
}

func (r *recorder) ReportSamples(_ context.Context, req *inventoryv1.ReportSamplesRequest) (*inventoryv1.ReportSamplesResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failReports > 0 {
		r.failReports--
		return nil, status.Error(codes.Unavailable, "not now")
	}
	r.reports = append(r.reports, req)
	resp := &inventoryv1.ReportSamplesResponse{
		RegisterRequired: r.registerRequired,
		Limits:           r.limits,
		LimitsValidFor:   durationpb.New(r.limitsValidFor),
		Settings:         r.settings,
	}
	r.registerRequired = false
	return resp, nil
}

func (r *recorder) counts() (registers, reports int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.registers), len(r.reports)
}

// serve starts a gRPC server on an in-memory listener and returns a
// connection to it.
func serve(t *testing.T, register func(*grpc.Server)) *grpc.ClientConn {
	t.Helper()

	srv := grpc.NewServer()
	register(srv)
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

	conn, err := grpc.NewClient("passthrough:///inventory",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// config is an agent configuration for tests, quick to retry and quiet.
func config(t *testing.T) nodeagent.Config {
	return nodeagent.Config{
		Cluster:            "c1",
		NodeName:           "node-a",
		BasePowerMW:        200_000,
		AgentVersion:       "test",
		RediscoverInterval: _tick,
		RetryInterval:      _tick,
		Now:                func() time.Time { return _t0 },
		Logf:               t.Logf,
	}
}

// start runs an agent until the test ends and fails the test if Run returns
// an error.
func start(t *testing.T, conn *grpc.ClientConn, nodes nodeagent.NodeReader, backend gpu.Backend, cfg nodeagent.Config) {
	t.Helper()
	startStoppable(t, conn, nodes, backend, cfg)
}

// startStoppable is start, and returns what stops the agent before the test
// ends: it tells the agent to stop, as a SIGTERM does, and waits until Run
// has returned.
func startStoppable(t *testing.T, conn *grpc.ClientConn, nodes nodeagent.NodeReader, backend gpu.Backend, cfg nodeagent.Config) (stop func()) {
	t.Helper()

	agent, err := nodeagent.New(inventoryv1.NewAgentServiceClient(conn), nodes, backend, cfg)
	if err != nil {
		t.Fatalf("new agent: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("run: %v", err)
				}
			case <-time.After(_wait):
				t.Error("the agent did not stop when its context ended")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// eventually waits until cond holds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(_wait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// stubNodes is a NodeReader whose node a test can change.
type stubNodes struct {
	mu   sync.Mutex
	node kube.Node
	err  error
}

var _ nodeagent.NodeReader = (*stubNodes)(nil)

func (s *stubNodes) Node(_ context.Context, name string) (kube.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "node-a" {
		return kube.Node{}, errors.New("unexpected node " + name)
	}
	return s.node, s.err
}

func (s *stubNodes) set(node kube.Node) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.node = node
}

func nodeA() *stubNodes {
	return &stubNodes{node: kube.Node{
		KernelVersion: "6.8.0",
		Labels: map[string]string{
			"zone":                         "a",
			"nvidia.com/gpu.product":       "Stub-GPU",
			"nvidia.com/cuda.driver.major": "570",
			"nvidia.com/cuda.driver.minor": "86",
			"nvidia.com/cuda.driver.rev":   "15",
		},
	}}
}

func twoGPUs() *stubBackend {
	return &stubBackend{gpus: []gpu.Info{stubGPU("GPU-1", 0), stubGPU("GPU-2", 1)}}
}

// stubBackend is a backend whose GPUs a test can change and break.
type stubBackend struct {
	mu          sync.Mutex
	gpus        []gpu.Info
	discoverErr error
	// pods names the pod using each GPU, by UUID, as namespace and name.
	pods map[string][2]string
	// shared names every pod on a GPU that several pods use, by UUID.
	shared map[string][]gpu.Pod
}

var _ gpu.Backend = (*stubBackend)(nil)

func (s *stubBackend) Discover(context.Context) ([]gpu.Info, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.discoverErr != nil {
		return nil, s.discoverErr
	}
	return append([]gpu.Info(nil), s.gpus...), nil
}

func (s *stubBackend) Sample(context.Context) ([]gpu.Sample, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]gpu.Sample, len(s.gpus))
	for i, g := range s.gpus {
		out[i] = gpu.Sample{
			UUID: g.UUID, PowerDrawMW: 250_000, EnforcedLimitMW: g.DefaultLimitMW,
			UtilizationPct: 80, EnergyMJ: 12345,
			PodNamespace: s.pods[g.UUID][0], PodName: s.pods[g.UUID][1],
		}
		if pods := s.shared[g.UUID]; len(pods) > 0 {
			out[i].Pods = pods
			out[i].PodNamespace, out[i].PodName = pods[0].Namespace, pods[0].Name
		}
	}
	return out, nil
}

func (s *stubBackend) set(gpus []gpu.Info, discoverErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gpus = gpus
	s.discoverErr = discoverErr
}

func stubGPU(uuid string, index int) gpu.Info {
	return gpu.Info{
		UUID: uuid, Index: index, Model: "Stub-GPU", PCIBusID: "0000:17:00.0", MemoryBytes: 24 << 30,
		MinLimitMW: 100_000, MaxLimitMW: 300_000, DefaultLimitMW: 300_000,
	}
}

func TestAgentRegistersWhatItDiscoversThenReports(t *testing.T) {
	rec := &recorder{reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	nodes, backend := nodeA(), twoGPUs()
	start(t, conn, nodes, backend, config(t))

	eventually(t, "two reports arrive", func() bool {
		_, reports := rec.counts()
		return reports >= 2
	})

	rec.mu.Lock()
	defer rec.mu.Unlock()

	if len(rec.registers) != 1 {
		t.Fatalf("got %d registrations, want 1", len(rec.registers))
	}
	wantNode := &inventoryv1.NodeInfo{
		Cluster:       "c1",
		Name:          "node-a",
		Labels:        nodes.node.Labels,
		KernelVersion: "6.8.0",
		DriverVersion: "570.86.15",
		AgentVersion:  "test",
		BasePowerMw:   200_000,
		LimitMode:     inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND,
		// No BMC is read: the base power is the configured one.
		BasePowerSource: inventoryv1.BasePowerSource_BASE_POWER_SOURCE_STATIC,
	}
	if got := rec.registers[0].GetNode(); !proto.Equal(got, wantNode) {
		t.Errorf("registered node %v, want %v", got, wantNode)
	}
	gpus := rec.registers[0].GetGpus()
	if len(gpus) != len(backend.gpus) {
		t.Fatalf("registered %d GPUs, want %d", len(gpus), len(backend.gpus))
	}
	for i, g := range backend.gpus {
		want := &inventoryv1.GpuInfo{
			Uuid: g.UUID, Index: int32(g.Index), Model: g.Model, PciBusId: g.PCIBusID,
			MemoryBytes: g.MemoryBytes, MinLimitMw: g.MinLimitMW, MaxLimitMw: g.MaxLimitMW,
			DefaultLimitMw: g.DefaultLimitMW, SafeLimitMw: g.SafeLimitMW,
			LimitRangeSource: inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_TABLE,
		}
		if !proto.Equal(gpus[i], want) {
			t.Errorf("GPU %d: registered %v, want %v", i, gpus[i], want)
		}
	}

	report := rec.reports[0]
	if report.GetCluster() != "c1" || report.GetNodeName() != "node-a" {
		t.Errorf("report is from %s/%s", report.GetCluster(), report.GetNodeName())
	}
	if !report.GetSampledAt().AsTime().Equal(_t0) {
		t.Errorf("sampled at %s, want %s", report.GetSampledAt().AsTime(), _t0)
	}
	if len(report.GetSamples()) != len(backend.gpus) {
		t.Fatalf("report has %d samples, want %d", len(report.GetSamples()), len(backend.gpus))
	}
	for i, g := range backend.gpus {
		want := &inventoryv1.GpuSample{
			Uuid: g.UUID, PowerDrawMw: 250_000, EnforcedLimitMw: g.DefaultLimitMW,
			UtilizationPct: 80, EnergyMj: 12345,
			// No pod uses the GPU.
			WorkloadClass: inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE,
		}
		if got := report.GetSamples()[i]; !proto.Equal(got, want) {
			t.Errorf("sample %d: got %v, want %v", i, got, want)
		}
	}
}

func TestAgentKeepsTryingToRegister(t *testing.T) {
	rec := &recorder{failRegisters: 3, reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	start(t, conn, nodeA(), twoGPUs(), config(t))

	eventually(t, "the agent registers and reports", func() bool {
		registers, reports := rec.counts()
		return registers == 1 && reports >= 1
	})
}

func TestRegistrationRetryWaitIsCapped(t *testing.T) {
	// Doubling from 5 ms with no cap, the twelfth wait alone would be 10 s.
	rec := &recorder{failRegisters: 12, reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	cfg := config(t)
	cfg.RetryMax = 2 * _tick
	began := time.Now()
	start(t, conn, nodeA(), twoGPUs(), cfg)

	eventually(t, "the agent registers", func() bool {
		registers, _ := rec.counts()
		return registers == 1
	})
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("registering took %s: the retry wait was not capped", took)
	}
}

func TestAgentRegistersAgainWhenAsked(t *testing.T) {
	rec := &recorder{reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	start(t, conn, nodeA(), twoGPUs(), config(t))

	eventually(t, "a report arrives", func() bool {
		_, reports := rec.counts()
		return reports >= 1
	})
	rec.mu.Lock()
	rec.registerRequired = true
	rec.mu.Unlock()

	eventually(t, "the agent registers a second time", func() bool {
		registers, _ := rec.counts()
		return registers == 2
	})
	_, before := rec.counts()
	eventually(t, "reports continue", func() bool {
		_, reports := rec.counts()
		return reports > before
	})
	if registers, _ := rec.counts(); registers != 2 {
		t.Errorf("got %d registrations, want 2", registers)
	}
}

func TestAgentRegistersAgainWhenGPUsChange(t *testing.T) {
	rec := &recorder{reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	backend := twoGPUs()
	start(t, conn, nodeA(), backend, config(t))

	eventually(t, "a report arrives", func() bool {
		_, reports := rec.counts()
		return reports >= 1
	})

	// A failing discovery is not a change.
	backend.set([]gpu.Info{stubGPU("GPU-1", 0), stubGPU("GPU-2", 1)}, errors.New("driver busy"))
	_, before := rec.counts()
	eventually(t, "reports continue while discovery fails", func() bool {
		_, reports := rec.counts()
		return reports >= before+5
	})
	if registers, _ := rec.counts(); registers != 1 {
		t.Fatalf("got %d registrations while nothing changed, want 1", registers)
	}

	// One GPU goes away.
	backend.set([]gpu.Info{stubGPU("GPU-1", 0)}, nil)
	eventually(t, "the agent registers the new GPU list", func() bool {
		registers, _ := rec.counts()
		return registers == 2
	})

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if got := rec.registers[1].GetGpus(); len(got) != 1 || got[0].GetUuid() != "GPU-1" {
		t.Errorf("second registration lists %v, want only GPU-1", got)
	}
}

func TestAgentRegistersAgainWhenNodeLabelsChange(t *testing.T) {
	rec := &recorder{reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	nodes := nodeA()
	start(t, conn, nodes, twoGPUs(), config(t))

	eventually(t, "a report arrives", func() bool {
		_, reports := rec.counts()
		return reports >= 1
	})

	nodes.set(kube.Node{KernelVersion: "6.8.0", Labels: map[string]string{"zone": "b"}})
	eventually(t, "the agent registers the new labels", func() bool {
		registers, _ := rec.counts()
		return registers == 2
	})

	rec.mu.Lock()
	defer rec.mu.Unlock()
	node := rec.registers[1].GetNode()
	if len(node.GetLabels()) != 1 || node.GetLabels()["zone"] != "b" {
		t.Errorf("second registration has labels %v", node.GetLabels())
	}
	if node.GetDriverVersion() != "" {
		t.Errorf("driver version %q from labels that name none", node.GetDriverVersion())
	}
}

func TestDriverVersionComesFromTheFullLabelFirst(t *testing.T) {
	rec := &recorder{reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	nodes := nodeA()
	nodes.node.Labels["nvidia.com/cuda.driver-version.full"] = "580.65.06"
	start(t, conn, nodes, twoGPUs(), config(t))

	eventually(t, "the agent registers", func() bool {
		registers, _ := rec.counts()
		return registers == 1
	})
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if got := rec.registers[0].GetNode().GetDriverVersion(); got != "580.65.06" {
		t.Errorf("driver version %q, want 580.65.06", got)
	}
}

func TestAgentKeepsReportingAfterFailedReports(t *testing.T) {
	rec := &recorder{failReports: 3, reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	start(t, conn, nodeA(), twoGPUs(), config(t))

	eventually(t, "reports get through again", func() bool {
		_, reports := rec.counts()
		return reports >= 2
	})
	if registers, _ := rec.counts(); registers != 1 {
		t.Errorf("got %d registrations, want 1: a failed report is no reason to register", registers)
	}
}

func TestNewRejectsIncompleteConfig(t *testing.T) {
	tests := []struct {
		name   string
		change func(*nodeagent.Config)
	}{
		{"no cluster", func(c *nodeagent.Config) { c.Cluster = "" }},
		{"no node name", func(c *nodeagent.Config) { c.NodeName = "" }},
		{"negative base power", func(c *nodeagent.Config) { c.BasePowerMW = -1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config(t)
			tt.change(&cfg)
			if _, err := nodeagent.New(nil, nodeA(), twoGPUs(), cfg); err == nil {
				t.Error("got no error")
			}
		})
	}
}
