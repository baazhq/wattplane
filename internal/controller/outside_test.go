// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventory"
)

// setBudget hands the test site a budget from outside, in watts.
func (s *testSite) setBudget(t *testing.T, watts int64, d time.Duration) *inventoryv1.OutsideBudget {
	t.Helper()
	resp, err := s.budgets.SetBudget(context.Background(), &inventoryv1.SetBudgetRequest{
		BudgetMw: proto.Int64(watts * 1000),
		End:      &inventoryv1.SetBudgetRequest_ValidFor{ValidFor: durationpb.New(d)},
		Source:   "test",
	})
	if err != nil {
		t.Fatalf("SetBudget: %v", err)
	}
	return resp.GetBudget()
}

func (s *testSite) clearBudget(t *testing.T) {
	t.Helper()
	if _, err := s.budgets.ClearBudget(context.Background(), &inventoryv1.ClearBudgetRequest{}); err != nil {
		t.Fatalf("ClearBudget: %v", err)
	}
}

// outsideRun is a test site with a controller and a tick that keeps both
// nodes reporting.
type outsideRun struct {
	*testSite
	t   *testing.T
	sup *fakeSupply
	srv *Server
}

func newOutsideRun(t *testing.T, siteTime time.Time, cfg Config) *outsideRun {
	t.Helper()
	s := newTestSite(t)
	s.set(t, "controller.raise_cooldown", "0s")
	cfg.SiteZone = _siteZone
	sup := &fakeSupply{sup: pacedSupply(t, siteTime)}
	return &outsideRun{testSite: s, t: t, sup: sup, srv: s.controller(sup, cfg)}
}

// tick runs one control tick three seconds after the last and returns its
// reading and the decisions made on it.
func (r *outsideRun) tick() (*inventoryv1.SupplyReading, []*inventoryv1.Decision) {
	r.t.Helper()
	r.clock.Advance(3 * time.Second)
	r.report(r.t, "node-a", 600_000)
	r.report(r.t, "node-b", 600_000)
	step(r.t, r.srv)
	reading := r.readings(r.t)[0]
	var made []*inventoryv1.Decision
	for _, d := range r.decisions(r.t) {
		if d.GetSupplyReadingId() == reading.GetId() {
			made = append(made, d)
		}
	}
	return reading, made
}

// wantedTotal is the limits wanted for the GPUs, added up.
func (r *outsideRun) wantedTotal(t *testing.T) int64 {
	t.Helper()
	var mw int64
	for _, w := range r.wanted(t) {
		mw += w
	}
	return mw
}

// wantReading checks what a reading says of the budget: budget_mw (-1 for
// none), its rule, and the budget from outside in force (nil for none).
func wantReading(t *testing.T, when string, r *inventoryv1.SupplyReading, budgetMW int64, rule string, outside *inventoryv1.OutsideBudget) {
	t.Helper()
	got := int64(-1)
	if r.BudgetMw != nil {
		got = r.GetBudgetMw()
	}
	if got != budgetMW || r.GetBudgetRule() != rule {
		t.Errorf("%s: budget %d mW under rule %q, want %d under %q", when, got, r.GetBudgetRule(), budgetMW, rule)
	}
	switch {
	case outside == nil && (r.OutsideBudgetId != nil || r.OutsideBudgetMw != nil):
		t.Errorf("%s: the reading has the budget from outside %d of %d mW, want none", when, r.GetOutsideBudgetId(), r.GetOutsideBudgetMw())
	case outside != nil && (r.OutsideBudgetId == nil || r.GetOutsideBudgetId() != outside.GetId() || r.GetOutsideBudgetMw() != outside.GetBudgetMw()):
		t.Errorf("%s: the reading has the budget from outside %d of %d mW, want %d of %d", when,
			r.GetOutsideBudgetId(), r.GetOutsideBudgetMw(), outside.GetId(), outside.GetBudgetMw())
	}
}

