// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

// fleetStore is an inventory in memory with the fleet of the kind cluster:
// two nodes of four GPUs of 100 W to 350 W. F0 to F3 run firm work and X0
// to X3 flexible work, each for a pod. Its agents set a wanted limit on the
// GPU one tick after it was decided, as an agent's report does.
type fleetStore struct {
	nodes    []inventory.Node
	settings inventory.Settings
	// pending are the limits decided on the last tick, not yet enforced.
	pending   map[string]int64
	decisions []inventory.Decision
	// outside is the budget from outside in force, sent with every
	// snapshot.
	outside *inventory.OutsideBudget
	// budgets and outsides are what each reading was stored with.
	budgets  []*inventory.Budget
	outsides []*inventory.OutsideBudget
}

func newFleetStore() *fleetStore {
	f := &fleetStore{pending: map[string]int64{}}
	for n, class := range []inventory.Class{inventory.ClassFirm, inventory.ClassFlexible} {
		node := inventory.Node{Cluster: "c1", Name: fmt.Sprintf("node-%d", n), Status: inventory.NodeLive}
		for i := range 4 {
			uuid := fmt.Sprintf("%s%d", map[inventory.Class]string{inventory.ClassFirm: "F", inventory.ClassFlexible: "X"}[class], i)
			node.GPUs = append(node.GPUs, inventory.GPU{
				UUID: uuid, MinLimitMW: 100_000, MaxLimitMW: 350_000, EnforcedLimitMW: 350_000,
				Class: class, UtilizationPct: 100, Namespace: "demo", Pod: "pod-" + uuid,
			})
		}
		f.nodes = append(f.nodes, node)
	}
	return f
}

func (f *fleetStore) gpu(uuid string) *inventory.GPU {
	for n := range f.nodes {
		for g := range f.nodes[n].GPUs {
			if f.nodes[n].GPUs[g].UUID == uuid {
				return &f.nodes[n].GPUs[g]
			}
		}
	}
	panic("no GPU " + uuid)
}

func (f *fleetStore) RecordSupply(_ context.Context, _ time.Time, _ site.Supply, budget *inventory.Budget, outside *inventory.OutsideBudget, _ error) (int64, error) {
	f.budgets = append(f.budgets, budget)
	f.outsides = append(f.outsides, outside)
	return int64(len(f.budgets)), nil
}

// Snapshot is the fleet as the agents last reported it: the limits decided
// on the tick before are enforced by now.
func (f *fleetStore) Snapshot(context.Context) (inventory.ClusterSnapshot, error) {
	for uuid, mw := range f.pending {
		f.gpu(uuid).EnforcedLimitMW = mw
	}
	clear(f.pending)
	snap := inventory.ClusterSnapshot{Settings: f.settings, OutsideBudget: f.outside}
	for _, n := range f.nodes {
		n.GPUs = append([]inventory.GPU(nil), n.GPUs...)
		snap.Nodes = append(snap.Nodes, n)
	}
	return snap, nil
}

func (f *fleetStore) RecordDecisions(_ context.Context, _ int64, decisions []inventory.Decision) error {
	for _, d := range decisions {
		f.gpu(d.GPUUUID).DesiredLimitMW = d.NewLimitMW
		f.pending[d.GPUUUID] = d.NewLimitMW
	}
	f.decisions = append(f.decisions, decisions...)
	return nil
}

// limits returns the limit wanted for each GPU, in watts.
func (f *fleetStore) limits() map[string]int64 {
	out := map[string]int64{}
	for _, n := range f.nodes {
		for _, g := range n.GPUs {
			out[g.UUID] = g.CurrentLimitMW() / 1000
		}
	}
	return out
}

// boundW is the most the GPUs can draw now, in watts: for each, the limit
// it enforces, or the one wanted for it if that is higher.
func (f *fleetStore) boundW() int64 {
	var sum int64
	for _, n := range f.nodes {
		for _, g := range n.GPUs {
			enforced := g.EnforcedLimitMW
			if mw, ok := f.pending[g.UUID]; ok && mw < enforced {
				// A lower limit not yet set: the GPU still enforces
				// the old one.
				sum += enforced
				continue
			}
			sum += max(enforced, g.CurrentLimitMW())
		}
	}
	return sum / 1000
}

type idleSite struct {
	t     *testing.T
	store *fleetStore
	clock *clock
	srv   *Server
	logs  *strings.Builder
	// poolW is what the supply leaves for the GPUs: the nodes have no
	// base power.
	poolW int64
}

