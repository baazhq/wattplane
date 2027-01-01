// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/inventorymanager"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres/postgrestest"
	"github.com/baazhq/wattplane/internal/mock"
	"github.com/baazhq/wattplane/internal/site"
)

var _t0 = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

type fakeSupply struct {
	sup site.Supply
	err error
}

func (f *fakeSupply) ReadAll(context.Context) (site.Supply, error) {
	return f.sup, f.err
}

// clock is a clock a test moves by hand. The controller and the inventory
// manager of a test share one.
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

// site is a real inventory manager on its own Postgres database, with the
// two-node cluster of the decision tests registered in it the way
// node agents register: node-a with four GPUs of 150 W to 600 W, node-b
// with two of 300 W to 600 W, 200 W of base power per node. Tests that use
// it are skipped without a test database.
type testSite struct {
	clock    *clock
	store    inventory.Store
	agent    inventoryv1.AgentServiceClient
	query    inventoryv1.QueryServiceClient
	settings inventoryv1.SettingsServiceClient
	// budgets sets the budget from outside. The test's server checks no
	// token.
	budgets inventoryv1.BudgetServiceClient
	// sites makes a site, which is how a site gets its site.source.
	sites inventoryv1.SiteServiceClient
	// firm is the GPUs whose agent reports firm work, by UUID. The others
	// are reported with no class.
	firm map[string]bool
	// real is the id of the real site the test's calls are for, or zero
	// for the simulated side. The test's server checks no token, so it
	// stands in for the site's token on the agents' and the budget's
	// calls; the other calls name it.
	real *atomic.Int64
}

// followingStore is the store of the test's one loop: its calls name the
// site the test's calls are for, as the loop of that site's would.
type followingStore struct {
	base *inventory.Client
	real *atomic.Int64
}

func (f followingStore) at() *inventory.Client { return f.base.ForSite(f.real.Load()) }

func (f followingStore) RecordSupply(ctx context.Context, at time.Time, supply site.Supply, budget *inventory.Budget, outside *inventory.OutsideBudget, readErr error) (int64, error) {
	return f.at().RecordSupply(ctx, at, supply, budget, outside, readErr)
}

func (f followingStore) Snapshot(ctx context.Context) (inventory.ClusterSnapshot, error) {
	return f.at().Snapshot(ctx)
}

func (f followingStore) RecordDecisions(ctx context.Context, readingID int64, decisions []inventory.Decision) error {
	return f.at().RecordDecisions(ctx, readingID, decisions)
}

func (f followingStore) ReportRunningSettings(ctx context.Context, values map[string]string) error {
	return f.at().ReportRunningSettings(ctx, values)
}

func newTestSite(t *testing.T) *testSite {
	t.Helper()

	db := postgrestest.Open(t)
	clk := &clock{now: _t0}
	realSite := new(atomic.Int64)
	srv := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		return handler(postgres.WithSite(ctx, realSite.Load()), req)
	}))
	inventorymanager.New(db, inventorymanager.Config{Now: clk.Now}).Register(srv)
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

	store := inventory.NewClient(inventoryv1.NewControlServiceClient(conn), []string{"inverter-a:502", "inverter-b:502"})
	s := &testSite{
		real:     realSite,
		clock:    clk,
		store:    followingStore{base: store, real: realSite},
		agent:    inventoryv1.NewAgentServiceClient(conn),
		query:    inventoryv1.NewQueryServiceClient(conn),
		settings: inventoryv1.NewSettingsServiceClient(conn),
		budgets:  inventoryv1.NewBudgetServiceClient(conn),
		sites:    inventoryv1.NewSiteServiceClient(conn),
	}
	s.registerNode(t, "node-a", "GPU-A", 4, 150_000)
	s.registerNode(t, "node-b", "GPU-B", 2, 300_000)
	return s
}

func (s *testSite) registerNode(t *testing.T, name, prefix string, gpus int, minMW int64) {
	t.Helper()
	req := &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{
			Cluster: "c1", Name: name, BasePowerMw: 200_000,
			LimitMode: inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS,
		},
	}
	for i := range gpus {
		req.Gpus = append(req.Gpus, &inventoryv1.GpuInfo{
			Uuid: prefix + string(rune('0'+i)), Index: int32(i), Model: "Test GPU 600W",
			MinLimitMw: minMW, MaxLimitMw: 600_000, DefaultLimitMw: 600_000, SafeLimitMw: minMW,
		})
	}
	if _, err := s.agent.RegisterNode(context.Background(), req); err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
	s.report(t, name, 600_000)
}