func wantReasons(t *testing.T, when string, made []*inventoryv1.Decision, reason string, n int) {
	t.Helper()
	if len(made) != n {
		t.Errorf("%s: %d decisions, want %d", when, len(made), n)
	}
	for _, d := range made {
		if d.GetReason() != reason {
			t.Errorf("%s: decision for %s has the reason %q, want %q", when, d.GetGpuUuid(), d.GetReason(), reason)
		}
	}
}

// The site's own supply gives 3,900 W. A budget from outside below that is
// what the plan hands out; one above it changes nothing but what the
// reading says was in force.
func TestOutsideBudgetCapsThePlainSupply(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone), Config{})

	reading, made := r.tick()
	wantReading(t, "no budget from outside", reading, -1, "", nil)
	wantReasons(t, "no budget from outside", made, "supply_follow", 6)
	r.wantLimits(t, "no budget from outside", 581_000, 587_000)

	// 3,000 W, less 400 W of base power, is 2,600 W for the GPUs: 412 W
	// and 475 W. It takes effect on the first tick after it was received.
	b := r.setBudget(t, 3_000, time.Hour)
	reading, made = r.tick()
	wantReading(t, "a lower budget from outside", reading, 3_000_000, "outside", b)
	if reading.UsableWh != nil || reading.BatteryShareMw != nil || reading.NightNeedWh != nil {
		t.Errorf("the battery is not paced, and the reading has %v", reading)
	}
	wantReasons(t, "a lower budget from outside", made, "outside_budget", 6)
	for _, d := range made {
		if d.GetAvailableSiteMw() != 3_000_000 {
			t.Errorf("decision %v: want it made on 3,000 W", d)
		}
	}
	r.wantLimits(t, "a lower budget from outside", 412_000, 475_000)

	// 5,000 W is more than the supply gives: the supply's 3,900 W is the
	// lower number, and nothing says "outside" but the reading's two
	// fields.
	b = r.setBudget(t, 5_000, time.Hour)
	reading, made = r.tick()
	wantReading(t, "a higher budget from outside", reading, -1, "", b)
	wantReasons(t, "a higher budget from outside", made, "supply_follow", 6)
	r.wantLimits(t, "a higher budget from outside", 581_000, 587_000)

	// The margin still comes off the budget: 3,000 W less 400 W.
	b = r.setBudget(t, 3_000, time.Hour)
	r.set(t, "controller.margin", "400")
	r.tick()
	reading, _ = r.tick()
	wantReading(t, "with a margin", reading, 3_000_000, "outside", b)
	r.wantLimits(t, "with a margin", 337_000, 425_000)
}

// The battery is paced: the site's own budget is 3,400 W.
func TestOutsideBudgetCapsThePacedBudget(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone), Config{})
	r.set(t, "controller.battery_until", "07:30")
	r.tick()
	reading, _ := r.tick()
	wantReading(t, "paced", reading, 3_400_000, "battery_paced", nil)
	r.wantLimits(t, "paced", 487_000, 525_000)

	// Lower: the budget is the one from outside, and the reading keeps
	// what the pacing worked out.
	b := r.setBudget(t, 3_000, time.Hour)
	reading, made := r.tick()
	wantReading(t, "outside below the paced budget", reading, 3_000_000, "outside", b)
	if reading.GetUsableWh() != 10_000 || reading.GetBatteryShareMw() != 1_000_000 {
		t.Errorf("outside below the paced budget: usable %v Wh, share %d mW, want 10000 and 1000000", reading.GetUsableWh(), reading.GetBatteryShareMw())
	}
	wantReasons(t, "outside below the paced budget", made, "outside_budget", 6)
	r.wantLimits(t, "outside below the paced budget", 412_000, 475_000)

	// Higher than the paced budget, lower than the supply's 3,900 W: the
	// pacing wins, with its own rule and reason. It never raises.
	b = r.setBudget(t, 3_600, time.Hour)
	reading, made = r.tick()
	wantReading(t, "outside above the paced budget", reading, 3_400_000, "battery_paced", b)
	wantReasons(t, "outside above the paced budget", made, "battery_paced", 6)
	r.wantLimits(t, "outside above the paced budget", 487_000, 525_000)
}

