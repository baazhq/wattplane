// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager_test

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager"
)

const (
	_running  = inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING
	_finished = inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED
	_stopped  = inventoryv1.RunOutcome_RUN_OUTCOME_STOPPED
	_failed   = inventoryv1.RunOutcome_RUN_OUTCOME_FAILED
)

func testRun() *inventoryv1.Run {
	return &inventoryv1.Run{
		Trace: "day.csv", Title: "A day", Speed: 144, Days: 3, DayScalePct: []float64{100, 60, 40, 100},
		Site: &inventoryv1.RunSite{RatedAcW: 5000, PvPeakW: 8000, BatteryCapacityWh: 20000, BatteryReservePct: 15},
		SettingsBefore: []*inventoryv1.SettingChange{
			{Key: "controller.battery_until", Value: ""}, {Key: "controller.hold_limit", Value: "150"},
		},
		SettingsDuring: []*inventoryv1.SettingChange{{Key: "controller.battery_until", Value: "07:15"}},
		Fleet:          &inventoryv1.RunFleet{Gpus: 6, BaseW: 400, GpuMinW: 90, GpuMaxW: 300, ReserveMarginPct: 5},
		OutsideBudget:  &inventoryv1.RunBudget{FromSeconds: 11 * 3600, ToSeconds: 14 * 3600, BudgetMw: 2_000_000},
	}
}

func (h *harness) createRun(t *testing.T, run *inventoryv1.Run) *inventoryv1.Run {
	t.Helper()
	resp, err := h.runs.CreateRun(context.Background(), &inventoryv1.CreateRunRequest{Run: run})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return resp.GetRun()
}

func (h *harness) listRuns(t *testing.T, outcomes ...inventoryv1.RunOutcome) []*inventoryv1.Run {
	t.Helper()
	resp, err := h.runs.ListRuns(context.Background(), &inventoryv1.ListRunsRequest{Outcomes: outcomes})
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	return resp.GetRuns()
}

func TestRunIsStoredAndUpdated(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	want := testRun()
	run := h.createRun(t, want)
	if run.GetId() == 0 || run.GetOutcome() != _running || !run.GetStartedAt().AsTime().Equal(h.clock.Now()) ||
		run.GetEndedAt() != nil || run.GetNumbers() != nil {
		t.Fatalf("created run = %v", run)
	}
	want.Id, want.Outcome, want.StartedAt = run.GetId(), _running, run.GetStartedAt()
	// A run stored with no kind is on a solar site.
	want.Site.Kind = inventorymanager.SiteKindSolarBattery
	if !proto.Equal(run, want) {
		t.Errorf("created run\n got %v\nwant %v", run, want)
	}

	// The site times arrive while it goes.
	first := time.Date(2001, 2, 3, 4, 0, 0, 0, time.UTC)
	h.clock.Advance(time.Minute)
	resp, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{
		Id: run.GetId(), FirstSiteTime: timestamppb.New(first), LastSiteTime: timestamppb.New(first.Add(time.Hour)),
	})
	if err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	if got := resp.GetRun(); got.GetOutcome() != _running || got.GetEndedAt() != nil ||
		!got.GetFirstSiteTime().AsTime().Equal(first) || !got.GetLastSiteTime().AsTime().Equal(first.Add(time.Hour)) {
		t.Errorf("going run = %v", got)
	}

	// It ends with its numbers. The first site time is left as stored.
	h.clock.Advance(10 * time.Minute)
	ended := h.clock.Now()
	numbers := &inventoryv1.RunNumbers{
		Readings: 300, DarkSeconds: 90, GpuEnergyWh: 41000, FirmEnergyWh: 26000, FlexibleEnergyWh: 15000,
		LowestChargePct: 21.5, LowestChargeAt: timestamppb.New(first.Add(17 * time.Hour)),
		BudgetReadings: 299, OverBudgetReadings: 2,
	}
	resp, err = h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{
		Id: run.GetId(), LastSiteTime: timestamppb.New(first.Add(72 * time.Hour)), Outcome: _finished, Numbers: numbers,
	})
	if err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	got := resp.GetRun()
	if got.GetOutcome() != _finished || !got.GetEndedAt().AsTime().Equal(ended) ||
		!got.GetFirstSiteTime().AsTime().Equal(first) || !proto.Equal(got.GetNumbers(), numbers) {
		t.Errorf("finished run = %v", got)
	}

	// A later update keeps the end, and cannot set the run going again.
	h.clock.Advance(time.Hour)
	resp, err = h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: run.GetId(), Numbers: numbers})
	if err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	if got := resp.GetRun(); !got.GetEndedAt().AsTime().Equal(ended) || got.GetOutcome() != _finished {
		t.Errorf("after a later update = %v", got)
	}
	_, err = h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: run.GetId(), Outcome: _running})
	wantCode(t, err, codes.FailedPrecondition)

	if listed := h.listRuns(t); len(listed) != 1 || !proto.Equal(listed[0], resp.GetRun()) {
		t.Errorf("ListRuns = %v, want the one run", listed)
	}
}