// report plays one report of a node's agent: every GPU of the node enforces
// enforcedMW. It returns the answer, which carries the limits wanted.
func (s *testSite) report(t *testing.T, name string, enforcedMW int64) *inventoryv1.ReportSamplesResponse {
	t.Helper()
	prefix, gpus := "GPU-A", 4
	if name == "node-b" {
		prefix, gpus = "GPU-B", 2
	}
	req := &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: name}
	for i := range gpus {
		sample := &inventoryv1.GpuSample{
			Uuid: prefix + string(rune('0'+i)), PowerDrawMw: enforcedMW, EnforcedLimitMw: enforcedMW,
		}
		if s.firm != nil {
			sample.WorkloadClass = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE
			if s.firm[sample.GetUuid()] {
				sample.WorkloadClass = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM
			}
		}
		req.Samples = append(req.Samples, sample)
	}
	resp, err := s.agent.ReportSamples(context.Background(), req)
	if err != nil {
		t.Fatalf("report of %s: %v", name, err)
	}
	return resp
}

// wanted returns the limit wanted for every GPU, by UUID, as the agents of
// both nodes are told it.
func (s *testSite) wanted(t *testing.T) map[string]int64 {
	t.Helper()
	out := make(map[string]int64)
	for _, name := range []string{"node-a", "node-b"} {
		for _, l := range s.report(t, name, 600_000).GetLimits() {
			out[l.GetUuid()] = l.GetLimitMw()
		}
	}
	return out
}

func (s *testSite) wantLimits(t *testing.T, when string, nodeA, nodeB int64) {
	t.Helper()
	got := s.wanted(t)
	if len(got) != 6 {
		t.Fatalf("%s: %d GPUs have a wanted limit, want 6: %v", when, len(got), got)
	}
	for uuid, mw := range got {
		want := nodeA
		if uuid[:5] == "GPU-B" {
			want = nodeB
		}
		if mw != want {
			t.Errorf("%s: %s wanted at %d mW, want %d", when, uuid, mw, want)
		}
	}
}

func (s *testSite) decisions(t *testing.T) []*inventoryv1.Decision {
	t.Helper()
	resp, err := s.query.ListDecisions(context.Background(), &inventoryv1.ListDecisionsRequest{PageSize: 1000, SiteId: s.real.Load()})
	if err != nil {
		t.Fatalf("list decisions: %v", err)
	}
	return resp.GetDecisions()
}

func (s *testSite) readings(t *testing.T) []*inventoryv1.SupplyReading {
	t.Helper()
	resp, err := s.query.ListSupplyReadings(context.Background(), &inventoryv1.ListSupplyReadingsRequest{PageSize: 1000, SiteId: s.real.Load()})
	if err != nil {
		t.Fatalf("list supply readings: %v", err)
	}
	return resp.GetReadings()
}

func (s *testSite) set(t *testing.T, pairs ...string) {
	t.Helper()
	req := &inventoryv1.UpdateSettingsRequest{SiteId: s.real.Load()}
	for i := 0; i < len(pairs); i += 2 {
		req.Changes = append(req.Changes, &inventoryv1.SettingChange{Key: pairs[i], Value: pairs[i+1]})
	}
	if _, err := s.settings.UpdateSettings(context.Background(), req); err != nil {
		t.Fatalf("update settings %v: %v", pairs, err)
	}
}

// controller is a controller that has its first stored settings, as
// after its first tick: the tests' first step is a tick that reads.
func (s *testSite) controller(sup SupplyReader, cfg Config) *Server {
	return settled(s.unsettled(sup, cfg))
}

// unsettled is a controller as it starts: its first tick only fetches
// the stored settings.
func (s *testSite) unsettled(sup SupplyReader, cfg Config) *Server {
	cfg.Logger = log.New(io.Discard, "", 0)
	cfg.Now = s.clock.Now
	return New(sup, s.store, cfg)
}

// settled gives a controller the settings of an inventory that stores
// none, in place of its first tick.
func settled(srv *Server) *Server {
	srv.applySettings(inventory.Settings{})
	return srv
}