// By day with a time to be ready for the night by: the site's own budget is
// cut to save for the night.
func TestOutsideBudgetCapsTheNightSavingBudget(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 10, 30, 0, 0, _siteZone), Config{NightAllowancePct: 10})
	r.set(t, "controller.battery_until", "07:30", "controller.ready_by", "14:30")
	r.tick()
	r.tick()
	reading, _ := r.tick()
	if reading.GetBudgetRule() != "night_saving" || reading.BudgetMw == nil {
		t.Fatalf("the test's day does not save for the night: %v", reading)
	}
	own := reading.GetBudgetMw()
	saving := r.wanted(t)

	// One watt above the site's own budget: night saving still wins.
	b := r.setBudget(t, own/1000+1, time.Hour)
	reading, made := r.tick()
	wantReading(t, "outside above the night's budget", reading, own, "night_saving", b)
	wantReasons(t, "outside above the night's budget", made, "night_saving", 0)

	// 100 W below it: the budget from outside wins, and the reading keeps
	// the night's need. The night's own budget is the lowest the fleet
	// can go, so the limits are at their lowest already.
	b = r.setBudget(t, own/1000-100, time.Hour)
	reading, _ = r.tick()
	wantReading(t, "outside below the night's budget", reading, own-100_000, "outside", b)
	if reading.NightNeedWh == nil || reading.UsableWh == nil {
		t.Errorf("outside below the night's budget: the reading lost the night's numbers: %v", reading)
	}
	r.wantLimits(t, "outside below the night's budget", 150_000, 300_000)

	// Cleared: the night's own budget again.
	r.clearBudget(t)
	reading, made = r.tick()
	wantReading(t, "cleared", reading, own, "night_saving", nil)
	wantReasons(t, "cleared", made, "night_saving", len(made))
	for uuid, mw := range r.wanted(t) {
		if mw != saving[uuid] {
			t.Errorf("cleared: %s wanted at %d mW, want the %d of the night's own budget", uuid, mw, saving[uuid])
		}
	}
}

// A held limit that fits under the budget from outside stays: base power
// plus six GPUs at 350 W is 2,500 W. The figure recorded with the decisions
// is the lower of the supply and the budget, and the reading says which
// budget was in force.
func TestOutsideBudgetUnderAHeldLimit(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone), Config{})
	b := r.setBudget(t, 3_000, time.Hour)
	r.set(t, "controller.hold_limit", "350")
	r.tick()
	reading, made := r.tick()
	wantReading(t, "held", reading, -1, "held", b)
	wantReasons(t, "held", made, "held", 6)
	for _, d := range made {
		if d.GetAvailableSiteMw() != 3_000_000 {
			t.Errorf("held: decision %v, want the lower figure, 3,000 W, recorded", d)
		}
	}
	r.wantLimits(t, "held", 350_000, 350_000)

	// A budget above the supply: the supply's 3,900 W is the lower figure.
	b = r.setBudget(t, 5_000, time.Hour)
	r.set(t, "controller.hold_limit", "300")
	r.tick()
	reading, made = r.tick()
	wantReading(t, "held, a higher budget", reading, -1, "held", b)
	for _, d := range made {
		if d.GetAvailableSiteMw() != 3_900_000 {
			t.Errorf("held, a higher budget: decision %v, want 3,900 W recorded", d)
		}
	}
	r.wantLimits(t, "held, a higher budget", 300_000, 300_000)
}