func newIdleSite(t *testing.T, poolW int64, cfg Config) *idleSite {
	t.Helper()
	s := &idleSite{t: t, store: newFleetStore(), clock: &clock{now: _t0}, logs: &strings.Builder{}, poolW: poolW}
	cfg.Logger = log.New(s.logs, "", 0)
	cfg.Now = s.clock.Now
	if cfg.DecisionOptions == (decision.Options{}) {
		// Raises are not held back, so that a tick shows what the rule
		// of this test does.
		cfg.DecisionOptions = decision.Options{MinRaiseMW: 5_000}
	}
	s.srv = settled(New(&fakeSupply{sup: site.Supply{AvailableNowMW: poolW * 1000}}, s.store, cfg))
	return s
}

// tick runs one control tick two seconds after the last, and checks that
// the GPUs cannot draw more than the pool.
func (s *idleSite) tick() {
	s.t.Helper()
	s.clock.Advance(2 * time.Second)
	if err := s.srv.Step(context.Background()); err != nil {
		s.t.Fatalf("Step: %v", err)
	}
	// The fleet starts with every GPU at its highest limit, as GPUs do:
	// the first tick lowers them, and the tick after sees that enforced.
	if s.clock.Now().Sub(_t0) <= 4*time.Second {
		return
	}
	if got := s.store.boundW(); got > s.poolW {
		s.t.Fatalf("after the tick at %s the GPUs can draw %d W of a pool of %d W: %v",
			s.clock.Now().Sub(_t0), got, s.poolW, s.store.limits())
	}
}

func (s *idleSite) want(when string, want map[string]int64) {
	s.t.Helper()
	got := s.store.limits()
	for uuid, w := range want {
		if got[uuid] != w {
			s.t.Errorf("%s: %s at %d W, want %d (all: %v)", when, uuid, got[uuid], w, got)
		}
	}
}

var _releaseOn = Config{IdleRelease: true, IdleBelowPct: 5, IdleAfter: 10 * time.Second}

// Eight GPUs and a pool that covers half of what they take: two idle firm
// GPUs fall to their lowest limit after idle_after, and the power they held
// goes to the busy firm GPUs first.
func TestIdleFirmGPUsGiveTheirPowerToBusyFirmGPUs(t *testing.T) {
	// 1,300 W: 800 W of lowest limits and 500 W over. By class only, each
	// firm GPU gets 225 W.
	s := newIdleSite(t, 1_300, _releaseOn)
	s.store.gpu("F2").UtilizationPct = 0
	s.store.gpu("F3").UtilizationPct = 4.9
	byClass := map[string]int64{"F0": 225, "F1": 225, "F2": 225, "F3": 225, "X0": 100, "X1": 100, "X2": 100, "X3": 100}

	// Idle for 2, 4, 6 and 8 seconds: not released yet.
	for range 5 {
		s.tick()
		s.want("before idle_after", byClass)
	}
	// Idle for 10 seconds: released on this tick.
	s.tick()
	s.want("on the tick of the release", map[string]int64{"F0": 225, "F1": 225, "F2": 100, "F3": 100})
	s.tick()
	s.tick()
	s.want("after the release", map[string]int64{
		"F0": 350, "F1": 350, "F2": 100, "F3": 100, "X0": 100, "X1": 100, "X2": 100, "X3": 100,
	})

	reasons := map[string]string{}
	for _, d := range s.store.decisions {
		if d.NewLimitMW == 100_000 && d.OldLimitMW == 225_000 {
			reasons[d.GPUUUID] = d.Reason
		}
	}
	if reasons["F2"] != decision.ReasonIdleRelease || reasons["F3"] != decision.ReasonIdleRelease || len(reasons) != 2 {
		t.Errorf("reasons of the drops from 225 W to 100 W: %v, want idle_release for F2 and F3", reasons)
	}
	if !strings.Contains(s.logs.String(), "gpu=F2 pod=demo/pod-F2: no work for 10s; it gives up its power") {
		t.Errorf("the log does not say that F2 was released:\n%s", s.logs.String())
	}
}