func step(t *testing.T, srv *Server) {
	t.Helper()
	if err := srv.Step(context.Background()); err != nil {
		t.Fatalf("Step: %v", err)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestControllerStoresReadingsAndDecisionsInTheInventory(t *testing.T) {
	s := newTestSite(t)
	// 3400 W for the site: 487 W per GPU on node-a, 525 W on node-b. See
	// the decision package's tests for the sum.
	sup := &fakeSupply{sup: site.Supply{
		AvailableNowMW: 3_400_000, PVMW: 3_400_000, RatedACMW: 10_000_000, MinSoCPct: 60, MaxReservePct: 10,
		Inverters: []site.Reading{{PVW: 3400, RatedACW: 10_000, SoCPct: 60, ReservePct: 10, BatteryState: site.BatteryCharging}},
	}}
	srv := s.controller(sup, Config{})

	step(t, srv)
	s.wantLimits(t, "after the first tick", 487_000, 525_000)

	readings := s.readings(t)
	if len(readings) != 1 || readings[0].GetAvailableNowMw() != 3_400_000 || readings[0].GetError() != "" ||
		len(readings[0].GetInverters()) != 1 || readings[0].GetInverters()[0].GetInverter() != "inverter-a:502" ||
		readings[0].GetInverters()[0].GetBatteryState() != inventoryv1.BatteryState_BATTERY_STATE_CHARGING {
		t.Fatalf("stored supply readings: %v", readings)
	}
	decisions := s.decisions(t)
	if len(decisions) != 6 {
		t.Fatalf("got %d stored decisions, want 6", len(decisions))
	}
	for _, d := range decisions {
		// Every decision points at the reading that caused it.
		if d.GetSupplyReadingId() != readings[0].GetId() || d.GetReason() != "supply_follow" ||
			d.GetOldLimitMw() != 600_000 || d.GetCluster() != "c1" || !d.GetDecidedAt().AsTime().Equal(_t0) {
			t.Errorf("stored decision: %v", d)
		}
	}

	// The tick is the controller's heartbeat: the limits are in force.
	if got := s.report(t, "node-a", 600_000).GetLimitsValidFor().AsDuration(); got != 15*time.Second {
		t.Errorf("limits valid for %s after a tick, want 15s", got)
	}

	// The GPUs still enforce 600 W: no agent has set anything. The same
	// supply brings a new reading every tick, and no new decision.
	s.clock.Advance(2 * time.Second)
	step(t, srv)
	s.clock.Advance(2 * time.Second)
	step(t, srv)
	if got := len(s.readings(t)); got != 3 {
		t.Errorf("got %d stored readings after three ticks, want 3", got)
	}
	if got := len(s.decisions(t)); got != 6 {
		t.Errorf("got %d stored decisions after three ticks, want the first 6", got)
	}
}

func TestControllerStaleSupplyFallbackAndRecovery(t *testing.T) {
	s := newTestSite(t)
	sup := &fakeSupply{err: errors.New("inverter offline")}
	srv := s.controller(sup, Config{
		StaleAfter:      15 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000, RaiseCooldown: 2 * time.Second},
	})

	// 1. Inverter offline on the first tick: every GPU to its safe limit,
	// 150 W on node-a and 300 W on node-b. The failed read is stored, and
	// it still renews the limits, so that agents apply the safe limits.
	step(t, srv)
	s.wantLimits(t, "inverter offline", 150_000, 300_000)
	readings := s.readings(t)
	if len(readings) != 1 || readings[0].GetError() != "inverter offline" {
		t.Fatalf("stored supply readings: %v", readings)
	}
	for _, d := range s.decisions(t) {
		if !d.GetStale() || d.GetReason() != "supply_stale" || d.GetSupplyReadingId() != readings[0].GetId() {
			t.Errorf("stored decision: %v", d)
		}
	}
	if got := s.report(t, "node-a", 600_000).GetLimitsValidFor().AsDuration(); got != 15*time.Second {
		t.Errorf("limits valid for %s after a tick with a failed read, want 15s", got)
	}

	// 2. Inverter back with 10 kW after the cooldown: every GPU to 600 W.
	sup.err = nil
	sup.sup = site.Supply{AvailableNowMW: 10_000_000}
	s.clock.Advance(3 * time.Second)
	step(t, srv)
	s.wantLimits(t, "inverter back", 600_000, 600_000)

	// 3. /healthz and /status.
	h := srv.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/status = %d, want 200", rec.Code)
	}
	var status map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if status["has_supply"] != true || status["stale"] != false {
		t.Fatalf("unexpected /status: %+v", status)
	}
	if nodes := status["cluster"].(map[string]any)["nodes"].([]any); len(nodes) != 2 {
		t.Fatalf("/status shows %d nodes, want the 2 of the inventory", len(nodes))
	}
	// A controller started with no zone keeps the site's clock in UTC.
	if zone := status["settings"].(map[string]any)["site_time_zone"]; zone != "UTC" {
		t.Fatalf("/status site_time_zone = %v, want UTC", zone)
	}
}