// A held limit gives way to a budget from outside it does not fit under.
// Base power is 400 W, so six GPUs held at 350 W come to 2,500 W.
func TestAHeldLimitGivesWayToAnOutsideBudget(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone), Config{})
	r.set(t, "controller.hold_limit", "350")
	r.tick()
	reading, _ := r.tick()
	wantReading(t, "held, no budget", reading, -1, "held", nil)
	r.wantLimits(t, "held, no budget", 350_000, 350_000)

	// 2,400 W is under the held total: the hold is set aside and the
	// normal plan hands out 2,000 W to the GPUs.
	b := r.setBudget(t, 2_400, time.Hour)
	reading, made := r.tick()
	wantReading(t, "a budget under the held total", reading, 2_400_000, "outside", b)
	wantReasons(t, "a budget under the held total", made, "outside_budget", 6)
	for _, d := range made {
		if d.GetAvailableSiteMw() != 2_400_000 {
			t.Errorf("decision %v: want it made on 2,400 W", d)
		}
	}
	if got := r.wantedTotal(t); got > 2_000_000 {
		t.Errorf("a budget under the held total: the GPUs are wanted at %d mW in all, want at most 2,000,000", got)
	}
	r.wantLimits(t, "a budget under the held total", 300_000, 400_000)
	reading, made = r.tick()
	wantReading(t, "a tick later", reading, 2_400_000, "outside", b)
	wantReasons(t, "a tick later", made, "", 0)

	// The held total fits again at 300 W a GPU, 2,200 W: the hold is back.
	r.set(t, "controller.hold_limit", "300")
	r.tick()
	reading, _ = r.tick()
	wantReading(t, "a held limit that fits", reading, -1, "held", b)
	r.wantLimits(t, "a held limit that fits", 300_000, 300_000)

	// The margin comes off the budget: 2,600 W less 200 W is under the
	// 2,500 W of a hold at 350 W.
	b = r.setBudget(t, 2_600, time.Hour)
	r.set(t, "controller.hold_limit", "350")
	r.tick()
	reading, _ = r.tick()
	wantReading(t, "a budget that takes the hold", reading, -1, "held", b)
	r.wantLimits(t, "a budget that takes the hold", 350_000, 350_000)
	r.set(t, "controller.margin", "200")
	r.tick()
	reading, made = r.tick()
	wantReading(t, "with a margin", reading, 2_600_000, "outside", b)
	wantReasons(t, "with a margin", made, "outside_budget", 6)
	if got := r.wantedTotal(t); got > 2_000_000 {
		t.Errorf("with a margin: the GPUs are wanted at %d mW in all, want at most 2,000,000", got)
	}

	// The budget ends: the hold is back on the next tick.
	r.clearBudget(t)
	reading, made = r.tick()
	wantReading(t, "the budget ended", reading, -1, "held", nil)
	wantReasons(t, "the budget ended", made, "held", 6)
	r.wantLimits(t, "the budget ended", 350_000, 350_000)

	// A required budget that is missing is above a held limit.
	r.set(t, "controller.outside_budget_required", "on")
	r.tick()
	reading, _ = r.tick()
	wantReading(t, "required and missing", reading, -1, "outside_missing", nil)
}

// A hold set aside follows the site's own figure when that is the lower
// one: the lowest number wins. The paced battery gives 3,400 W.
func TestAHoldSetAsideFollowsTheLowerFigure(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone), Config{})
	r.set(t, "controller.battery_until", "07:30", "controller.hold_limit", "600")
	r.tick()
	// Held at 600 W: 4,000 W in all, over the budget of 3,800 W. The
	// site's own 3,400 W is lower still.
	b := r.setBudget(t, 3_800, time.Hour)
	reading, made := r.tick()
	wantReading(t, "set aside", reading, 3_400_000, "outside", b)
	if reading.GetUsableWh() != 10_000 || reading.GetBatteryShareMw() != 1_000_000 {
		t.Errorf("set aside: usable %v Wh, share %d mW, want what the pacing worked out, 10000 and 1000000", reading.GetUsableWh(), reading.GetBatteryShareMw())
	}
	wantReasons(t, "set aside", made, "outside_budget", 6)
	if got := r.wantedTotal(t); got > 3_000_000 {
		t.Errorf("set aside: the GPUs are wanted at %d mW in all, want at most 3,000,000", got)
	}
}