func TestRunOnAGridConnectionIsStoredWithItsNumbers(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	want := testRun()
	want.Trace, want.Title = "no-other-load", "Nothing else on the connection"
	want.Site = &inventoryv1.RunSite{Kind: inventorymanager.SiteKindGrid, ConnectionLimitW: 3000, OtherLoadPeakW: 4000}
	run := h.createRun(t, want)
	want.Id, want.Outcome, want.StartedAt = run.GetId(), _running, run.GetStartedAt()
	if !proto.Equal(run, want) {
		t.Fatalf("created run\n got %v\nwant %v", run, want)
	}

	numbers := &inventoryv1.RunNumbers{
		Readings: 120, GpuEnergyWh: 30000, FirmEnergyWh: 20000, FlexibleEnergyWh: 10000,
		Grid: &inventoryv1.RunGridNumbers{
			LimitReadings: 118, OverLimitReadings: 2, LongestOverSeconds: 600,
			SpareEnergyWh: 72000, ComputeEnergyWh: 60000, OtherEnergyWh: 1200,
			Overshoots: 2, LongestOverWallSeconds: 4, OverWallSeconds: 6,
		},
	}
	resp, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{
		Id: run.GetId(), Outcome: inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED, Numbers: numbers,
	})
	if err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	if !proto.Equal(resp.GetRun().GetNumbers(), numbers) {
		t.Errorf("numbers\n got %v\nwant %v", resp.GetRun().GetNumbers(), numbers)
	}

	// A run keeps the place it was replayed on, and one stored with none
	// has none.
	rack := testRun()
	rack.Site = &inventoryv1.RunSite{Kind: inventorymanager.SiteKindGrid, ConnectionLimitW: 3000, Place: inventorymanager.SitePlaceRack}
	onRack := h.createRun(t, rack)
	if got := onRack.GetSite().GetPlace(); got != inventorymanager.SitePlaceRack {
		t.Errorf("place of a run on a rack = %q", got)
	}
	if _, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{
		Id: onRack.GetId(), Outcome: inventoryv1.RunOutcome_RUN_OUTCOME_STOPPED,
	}); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	if got := run.GetSite().GetPlace(); got != "" {
		t.Errorf("place of a run stored with none = %q", got)
	}

	// A grid site with no connection limit stored can still be run.
	none := testRun()
	none.Site = &inventoryv1.RunSite{Kind: inventorymanager.SiteKindGrid}
	if got := h.createRun(t, none).GetSite(); got.GetConnectionLimitW() != 0 || got.GetKind() != inventorymanager.SiteKindGrid {
		t.Errorf("site of a run with no connection limit = %v", got)
	}

	for name, site := range map[string]*inventoryv1.RunSite{
		"a place that is none of the five": {Kind: inventorymanager.SiteKindGrid, Place: "garage"},
		"a rack on a solar site":           {RatedAcW: 5000, PvPeakW: 8000, BatteryCapacityWh: 20000, Place: inventorymanager.SitePlaceRack},
		"solar and battery on a grid site": {Kind: inventorymanager.SiteKindGrid, Place: inventorymanager.SitePlaceSolarBattery},
		"a kind that is neither":           {Kind: "wind"},
		"a grid run with a battery":        {Kind: inventorymanager.SiteKindGrid, ConnectionLimitW: 3000, BatteryCapacityWh: 100},
		"a limit below zero":               {Kind: inventorymanager.SiteKindGrid, ConnectionLimitW: -1},
		"a solar run with a grid limit":    {RatedAcW: 5000, PvPeakW: 8000, BatteryCapacityWh: 20000, ConnectionLimitW: 3000},
	} {
		bad := testRun()
		bad.Site = site
		t.Run(name, func(t *testing.T) {
			_, err := h.runs.CreateRun(ctx, &inventoryv1.CreateRunRequest{Run: bad})
			wantCode(t, err, codes.InvalidArgument)
		})
	}
}