func TestControllerFollowsTheSettingsWithoutARestart(t *testing.T) {
	s := newTestSite(t)
	sup := &fakeSupply{sup: site.Supply{AvailableNowMW: 3_400_000}}
	// Started with a margin of 400 W: 3000 W for the site.
	srv := s.controller(sup, Config{DecisionOptions: decision.Options{MarginMW: 400_000}})

	step(t, srv)
	// Pool 2600 W, 1400 W over the lowest limits, of 2400 W of range:
	// 150 + 450*7/12 = 412 W, rounded down, and 300 + 300*7/12 = 475 W.
	s.wantLimits(t, "with the margin of the flag", 412_000, 475_000)

	// A stored margin of 0 takes the flag's place on the next tick.
	s.set(t, "controller.margin", "0", "controller.raise_cooldown", "0s",
		"controller.poll_interval", "500ms", "controller.supply_stale_after", "4s", "gpu.safe_limit", "200")
	s.clock.Advance(time.Second)
	step(t, srv)
	s.wantLimits(t, "with the stored margin", 487_000, 525_000)
	if got := srv.config(); got.PollInterval != 500*time.Millisecond || got.StaleAfter != 4*time.Second {
		t.Errorf("configuration after the settings changed: poll %s, stale after %s", got.PollInterval, got.StaleAfter)
	}

	// The inverter stops. 5 s on, the supply is stale by the stored 4 s,
	// and the GPUs go to the site's safe limit of 200 W, or to the lowest
	// limit they accept if that is more.
	sup.err = errors.New("inverter offline")
	s.clock.Advance(5 * time.Second)
	step(t, srv)
	s.wantLimits(t, "supply stale", 200_000, 300_000)

	// The stored values are removed: the flags are back.
	sup.err = nil
	s.set(t, "controller.margin", "", "controller.poll_interval", "", "controller.supply_stale_after", "")
	s.clock.Advance(time.Second)
	step(t, srv)
	s.wantLimits(t, "with the margin of the flag again", 412_000, 475_000)
	if got := srv.config(); got.PollInterval != 2*time.Second || got.StaleAfter != 15*time.Second {
		t.Errorf("configuration after the settings were removed: poll %s, stale after %s", got.PollInterval, got.StaleAfter)
	}
}

func TestControllerGivesAStaleNodeNoNewLimit(t *testing.T) {
	s := newTestSite(t)
	sup := &fakeSupply{sup: site.Supply{AvailableNowMW: 3_000_000}}
	srv := s.controller(sup, Config{})

	// node-b last reported 10 s ago, node-a now: node-b is stale. Its
	// 200 W + 2 x 600 W count as drawn, which leaves 1400 W for node-a's
	// GPUs: 350 W each.
	s.clock.Advance(10 * time.Second)
	s.report(t, "node-a", 600_000)
	step(t, srv)

	decisions := s.decisions(t)
	if len(decisions) != 4 {
		t.Fatalf("got %d decisions, want 4 for node-a only: %v", len(decisions), decisions)
	}
	for _, d := range decisions {
		if d.GetNodeName() != "node-a" || d.GetNewLimitMw() != 350_000 {
			t.Errorf("stored decision: %v", d)
		}
	}
}