func TestOutsideBudgetEndsMidRun(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone), Config{})
	// Three ticks of three seconds fit into ten seconds; the fourth is
	// after the end.
	b := r.setBudget(t, 3_000, 10*time.Second)
	for i := range 3 {
		reading, _ := r.tick()
		wantReading(t, "in force", reading, 3_000_000, "outside", b)
		if i == 0 {
			r.wantLimits(t, "in force", 412_000, 475_000)
		}
	}
	reading, made := r.tick()
	wantReading(t, "after the end", reading, -1, "", nil)
	wantReasons(t, "after the end", made, "supply_follow", 6)
	r.wantLimits(t, "after the end", 581_000, 587_000)

	// A budget cleared before its end lifts the cap the same way.
	b = r.setBudget(t, 3_000, time.Hour)
	reading, _ = r.tick()
	wantReading(t, "set again", reading, 3_000_000, "outside", b)
	r.clearBudget(t)
	reading, made = r.tick()
	wantReading(t, "cleared", reading, -1, "", nil)
	wantReasons(t, "cleared", made, "supply_follow", 6)
}

// 1,000 W is below the 1,600 W the fleet draws at its lowest: every GPU
// goes to its lowest limit, and that is all that happens.
func TestOutsideBudgetBelowTheLowestDraw(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone), Config{})
	r.tick()
	b := r.setBudget(t, 1_000, time.Hour)
	reading, made := r.tick()
	wantReading(t, "below the lowest draw", reading, 1_000_000, "outside", b)
	wantReasons(t, "below the lowest draw", made, "outside_budget", 6)
	r.wantLimits(t, "below the lowest draw", 150_000, 300_000)
	// Nothing more is decided on the ticks that follow.
	if _, made := r.tick(); len(made) != 0 {
		t.Errorf("%d more decisions under a budget that cannot be met", len(made))
	}
	if n := len(r.srv.lastCluster.Nodes); n != 2 {
		t.Errorf("%d nodes in the cluster, want both still there", n)
	}
	// Zero is taken the same way.
	b = r.setBudget(t, 0, time.Hour)
	reading, made = r.tick()
	wantReading(t, "a budget of zero", reading, 0, "outside", b)
	if len(made) != 0 {
		t.Errorf("%d decisions under a budget of zero, want none: every GPU is at its lowest limit", len(made))
	}
}

func TestOutsideBudgetRequired(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone), Config{})
	r.set(t, "gpu.safe_limit", "320")
	r.tick()
	r.wantLimits(t, "not required, no budget", 581_000, 587_000)

	// Required and none in force: every GPU at the safe limit, from the
	// tick after the one that reads the setting.
	r.set(t, "controller.outside_budget_required", "on")
	r.tick()
	r.wantLimits(t, "the tick that reads the setting", 581_000, 587_000)
	reading, made := r.tick()
	wantReading(t, "required and missing", reading, -1, "outside_missing", nil)
	wantReasons(t, "required and missing", made, "outside_budget_missing", 6)
	for _, d := range made {
		if d.GetStale() {
			t.Errorf("required and missing: decision %v is marked stale, and the supply can be seen", d)
		}
	}
	r.wantLimits(t, "required and missing", 320_000, 320_000)
	if _, made := r.tick(); len(made) != 0 {
		t.Errorf("%d more decisions while the budget is missing", len(made))
	}

	// A budget arrives: the GPUs rise to what it allows.
	b := r.setBudget(t, 3_000, 10*time.Second)
	reading, made = r.tick()
	wantReading(t, "required and there", reading, 3_000_000, "outside", b)
	wantReasons(t, "required and there", made, "outside_budget", 6)
	r.wantLimits(t, "required and there", 412_000, 475_000)

	// A budget above the supply is still a budget: the supply is followed.
	b = r.setBudget(t, 5_000, 5*time.Second)
	reading, _ = r.tick()
	wantReading(t, "required, a higher budget", reading, -1, "", b)
	r.wantLimits(t, "required, a higher budget", 581_000, 587_000)

	// It ends: back to the safe limit.
	reading, made = r.tick()
	wantReading(t, "required and ended", reading, -1, "outside_missing", nil)
	wantReasons(t, "required and ended", made, "outside_budget_missing", 6)
	r.wantLimits(t, "required and ended", 320_000, 320_000)

	// A supply that cannot be seen still says so itself.
	r.sup.err = errors.New("inverter offline")
	for range 6 {
		r.tick()
	}
	r.set(t, "gpu.safe_limit", "200")
	_, made = r.tick()
	wantReasons(t, "required, missing and stale", made, "supply_stale", 6)
	r.sup.err = nil

	// Not required any more: the supply is followed with no budget.
	r.set(t, "controller.outside_budget_required", "off")
	r.tick()
	reading, _ = r.tick()
	wantReading(t, "not required again", reading, -1, "", nil)
	r.wantLimits(t, "not required again", 581_000, 587_000)
}

