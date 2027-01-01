// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/mock"
	"github.com/baazhq/wattplane/internal/site"
)

// gridRun is the test site on a grid connection: its controller reads the
// simulator's meter over Modbus, as it reads an inverter.
type gridRun struct {
	*testSite
	t      *testing.T
	replay *mock.Replay
	srv    *Server
	logs   *bytes.Buffer
}

func newGridRun(t *testing.T, grid mock.Grid, cfg Config) *gridRun {
	t.Helper()
	s := newTestSite(t)
	s.set(t, "controller.raise_cooldown", "0s")

	trace, err := mock.NoOtherLoad("2026-12-18")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := mock.NewReplay(mock.ReplayConfig{
		Kind: mock.KindGrid, Trace: trace, Speed: 144, Start: 9 * time.Hour, Loop: true, Grid: grid, Unit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	if err := replay.Start(addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replay.Stop() })
	replay.Step()
	c, err := sunspec.Dial(addr, 1, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	// The reader the controller's own program makes: it is not told what
	// the device is.
	mr, err := site.NewMultiReader(sunspec.NewSiteReader(c))
	if err != nil {
		t.Fatal(err)
	}
	r := &gridRun{testSite: s, t: t, replay: replay, logs: &bytes.Buffer{}}
	r.srv = s.controller(mr, cfg)
	r.srv.base.Logger = log.New(r.logs, "", 0)
	r.srv.cfg.Logger = r.srv.base.Logger
	return r
}

// tick runs one control tick and returns its reading and its decisions.
func (r *gridRun) tick() (*inventoryv1.SupplyReading, []*inventoryv1.Decision) {
	r.t.Helper()
	r.clock.Advance(3 * time.Second)
	r.replay.Step()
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

// wantMeter checks what a reading says of the connection: the other load,
// the ceiling (0 for none stored) and what was available.
func wantMeter(t *testing.T, when string, r *inventoryv1.SupplyReading, otherMW, limitMW, availableMW int64) {
	t.Helper()
	if r.OtherLoadMw == nil {
		t.Fatalf("%s: the reading has no other_load_mw: it is not a meter's", when)
	}
	gotLimit := int64(0)
	if r.ConnectionLimitMw != nil {
		gotLimit = r.GetConnectionLimitMw()
	}
	if r.GetOtherLoadMw() != otherMW || gotLimit != limitMW || r.GetAvailableNowMw() != availableMW {
		t.Errorf("%s: other load %d, connection limit %d, available %d mW; want %d, %d, %d", when,
			r.GetOtherLoadMw(), gotLimit, r.GetAvailableNowMw(), otherMW, limitMW, availableMW)
	}
	if r.GetPvMw() != 0 || r.GetBatteryMw() != 0 || r.GetRatedAcMw() != 0 || r.GetMinSocPct() != 0 || len(r.GetInverters()) != 0 ||
		r.UsableWh != nil || r.BatteryShareMw != nil || r.NightNeedWh != nil {
		t.Errorf("%s: a meter's reading has solar or battery numbers: %v", when, r)
	}
}

// The test fleet draws 4,000 W at its fullest: 400 W of base power and six
// GPUs at 600 W. A connection of 3,000 W with nothing else on it leaves
// 2,600 W for the GPUs; one of 5,000 W leaves them their highest limits.
func TestControllerSharesAGridConnection(t *testing.T) {
	r := newGridRun(t, mock.Grid{}, Config{})
	r.set(t, "site.kind", "grid", "site.connection_limit", "3000")

	reading, made := r.tick()
	wantMeter(t, "under 3,000 W", reading, 0, 3_000_000, 3_000_000)
	wantReading(t, "under 3,000 W", reading, 3_000_000, "supply", nil)
	wantReasons(t, "under 3,000 W", made, "supply_follow", 6)
	// 2,600 W for the GPUs: 1,200 W of lowest limits, and 1,400 W shared
	// by the room each has, 450 W on node-a and 300 W on node-b.
	r.wantLimits(t, "under 3,000 W", 412_000, 475_000)
	// The reading carries the site's clock, read from the meter's device.
	if got, want := reading.GetSiteTime().AsTime(), time.Date(2026, 12, 18, 9, 1, 12, 0, time.UTC); !got.Equal(want) {
		t.Errorf("site time of the reading: %s, want %s", got, want)
	}

	// The battery's settings mean nothing on a meter's reading.
	r.set(t, "controller.battery_until", "07:30", "controller.ready_by", "16:00")
	reading, made = r.tick()
	wantReading(t, "with battery_until stored", reading, 3_000_000, "supply", nil)
	if len(made) != 0 {
		t.Errorf("with battery_until stored: %d decisions, want none", len(made))
	}

	// The lowest number wins: a budget from outside caps the connection's
	// figure too.
	b := r.setBudget(t, 2000, time.Hour)
	reading, made = r.tick()
	wantMeter(t, "under a budget of 2,000 W", reading, 0, 3_000_000, 3_000_000)
	wantReading(t, "under a budget of 2,000 W", reading, 2_000_000, "outside", b)
	wantReasons(t, "under a budget of 2,000 W", made, decision.ReasonOutsideBudget, 6)
	if got := r.wantedTotal(t); got > 1_600_000 {
		t.Errorf("under a budget of 2,000 W: the limits come to %d mW, want at most 1,600,000 with 400 W of base power", got)
	}
	r.clearBudget(t)
	r.tick()
	r.wantLimits(t, "after the budget", 412_000, 475_000)

	// A held limit is one limit on every GPU here too.
	// A setting is in force from the tick after the one that read it.
	r.set(t, "controller.hold_limit", "200")
	r.tick()
	reading, _ = r.tick()
	wantReading(t, "held at 200 W", reading, -1, "held", nil)
	r.wantLimits(t, "held at 200 W", 200_000, 300_000)
	r.set(t, "controller.hold_limit", "")
	r.tick()

	// A bigger connection: every GPU at its highest limit.
	r.set(t, "site.connection_limit", "5000")
	reading, _ = r.tick()
	wantMeter(t, "under 5,000 W", reading, 0, 5_000_000, 5_000_000)
	wantReading(t, "under 5,000 W", reading, 5_000_000, "supply", nil)
	r.wantLimits(t, "under 5,000 W", 600_000, 600_000)
}

func (r *gridRun) wantedTotal(t *testing.T) int64 {
	t.Helper()
	var mw int64
	for _, w := range r.wanted(t) {
		mw += w
	}
	return mw
}

// A meter and no connection limit stored: what the connection can carry
// is not known, so every GPU goes to its safe limit, and the log says why
// once.
func TestControllerSendsGPUsToSafeWithAMeterAndNoConnectionLimit(t *testing.T) {
	r := newGridRun(t, mock.Grid{}, Config{})

	reading, made := r.tick()
	wantMeter(t, "no limit stored", reading, 0, 0, 0)
	wantReading(t, "no limit stored", reading, -1, "connection_limit_missing", nil)
	wantReasons(t, "no limit stored", made, decision.ReasonConnectionLimitMissing, 6)
	for _, d := range made {
		if d.GetStale() {
			t.Errorf("decision for %s is marked stale: the supply can be seen", d.GetGpuUuid())
		}
	}
	r.wantLimits(t, "no limit stored", 150_000, 300_000)

	reading, made = r.tick()
	wantReading(t, "no limit stored, second tick", reading, -1, "connection_limit_missing", nil)
	if len(made) != 0 {
		t.Errorf("second tick with no limit: %d decisions, want none", len(made))
	}
	if n := strings.Count(r.logs.String(), "connection limit missing"); n != 1 {
		t.Errorf("the log says the connection limit is missing %d times, want once:\n%s", n, r.logs.String())
	}

	// A budget from outside does not stand in for the ceiling.
	r.setBudget(t, 3500, time.Hour)
	reading, _ = r.tick()
	if reading.GetBudgetRule() != "connection_limit_missing" {
		t.Errorf("with a budget from outside and no limit: rule %q, want connection_limit_missing", reading.GetBudgetRule())
	}
	r.wantLimits(t, "with a budget from outside and no limit", 150_000, 300_000)
	r.clearBudget(t)

	// Stored: limits follow the connection from the next tick.
	r.set(t, "site.connection_limit", "5000")
	reading, _ = r.tick()
	wantReading(t, "limit stored", reading, 5_000_000, "supply", nil)
	r.wantLimits(t, "limit stored", 600_000, 600_000)
	if !strings.Contains(r.logs.String(), "connection limit stored: 5000 W") {
		t.Errorf("the log does not say the limit was stored:\n%s", r.logs.String())
	}
}

// The other load comes off the ceiling, and a load above it leaves
// nothing: every GPU goes to its lowest limit.
func TestControllerTakesTheOtherLoadOffTheConnectionLimit(t *testing.T) {
	s := newTestSite(t)
	s.set(t, "controller.raise_cooldown", "0s", "site.connection_limit", "6000")
	meter := func(otherW float64) site.Supply {
		sup, err := site.AggregateReadings([]site.Reading{{Meter: true, OtherLoadW: otherW}})
		if err != nil {
			t.Fatal(err)
		}
		return sup
	}
	sup := &fakeSupply{sup: meter(4000)}
	srv := s.controller(sup, Config{})
	tick := func() *inventoryv1.SupplyReading {
		s.clock.Advance(3 * time.Second)
		s.report(t, "node-a", 600_000)
		s.report(t, "node-b", 600_000)
		step(t, srv)
		return s.readings(t)[0]
	}

	// 6,000 W less 4,000 W: 2,000 W for compute, 1,600 W for the GPUs.
	reading := tick()
	wantMeter(t, "4,000 W of other load", reading, 4_000_000, 6_000_000, 2_000_000)
	wantReading(t, "4,000 W of other load", reading, 2_000_000, "supply", nil)
	// 1,200 W of lowest limits and 400 W shared: 75 W and 50 W.
	s.wantLimits(t, "4,000 W of other load", 225_000, 350_000)

	sup.sup = meter(7000)
	reading = tick()
	wantMeter(t, "7,000 W of other load", reading, 7_000_000, 6_000_000, 0)
	s.wantLimits(t, "7,000 W of other load", 150_000, 300_000)

	sup.sup = meter(0)
	reading = tick()
	wantMeter(t, "no other load", reading, 0, 6_000_000, 6_000_000)
	s.wantLimits(t, "no other load", 600_000, 600_000)
}