// A released GPU that turns busy is back at its class's share within a few
// ticks, and on every tick in between the GPUs cannot draw more than the
// pool: tick checks that.
func TestAReleasedGPUThatTurnsBusyIsBackAtItsShare(t *testing.T) {
	s := newIdleSite(t, 1_300, _releaseOn)
	s.store.gpu("F2").UtilizationPct = 0
	s.store.gpu("F3").UtilizationPct = 0
	for range 9 {
		s.tick()
	}
	s.want("released", map[string]int64{"F0": 350, "F1": 350, "F2": 100, "F3": 100})

	// F2 works again. Three firm GPUs share the 500 W: 266 W each.
	s.store.gpu("F2").UtilizationPct = 80
	before := len(s.store.decisions)
	s.tick()
	s.want("on the tick of the wake", map[string]int64{"F0": 266, "F1": 266, "F2": 100, "F3": 100})
	ticks := 1
	for ; ticks < 5 && s.store.limits()["F2"] != 266; ticks++ {
		s.tick()
	}
	s.want("after the wake", map[string]int64{
		"F0": 266, "F1": 266, "F2": 266, "F3": 100, "X0": 100, "X1": 100, "X2": 100, "X3": 100,
	})
	if ticks > 3 {
		t.Errorf("F2 was at its share %d ticks after it woke, want within 3", ticks)
	}
	var wake []inventory.Decision
	for _, d := range s.store.decisions[before:] {
		if d.GPUUUID == "F2" {
			wake = append(wake, d)
		}
	}
	if len(wake) != 1 || wake[0].Reason != decision.ReasonIdleWake || wake[0].NewLimitMW != 266_000 {
		t.Errorf("decisions for F2 after it woke: %+v, want one raise to 266 W as idle_wake", wake)
	}

	// The use of a GPU that dips below the threshold for less than
	// idle_after does not release it.
	s.store.gpu("F2").UtilizationPct = 0
	for range 3 {
		s.tick()
	}
	s.store.gpu("F2").UtilizationPct = 50
	for range 6 {
		s.tick()
	}
	s.want("after a short dip", map[string]int64{"F2": 266})
}

// One idle firm GPU does not stop flexible GPUs from being raised.
func TestAnIdleFirmGPUDoesNotStopFlexibleGPUsBeingRaised(t *testing.T) {
	// 2,200 W: with F3 released, the three busy firm GPUs take 1,050 W
	// and the flexible ones share 650 W, 100 W + 162 W each.
	s := newIdleSite(t, 2_200, _releaseOn)
	s.store.gpu("F3").UtilizationPct = 0
	for range 9 {
		s.tick()
	}
	s.want("with F3 released", map[string]int64{
		"F0": 350, "F1": 350, "F2": 350, "F3": 100, "X0": 262, "X1": 262, "X2": 262, "X3": 262,
	})
}

// A GPU that no pod uses is released at once.
func TestAGPUWithNoPodIsReleasedAtOnce(t *testing.T) {
	s := newIdleSite(t, 1_300, _releaseOn)
	x3 := s.store.gpu("X3")
	x3.UtilizationPct, x3.Namespace, x3.Pod = 0, "", ""
	f3 := s.store.gpu("F3")
	f3.UtilizationPct, f3.Namespace, f3.Pod = 0, "", ""
	s.tick()
	s.want("on the first tick", map[string]int64{"F3": 100, "X3": 100})
	s.tick()
	s.tick()
	// 500 W over the lowest limits for three firm GPUs.
	s.want("after it", map[string]int64{"F0": 266, "F1": 266, "F2": 266, "F3": 100})
	if !strings.Contains(s.logs.String(), "gpu=F3: no pod uses it; it gives up its power") {
		t.Errorf("the log does not say that F3 was released:\n%s", s.logs.String())
	}
}

// With idle_release off, idle GPUs keep their share, and the decisions are
// those of the plan by class.
func TestIdleReleaseOffSharesByClassOnly(t *testing.T) {
	s := newIdleSite(t, 1_300, Config{IdleBelowPct: 5, IdleAfter: 10 * time.Second})
	s.store.gpu("F2").UtilizationPct = 0
	x3 := s.store.gpu("X3")
	x3.UtilizationPct, x3.Namespace, x3.Pod = 0, "", ""
	for range 9 {
		s.tick()
	}
	s.want("off", map[string]int64{"F0": 225, "F1": 225, "F2": 225, "F3": 225, "X0": 100, "X1": 100, "X2": 100, "X3": 100})
	for _, d := range s.store.decisions {
		if d.Reason != "supply_follow" {
			t.Errorf("decision %+v, want every reason supply_follow", d)
		}
	}
}