// A failed read stores the budget from outside with its error, and the
// plan goes on with the last good reading under the cap.
func TestOutsideBudgetWithAFailedRead(t *testing.T) {
	r := newOutsideRun(t, time.Date(2000, 3, 20, 21, 30, 0, 0, _siteZone), Config{})
	r.tick()
	b := r.setBudget(t, 3_000, time.Hour)
	r.sup.err = errors.New("inverter offline")
	reading, made := r.tick()
	if reading.GetError() == "" {
		t.Fatalf("the read did not fail: %v", reading)
	}
	wantReading(t, "failed read", reading, -1, "", b)
	wantReasons(t, "failed read", made, "outside_budget", 6)
	r.wantLimits(t, "failed read", 412_000, 475_000)
}

// A decision made because a GPU is idle keeps its reason under a budget
// from outside, and a released GPU stays at its lowest limit while the
// others share what the budget leaves. The fleet is the kind cluster's, in
// memory: 800 W of lowest limits, 2,800 W at full power, no base power.
func TestIdleReleaseKeepsWorkingUnderAnOutsideBudget(t *testing.T) {
	s := newIdleSite(t, 2_800, _releaseOn)
	s.store.gpu("F2").UtilizationPct = 0
	s.store.gpu("F3").UtilizationPct = 0
	s.poolW = 1_300
	s.store.outside = &inventory.OutsideBudget{ID: 7, BudgetMW: 1_300_000, ReceivedAt: _t0, ValidUntil: _t0.Add(time.Hour), Source: "test"}

	for range 5 {
		s.tick()
	}
	s.want("before idle_after", map[string]int64{"F0": 225, "F1": 225, "F2": 225, "F3": 225, "X0": 100, "X1": 100, "X2": 100, "X3": 100})
	s.tick()
	s.tick()
	s.tick()
	s.want("after the release", map[string]int64{"F0": 350, "F1": 350, "F2": 100, "F3": 100, "X0": 100, "X1": 100, "X2": 100, "X3": 100})

	for _, d := range s.store.decisions {
		idle := (d.GPUUUID == "F2" || d.GPUUUID == "F3") && d.OldLimitMW == 225_000
		switch {
		case idle && d.Reason != "idle_release":
			t.Errorf("the release of %s has the reason %q", d.GPUUUID, d.Reason)
		case !idle && d.Reason != "outside_budget":
			t.Errorf("decision %s %d -> %d has the reason %q, want outside_budget", d.GPUUUID, d.OldLimitMW, d.NewLimitMW, d.Reason)
		}
	}
	for i, b := range s.store.budgets {
		if b == nil || b.Rule != inventory.RuleOutside || b.BudgetMW != 1_300_000 || s.store.outsides[i].ID != 7 {
			t.Fatalf("reading %d was stored with the budget %+v", i, b)
		}
	}

	// F2 goes back to work: it wakes with its own reason.
	s.store.gpu("F2").UtilizationPct = 90
	for range 4 {
		s.tick()
	}
	s.want("after the wake", map[string]int64{"F0": 266, "F1": 266, "F2": 266, "F3": 100})
	woke := false
	for _, d := range s.store.decisions {
		if d.GPUUUID == "F2" && d.Reason == "idle_wake" {
			woke = true
		}
	}
	if !woke {
		t.Error("no decision for F2 has the reason idle_wake")
	}
}