func TestControllerClosedLoopWithTwoMockInverters(t *testing.T) {
	s := newTestSite(t)
	data, err := mock.Load("../../testdata/wattplane-sunspec-mock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	inv1, err := mock.NewServer(data, "midday_surplus", data.HowToServe.UnitID)
	if err != nil {
		t.Fatal(err)
	}
	addr1 := freeAddr(t)
	if err := inv1.Start(addr1); err != nil {
		t.Fatal(err)
	}
	defer inv1.Stop()

	inv2, err := mock.NewServer(data, "at_reserve", data.HowToServe.UnitID)
	if err != nil {
		t.Fatal(err)
	}
	addr2 := freeAddr(t)
	if err := inv2.Start(addr2); err != nil {
		t.Fatal(err)
	}
	defer inv2.Stop()

	c1, err := sunspec.Dial(addr1, data.HowToServe.UnitID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	c2, err := sunspec.Dial(addr2, data.HowToServe.UnitID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	mr, err := site.NewMultiReader(sunspec.NewSiteReader(c1), sunspec.NewSiteReader(c2))
	if err != nil {
		t.Fatal(err)
	}
	srv := s.controller(mr, Config{})

	// inv1 = 10 kW + inv2 = 0 W: 10 kW in all, which is every GPU at its
	// 600 W maximum, where they are already. Nothing to decide.
	step(t, srv)
	if got := s.decisions(t); len(got) != 0 {
		t.Fatalf("decisions with every GPU at its maximum: %v", got)
	}

	// inv1 to at_reserve: 0 W in all, every GPU to its lowest limit.
	if err := inv1.SetScenario("at_reserve"); err != nil {
		t.Fatal(err)
	}
	s.clock.Advance(2 * time.Second)
	step(t, srv)
	s.wantLimits(t, "at reserve", 150_000, 300_000)

	// Both inverters are in the stored reading, by their addresses.
	readings := s.readings(t)
	if len(readings) != 2 || len(readings[0].GetInverters()) != 2 ||
		readings[0].GetInverters()[1].GetInverter() != "inverter-b:502" || readings[0].GetAvailableNowMw() != 0 ||
		readings[1].GetAvailableNowMw() != 10_000_000 {
		t.Fatalf("stored supply readings: %v", readings)
	}
}

// pacedSupply is one inverter with 2,400 W of sun and a 20 kWh battery at
// 60% with a reserve of 10%: 10,000 Wh above the reserve. It can discharge
// at 1,500 W, so with no pacing 3,900 W are available.
func pacedSupply(t *testing.T, siteTime time.Time) site.Supply {
	t.Helper()
	sup, err := site.AggregateReadings([]site.Reading{{
		SiteTime: siteTime,
		PVW:      2400, SoCPct: 60, ReservePct: 10, RatedACW: 10000, CapacityWh: 20000, MaxDischargeW: 1500,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return sup
}

func TestControllerPacesTheBatteryUntilTheStoredTime(t *testing.T) {
	s := newTestSite(t)
	s.set(t, "controller.raise_cooldown", "0s")
	// 21:30 at the site.
	night := time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone)
	sup := &fakeSupply{sup: pacedSupply(t, night)}
	srv := s.controller(sup, Config{SiteZone: _siteZone})
	tick := func() *inventoryv1.SupplyReading {
		t.Helper()
		s.clock.Advance(3 * time.Second)
		step(t, srv)
		readings := s.readings(t)
		return readings[0]
	}
	noBudget := func(when string, r *inventoryv1.SupplyReading) {
		t.Helper()
		if r.UsableWh != nil || r.BatteryShareMw != nil || r.BudgetMw != nil || r.GetBudgetRule() != "" {
			t.Errorf("%s: the reading has a budget: %v", when, r)
		}
	}
	wantBudget := func(when string, r *inventoryv1.SupplyReading, usableWh float64, shareMW, budgetMW int64, rule string) {
		t.Helper()
		if r.UsableWh == nil || r.BatteryShareMw == nil || r.BudgetMw == nil {
			t.Fatalf("%s: the reading has no budget: %v", when, r)
		}
		if r.GetUsableWh() != usableWh || r.GetBatteryShareMw() != shareMW || r.GetBudgetMw() != budgetMW || r.GetBudgetRule() != rule {
			t.Errorf("%s: usable %v Wh, share %d mW, budget %d mW, rule %q; want %v, %d, %d, %q", when,
				r.GetUsableWh(), r.GetBatteryShareMw(), r.GetBudgetMw(), r.GetBudgetRule(), usableWh, shareMW, budgetMW, rule)
		}
	}
	reasons := func(from int) map[string]int {
		t.Helper()
		out := make(map[string]int)
		all := s.decisions(t)
		for _, d := range all[:len(all)-from] {
			out[d.GetReason()]++
		}
		return out
	}

	// No value stored: today's behavior. 3,900 W, less 400 W of base
	// power, is 3,500 W for the GPUs, 2,300 W over their lowest limits, of
	// 2,400 W of range: 150 + 450*23/24 = 581 W and 300 + 300*23/24 = 587 W, rounded down.
	noBudget("nothing stored", tick())
	s.wantLimits(t, "nothing stored", 581_000, 587_000)
	unpaced := len(s.decisions(t))
	if got := reasons(0); got["supply_follow"] != unpaced || unpaced != 6 {
		t.Errorf("nothing stored: decisions %v, want 6 of supply_follow", got)
	}

	// The time is stored. The controller reads it on its next tick, after
	// that tick's reading is stored, and paces from the tick after.
	s.set(t, "controller.battery_until", "07:30")
	noBudget("the tick that reads the setting", tick())
	s.wantLimits(t, "the tick that reads the setting", 581_000, 587_000)

	// 10,000 Wh over the 10 hours to 07:30 is 1,000 W of the battery's
	// 1,500 W. With the sun: 3,400 W, which is 487 W and 525 W.
	r := tick()
	wantBudget("paced", r, 10000, 1_000_000, 3_400_000, "battery_paced")
	s.wantLimits(t, "paced", 487_000, 525_000)
	if got := reasons(unpaced); got["battery_paced"] != 6 || len(got) != 1 {
		t.Errorf("paced: decisions %v, want 6 of battery_paced", got)
	}
	for _, d := range s.decisions(t)[:6] {
		if d.GetAvailableSiteMw() != 3_400_000 || d.GetSupplyReadingId() != r.GetId() {
			t.Errorf("paced: decision %v, want available 3400000 mW from reading %d", d, r.GetId())
		}
	}

	// The margin still comes off the budget: 3,000 W, which is 413 W and
	// 475 W.
	s.set(t, "controller.margin", "400")
	tick()
	s.wantLimits(t, "paced, the tick that reads the margin", 412_000, 475_000)
	wantBudget("paced, with a margin", tick(), 10000, 1_000_000, 3_400_000, "battery_paced")
	s.wantLimits(t, "paced, with a margin", 412_000, 475_000)
	s.set(t, "controller.margin", "")
	tick()
	s.wantLimits(t, "paced, the margin removed", 487_000, 525_000)

	// 07:00 at the site: 10,000 Wh over half an hour is more than the
	// battery can discharge. The share is its whole 1,500 W, the rule is
	// "supply" and the decisions carry the plan's own reason.
	before := len(s.decisions(t))
	sup.sup = pacedSupply(t, time.Date(2000, 3, 21, 7, 0, 0, 0, _siteZone))
	wantBudget("more than the battery can discharge", tick(), 10000, 1_500_000, 3_900_000, "supply")
	s.wantLimits(t, "more than the battery can discharge", 581_000, 587_000)
	if got := reasons(before); got["supply_follow"] != 6 || len(got) != 1 {
		t.Errorf("rule supply: decisions %v, want 6 of supply_follow", got)
	}

	// An inverter that gives no time: the hours are counted from real
	// time on the site's clock. The test's clock is near 12:00 UTC, 22:00
	// at the site: 10,000 Wh over about 9.5 hours is 1,050 W, and 3,450 W
	// is 496 W and 531 W.
	sup.sup = pacedSupply(t, time.Time{})
	r = tick()
	wantBudget("no site time", r, 10000, 1_050_000, 3_450_000, "battery_paced")
	s.wantLimits(t, "no site time", 496_000, 531_000)
	if r.GetSiteTime() != nil {
		t.Errorf("no site time: the reading has site_time %v", r.GetSiteTime().AsTime())
	}

	// A failed read stores no budget, and the plan goes on with the last
	// good reading's.
	sup.err = errors.New("inverter offline")
	r = tick()
	noBudget("failed read", r)
	if r.GetError() == "" {
		t.Errorf("failed read: the reading has no error: %v", r)
	}
	s.wantLimits(t, "failed read", 496_000, 531_000)
	sup.err = nil

	// The stored time is removed: from the tick after the one that reads
	// that, today's behavior again.
	s.set(t, "controller.battery_until", "")
	tick()
	s.wantLimits(t, "the tick that reads the removal", 496_000, 531_000)
	noBudget("removed", tick())
	s.wantLimits(t, "removed", 581_000, 587_000)
}

func TestControllerHoldsOneLimitWhateverTheSupply(t *testing.T) {
	s := newTestSite(t)
	night := time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone)
	sup := &fakeSupply{sup: pacedSupply(t, night)}
	srv := s.controller(sup, Config{SiteZone: _siteZone})
	tick := func() *inventoryv1.SupplyReading {
		t.Helper()
		s.clock.Advance(3 * time.Second)
		step(t, srv)
		return s.readings(t)[0]
	}

	// Paced: 487 W and 525 W, as in the test above.
	s.set(t, "controller.battery_until", "07:30", "controller.raise_cooldown", "0s")
	tick()
	s.wantLimits(t, "the tick that reads the settings", 581_000, 587_000)
	tick()
	s.wantLimits(t, "paced", 487_000, 525_000)

	// A held limit wins over the pacing, from the tick after the one that
	// reads it. 350 W fits every GPU's range.
	s.set(t, "controller.hold_limit", "350")
	tick()
	s.wantLimits(t, "the tick that reads the held limit", 487_000, 525_000)
	before := len(s.decisions(t))
	r := tick()
	s.wantLimits(t, "held", 350_000, 350_000)
	// The supply is stored as usual, with the rule and no budget.
	if r.GetBudgetRule() != "held" || r.UsableWh != nil || r.BatteryShareMw != nil || r.BudgetMw != nil ||
		r.GetPvMw() != 2_400_000 || r.GetSiteTime() == nil || len(r.GetInverters()) != 1 {
		t.Errorf("held reading: %v", r)
	}
	held := s.decisions(t)
	held = held[:len(held)-before]
	if len(held) != 6 {
		t.Fatalf("%d decisions when the limit was held, want 6", len(held))
	}
	for _, d := range held {
		if d.GetReason() != "held" || d.GetNewLimitMw() != 350_000 || d.GetSupplyReadingId() != r.GetId() {
			t.Errorf("held decision: %v", d)
		}
	}

	// The supply falls to nothing: the limit stays, and nothing is decided.
	empty := pacedSupply(t, night.Add(6*time.Hour))
	empty.AvailableNowMW, empty.PVMW = 0, 0
	sup.sup = empty
	if r := tick(); r.GetBudgetRule() != "held" || r.GetAvailableNowMw() != 0 {
		t.Errorf("held reading with no supply: %v", r)
	}
	s.wantLimits(t, "held, no supply", 350_000, 350_000)
	if got := len(s.decisions(t)); got != before+6 {
		t.Errorf("%d more decisions while the limit was held and nothing changed", got-before-6)
	}

	// A limit below a GPU's range is fitted into it.
	s.set(t, "controller.hold_limit", "200")
	tick()
	s.wantLimits(t, "the tick that reads the new held limit", 350_000, 350_000)
	tick()
	s.wantLimits(t, "held at 200 W", 200_000, 300_000)

	// The inverter stops: a supply that cannot be seen still sends every
	// GPU to its safe limit.
	sup.err = errors.New("inverter offline")
	for range 6 {
		// The nodes keep reporting while the readings fail for 18 s.
		s.clock.Advance(3 * time.Second)
		step(t, srv)
		s.wanted(t)
	}
	s.wantLimits(t, "held, supply stale", 150_000, 300_000)
	if d := s.decisions(t)[0]; d.GetReason() != "supply_stale" {
		t.Errorf("decision with a stale supply: %v", d)
	}
	sup.err = nil
	sup.sup = pacedSupply(t, night)
	tick()
	s.wantLimits(t, "held again", 200_000, 300_000)

	// Removed: the pacing is back from the tick after.
	s.set(t, "controller.hold_limit", "")
	tick()
	s.wantLimits(t, "the tick that reads the removal", 200_000, 300_000)
	if r := tick(); r.GetBudgetRule() != "battery_paced" {
		t.Errorf("reading after the held limit was removed: %v", r)
	}
	s.wantLimits(t, "paced again", 487_000, 525_000)
}

func TestControllerGivesFirmGPUsThePoolFirst(t *testing.T) {
	s := newTestSite(t)
	// Two GPUs of node-a run firm work. The agents say so in their samples.
	s.firm = map[string]bool{"GPU-A0": true, "GPU-A1": true}
	s.wanted(t)

	// 2,800 W for the site: 400 W of base power and 1,200 W of lowest
	// limits leave 1,200 W. 900 W brings the two firm GPUs from 150 W to
	// 600 W. The 300 W left is a fifth of the flexible GPUs' room: 150 W +
	// 90 W on node-a, 300 W + 60 W on node-b.
	sup := &fakeSupply{sup: site.Supply{AvailableNowMW: 2_800_000}}
	srv := s.controller(sup, Config{})
	step(t, srv)

	want := map[string]int64{
		"GPU-A0": 600_000, "GPU-A1": 600_000, "GPU-A2": 240_000, "GPU-A3": 240_000,
		"GPU-B0": 360_000, "GPU-B1": 360_000,
	}
	got := s.wanted(t)
	for uuid, mw := range want {
		// A GPU left at the 600 W it had gets no decision and no wanted limit.
		if g, ok := got[uuid]; (ok && g != mw) || (!ok && mw != 600_000) {
			t.Errorf("%s wanted at %d mW, want %d", uuid, g, mw)
		}
	}

	// Each decision carries the class its GPU had.
	decisions := s.decisions(t)
	if len(decisions) != 4 {
		t.Fatalf("got %d decisions, want 4: the firm GPUs stay at 600 W", len(decisions))
	}
	for _, d := range decisions {
		if d.GetWorkloadClass() != inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE {
			t.Errorf("decision for %s has class %s", d.GetGpuUuid(), d.GetWorkloadClass())
		}
	}

	// /status adds each class up.
	s.clock.Advance(2 * time.Second)
	step(t, srv)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	var status struct {
		Classes map[string]ClassTotal `json:"classes"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if got, want := status.Classes["firm"], (ClassTotal{GPUs: 2, LimitMW: 1_200_000, DrawMW: 1_200_000}); got != want {
		t.Errorf("/status firm: %+v, want %+v", got, want)
	}
	if got, want := status.Classes["flexible"], (ClassTotal{GPUs: 4, LimitMW: 1_200_000, DrawMW: 2_400_000}); got != want {
		t.Errorf("/status flexible: %+v, want %+v", got, want)
	}
}

func TestControllerLeavesTheReserveMarginInTheBattery(t *testing.T) {
	s := newTestSite(t)
	// 21:30 at the site: 10 hours to 07:30. The battery holds 60% of
	// 20,000 Wh with a reserve of 10%, and the sun gives 2,400 W.
	night := time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone)
	sup := &fakeSupply{sup: pacedSupply(t, night)}
	// Started with a margin of 5 points.
	srv := s.controller(sup, Config{SiteZone: _siteZone, ReserveMarginPct: 5})
	tick := func() *inventoryv1.SupplyReading {
		t.Helper()
		s.clock.Advance(3 * time.Second)
		step(t, srv)
		return s.readings(t)[0]
	}
	want := func(when string, r *inventoryv1.SupplyReading, usableWh float64, shareMW, budgetMW int64) {
		t.Helper()
		if r.UsableWh == nil || r.GetUsableWh() != usableWh || r.GetBatteryShareMw() != shareMW || r.GetBudgetMw() != budgetMW {
			t.Errorf("%s: usable %v Wh, share %d mW, budget %d mW; want %v, %d, %d", when,
				r.GetUsableWh(), r.GetBatteryShareMw(), r.GetBudgetMw(), usableWh, shareMW, budgetMW)
		}
	}

	s.set(t, "controller.battery_until", "07:30")
	tick()
	// Nothing stored for the margin: the 5 points the controller was
	// started with. 45 points of 20,000 Wh are 9,000 Wh: 900 W over the
	// 10 hours.
	want("the start-up margin", tick(), 9000, 900_000, 3_300_000)

	// A stored margin takes its place from the tick after the one that
	// reads it: 40 points are 8,000 Wh, 800 W.
	s.set(t, "controller.reserve_margin", "10")
	want("the tick that reads the margin", tick(), 9000, 900_000, 3_300_000)
	want("the stored margin", tick(), 8000, 800_000, 3_200_000)

	// Removed: the start-up value again.
	s.set(t, "controller.reserve_margin", "")
	tick()
	want("the margin removed", tick(), 9000, 900_000, 3_300_000)
}

func TestControllerSavesForTheNightWhenReadyByIsStored(t *testing.T) {
	s := newTestSite(t)
	// 10:30 at the site, by day. The battery holds 60% of 20,000 Wh with a
	// reserve of 10%: 10,000 Wh usable, 18,000 Wh when full. The sun
	// gives 2,400 W.
	day := time.Date(2000, 3, 20, 10, 30, 0, 0, _siteZone)
	sup := &fakeSupply{sup: pacedSupply(t, day)}
	srv := s.controller(sup, Config{SiteZone: _siteZone, NightAllowancePct: 10})
	tick := func() *inventoryv1.SupplyReading {
		t.Helper()
		s.clock.Advance(3 * time.Second)
		// Both nodes keep reporting: a stale node is not in the lowest draw.
		s.report(t, "node-a", 600_000)
		s.report(t, "node-b", 600_000)
		step(t, srv)
		return s.readings(t)[0]
	}
	s.set(t, "controller.battery_until", "07:30", "controller.raise_cooldown", "0s")
	tick()
	// No ready_by: PaceBattery's budget, and no night need on the reading.
	r := tick()
	if r.NightNeedWh != nil || r.GetBudgetRule() == "night_saving" {
		t.Errorf("with no ready_by: night need %v, rule %q", r.NightNeedWh, r.GetBudgetRule())
	}

	// The lowest draw is the fleet's: every node's base power plus every
	// GPU's lowest limit.
	lowest := LowestDrawMW(srv.lastCluster)
	if lowest <= 0 {
		t.Fatalf("the test site's lowest draw is %d mW", lowest)
	}
	// By day the night is the 17 hours from 14:30 to 07:30. Its need,
	// with the allowance of 10%, is held to 90% of the 18,000 Wh.
	need := min(float64(lowest)/1000*17*1.1, 16_200)
	// 4 hours to ready_by.
	wantBudget := max(2_400_000+int64(math.Round((10_000-need)/4*1000)), lowest)

	s.set(t, "controller.ready_by", "14:30")
	if r := tick(); r.NightNeedWh != nil {
		t.Errorf("the tick that reads ready_by: night need %v", r.GetNightNeedWh())
	}
	before := len(s.decisions(t))
	r = tick()
	if r.NightNeedWh == nil || math.Abs(r.GetNightNeedWh()-need) > 1e-6 || r.GetBudgetRule() != "night_saving" ||
		r.GetBudgetMw() != wantBudget || r.GetBatteryShareMw() != 0 || r.GetUsableWh() != 10_000 {
		t.Errorf("saving: need %v Wh, rule %q, budget %d mW, share %d mW, usable %v Wh; want %v, night_saving, %d, 0, 10000",
			r.GetNightNeedWh(), r.GetBudgetRule(), r.GetBudgetMw(), r.GetBatteryShareMw(), r.GetUsableWh(), need, wantBudget)
	}
	// The decisions made under it carry the rule as their reason.
	made := s.decisions(t)
	made = made[:len(made)-before]
	if len(made) == 0 {
		t.Fatal("no decision when the day's rule cut the budget")
	}
	for _, d := range made {
		if d.GetReason() != "night_saving" || d.GetNewLimitMw() >= d.GetOldLimitMw() {
			t.Errorf("decision %v: want a lower limit with the reason night_saving", d)
		}
	}

	// Removed: PaceBattery's budget again, from the tick after.
	s.set(t, "controller.ready_by", "")
	tick()
	if r := tick(); r.NightNeedWh != nil || r.GetBudgetRule() == "night_saving" {
		t.Errorf("ready_by removed: night need %v, rule %q", r.NightNeedWh, r.GetBudgetRule())
	}
}