// The settings stored in the inventory turn idle release on and off with
// no restart, and /status says which GPUs are idle.
func TestIdleReleaseFollowsTheStoredSettings(t *testing.T) {
	s := newIdleSite(t, 1_300, Config{IdleBelowPct: 5, IdleAfter: time.Hour})
	s.store.gpu("F2").UtilizationPct = 0
	s.tick()
	s.want("off", map[string]int64{"F2": 225})

	on, after := true, 4*time.Second
	s.store.settings.IdleRelease, s.store.settings.IdleAfter = &on, &after
	for range 4 {
		s.tick()
	}
	s.want("turned on", map[string]int64{"F0": 266, "F1": 266, "F2": 100, "F3": 266})

	rec := httptest.NewRecorder()
	s.srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	var status struct {
		IdleGPUs []IdleGPU      `json:"idle_gpus"`
		Settings map[string]any `json:"settings"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	// F2 was first seen, idle, on the first tick.
	if len(status.IdleGPUs) != 1 || status.IdleGPUs[0].UUID != "F2" || !status.IdleGPUs[0].Released ||
		!status.IdleGPUs[0].IdleSince.Equal(_t0.Add(2*time.Second)) {
		t.Errorf("/status idle_gpus = %+v, want F2 released, idle since the first tick", status.IdleGPUs)
	}
	if status.Settings["idle_release"] != true || status.Settings["idle_after"] != "4s" || status.Settings["idle_below_pct"] != 5.0 {
		t.Errorf("/status settings = %v, want idle release on, after 4s, below 5", status.Settings)
	}

	// Turned off again: F2 gets its share by class back, in two moves as
	// a GPU that woke does.
	off := false
	s.store.settings.IdleRelease = &off
	s.tick()
	s.want("on the tick it is turned off", map[string]int64{"F0": 225, "F1": 225, "F2": 100, "F3": 225})
	for range 2 {
		s.tick()
	}
	s.want("turned off", map[string]int64{"F0": 225, "F1": 225, "F2": 225, "F3": 225})
}

// While one limit is held on every GPU, idle GPUs keep it.
func TestIdleReleaseDoesNotApplyWhileALimitIsHeld(t *testing.T) {
	s := newIdleSite(t, 1_300, _releaseOn)
	held := int64(150_000)
	s.store.settings.HoldLimitMW = &held
	s.store.gpu("F2").UtilizationPct = 0
	for range 9 {
		s.tick()
	}
	for uuid, w := range s.store.limits() {
		if w != 150 {
			t.Errorf("%s at %d W, want the held 150 W", uuid, w)
		}
	}
	// The hold starts one tick after the tick that reads the setting.
	for _, d := range s.store.decisions[8:] {
		if d.Reason != decision.ReasonHeld {
			t.Errorf("decision %+v, want every reason held", d)
		}
	}
}

// A decision made because a GPU is idle, or woke, keeps its reason when
// the battery is paced; the others take the budget's rule.
func TestIdleReasonsAreKeptWhenTheBatteryIsPaced(t *testing.T) {
	// No sun, and 10,000 Wh above the reserve to last the eight hours
	// until 06:00: a budget of 1,250 W.
	sup, err := site.AggregateReadings([]site.Reading{{
		SiteTime: time.Date(2026, 1, 15, 22, 0, 0, 0, time.UTC),
		SoCPct:   60, ReservePct: 10, RatedACW: 10000, CapacityWh: 20000, MaxDischargeW: 5000,
	}})
	if err != nil {
		t.Fatal(err)
	}
	s := newIdleSite(t, 0, _releaseOn)
	s.srv.supply = &fakeSupply{sup: sup}
	s.store.settings.BatteryUntil = "06:00"
	s.store.gpu("F3").UtilizationPct = 0

	var rule string
	for range 12 {
		s.clock.Advance(2 * time.Second)
		step(t, s.srv)
	}
	s.store.gpu("F3").UtilizationPct = 100
	for range 6 {
		s.clock.Advance(2 * time.Second)
		step(t, s.srv)
	}
	seen := map[string]bool{}
	for _, d := range s.store.decisions {
		seen[d.Reason] = true
		if d.Reason != decision.ReasonIdleRelease && d.Reason != decision.ReasonIdleWake {
			rule = d.Reason
		}
	}
	if !seen[decision.ReasonIdleRelease] || !seen[decision.ReasonIdleWake] {
		t.Errorf("reasons %v, want idle_release and idle_wake among them", seen)
	}
	if rule != inventory.RuleBatteryPaced {
		t.Errorf("the other decisions carry %q, want %q", rule, inventory.RuleBatteryPaced)
	}
}