func TestRunKeepsTheFixedLimitsItIsComparedWith(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	// A run stored without a fleet has none.
	bare := testRun()
	bare.Fleet = nil
	run := h.createRun(t, bare)
	if run.GetFleet() != nil || run.GetFullPower() != nil || run.GetBestFixed() != nil {
		t.Fatalf("a run stored without a fleet = %v", run)
	}
	if b := run.GetOutsideBudget(); b.GetFromSeconds() != 11*3600 || b.GetToSeconds() != 14*3600 || b.GetBudgetMw() != 2_000_000 {
		t.Fatalf("the run's budget from outside = %v", b)
	}
	if _, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: run.GetId(), Outcome: _finished}); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}

	// The answers arrive after the run has ended, one at a time.
	full := &inventoryv1.RunHold{Found: true, LimitW: 300, Hours: 72, DarkSeconds: 40000, GpuEnergyWh: 90000, LowestChargePct: 15}
	resp, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: run.GetId(), FullPower: full})
	if err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	if got := resp.GetRun(); !proto.Equal(got.GetFullPower(), full) || got.GetBestFixed() != nil || got.GetOutcome() != _finished {
		t.Errorf("after the first answer = %v", got)
	}
	none := &inventoryv1.RunHold{Reason: "no limit keeps the site up"}
	resp, err = h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: run.GetId(), BestFixed: none})
	if err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	if got := resp.GetRun(); !proto.Equal(got.GetFullPower(), full) || !proto.Equal(got.GetBestFixed(), none) {
		t.Errorf("after the second answer = %v", got)
	}
	if listed := h.listRuns(t); len(listed) != 1 || !proto.Equal(listed[0], resp.GetRun()) {
		t.Errorf("ListRuns = %v, want the run with both answers", listed)
	}

	_, err = h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: run.GetId(), FullPower: &inventoryv1.RunHold{GpuEnergyWh: -1}})
	wantCode(t, err, codes.InvalidArgument)
	withFleet := testRun()
	withFleet.Fleet.GpuMaxW = 10
	_, err = h.runs.CreateRun(ctx, &inventoryv1.CreateRunRequest{Run: withFleet})
	wantCode(t, err, codes.InvalidArgument)
}

func TestOnlyOneRunGoesAtATime(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	first := h.createRun(t, testRun())
	_, err := h.runs.CreateRun(ctx, &inventoryv1.CreateRunRequest{Run: testRun()})
	wantCode(t, err, codes.FailedPrecondition)

	h.clock.Advance(time.Minute)
	if _, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{
		Id: first.GetId(), Outcome: _failed, Failure: "the simulator stopped answering",
	}); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	second := h.createRun(t, testRun())

	// Newest first, and by outcome.
	if got := h.listRuns(t); len(got) != 2 || got[0].GetId() != second.GetId() || got[1].GetId() != first.GetId() {
		t.Errorf("ListRuns = %v", got)
	}
	if got := h.listRuns(t, _running); len(got) != 1 || got[0].GetId() != second.GetId() {
		t.Errorf("going runs = %v", got)
	}
	got := h.listRuns(t, _failed, _stopped)
	if len(got) != 1 || got[0].GetId() != first.GetId() || got[0].GetFailure() != "the simulator stopped answering" {
		t.Errorf("failed and stopped runs = %v", got)
	}
}

func TestRunRequestsAreChecked(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	for name, change := range map[string]func(*inventoryv1.Run){
		"no trace":         func(r *inventoryv1.Run) { r.Trace = "" },
		"no speed":         func(r *inventoryv1.Run) { r.Speed = 0 },
		"no days":          func(r *inventoryv1.Run) { r.Days = 0 },
		"too many days":    func(r *inventoryv1.Run) { r.Days = 32 },
		"a scale over 100": func(r *inventoryv1.Run) { r.DayScalePct = []float64{100, 101} },
		"no site":          func(r *inventoryv1.Run) { r.Site = nil },
		"reserve over 100": func(r *inventoryv1.Run) { r.Site.BatteryReservePct = 101 },
		"a budget that ends before it starts": func(r *inventoryv1.Run) {
			r.OutsideBudget = &inventoryv1.RunBudget{FromSeconds: 3600, ToSeconds: 3600, BudgetMw: 1}
		},
		"a budget below zero": func(r *inventoryv1.Run) {
			r.OutsideBudget = &inventoryv1.RunBudget{FromSeconds: 0, ToSeconds: 3600, BudgetMw: -1}
		},
		"a setting twice": func(r *inventoryv1.Run) {
			r.SettingsBefore = append(r.SettingsBefore, r.SettingsBefore[0])
		},
	} {
		run := testRun()
		change(run)
		_, err := h.runs.CreateRun(ctx, &inventoryv1.CreateRunRequest{Run: run})
		if err == nil {
			t.Errorf("%s: CreateRun passed", name)
			continue
		}
		wantCode(t, err, codes.InvalidArgument)
	}
	if got := h.listRuns(t); len(got) != 0 {
		t.Errorf("runs stored by refused requests: %v", got)
	}

	_, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: 99, Outcome: _stopped})
	wantCode(t, err, codes.NotFound)
	_, err = h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Outcome: _stopped})
	wantCode(t, err, codes.InvalidArgument)
	run := h.createRun(t, testRun())
	_, err = h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: run.GetId(), Outcome: _stopped, Failure: "why"})
	wantCode(t, err, codes.InvalidArgument)
	_, err = h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{
		Id: run.GetId(), Numbers: &inventoryv1.RunNumbers{DarkSeconds: -1},
	})
	wantCode(t, err, codes.InvalidArgument)
	_, err = h.runs.ListRuns(ctx, &inventoryv1.ListRunsRequest{PageSize: -1})
	wantCode(t, err, codes.InvalidArgument)
}