// Each change of state of the budget from outside is logged once.
func TestOutsideBudgetStatesAreLoggedOnce(t *testing.T) {
	s := newIdleSite(t, 2_800, Config{OutsideBudgetRequired: true})
	count := func(text string) int { return strings.Count(s.logs.String(), text) }

	for range 3 {
		s.tick()
	}
	if got := count("outside budget missing"); got != 1 {
		t.Errorf("missing logged %d times in three ticks, want once:\n%s", got, s.logs)
	}
	s.want("missing", map[string]int64{"F0": 100, "X0": 100})

	s.poolW = 1_300
	s.store.outside = &inventory.OutsideBudget{ID: 7, BudgetMW: 1_300_000, ReceivedAt: s.clock.Now(), ValidUntil: s.clock.Now().Add(10 * time.Second), Source: "test"}
	for range 4 {
		s.tick()
	}
	if got := count(`outside budget 7 received from "test": compute may use 1300 W`); got != 1 {
		t.Errorf("received logged %d times, want once:\n%s", got, s.logs)
	}
	// The GPUs sat at 100 W, so the budget was met when it arrived.
	if got := count("outside budget 7 met"); got != 1 {
		t.Errorf("met logged %d times, want once:\n%s", got, s.logs)
	}

	// The fake inventory keeps sending it; the controller's own clock
	// ends it.
	for range 3 {
		s.tick()
	}
	if got := count("outside budget 7 ended: one is required, so every GPU goes to its safe limit"); got != 1 {
		t.Errorf("ended logged %d times, want once:\n%s", got, s.logs)
	}
	if got := count("outside budget missing"); got != 1 {
		t.Errorf("missing logged again after the end, %d times in all:\n%s", got, s.logs)
	}

	// One below the lowest the fleet can go, 800 W.
	s.poolW = 800
	s.store.outside = &inventory.OutsideBudget{ID: 8, BudgetMW: 500_000, ReceivedAt: s.clock.Now(), ValidUntil: s.clock.Now().Add(time.Hour)}
	for range 3 {
		s.tick()
	}
	if got := count("outside budget 8 is below the lowest compute can go, 800 W"); got != 1 {
		t.Errorf("below the lowest logged %d times, want once:\n%s", got, s.logs)
	}
	if got := count("outside budget 8 met"); got != 0 {
		t.Errorf("a budget that cannot be met was logged as met:\n%s", s.logs)
	}
	s.want("below the lowest", map[string]int64{"F0": 100, "F3": 100, "X0": 100, "X3": 100})
}

func TestCapWithOutside(t *testing.T) {
	need := 5_000.0
	own := &inventory.Budget{UsableWh: 10_000, BatteryShareMW: 1_000_000, BudgetMW: 3_400_000, Rule: inventory.RuleNightSaving, NightNeedWh: &need}
	outside := func(mw int64) *inventory.OutsideBudget { return &inventory.OutsideBudget{ID: 1, BudgetMW: mw} }

	if got := capWithOutside(own, own.BudgetMW, nil); got != own {
		t.Errorf("no budget from outside: %+v, want the site's own", got)
	}
	if got := capWithOutside(own, own.BudgetMW, outside(3_400_000)); got != own {
		t.Errorf("the same figure: %+v, want the site's own", got)
	}
	if got := capWithOutside(own, own.BudgetMW, outside(9_000_000)); got != own {
		t.Errorf("a higher figure: %+v, want the site's own", got)
	}
	got := capWithOutside(own, own.BudgetMW, outside(3_399_999))
	if got == own || got.BudgetMW != 3_399_999 || got.Rule != inventory.RuleOutside || got.SiteRule != inventory.RuleNightSaving ||
		got.UsableWh != 10_000 || got.BatteryShareMW != 1_000_000 || got.NightNeedWh != &need {
		t.Errorf("a lower figure: %+v", got)
	}
	if own.Rule != inventory.RuleNightSaving || own.BudgetMW != 3_400_000 {
		t.Errorf("the site's own budget was changed: %+v", own)
	}
	// The battery is not paced.
	if got := capWithOutside(nil, 3_900_000, outside(4_000_000)); got != nil {
		t.Errorf("not paced, a higher figure: %+v, want none", got)
	}
	got = capWithOutside(nil, 3_900_000, outside(2_000_000))
	if got == nil || got.BudgetMW != 2_000_000 || got.Rule != inventory.RuleOutside || got.SiteRule != "" {
		t.Errorf("not paced, a lower figure: %+v", got)
	}
}
