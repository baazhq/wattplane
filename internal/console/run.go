// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

// The settings a run stores, and stores back when it ends.
const (
	_keyHoldLimit     = "controller.hold_limit"
	_keyBatteryUntil  = "controller.battery_until"
	_keyReadyBy       = "controller.ready_by"
	_keyReserveMargin = "controller.reserve_margin"
	_keyIdleRelease   = "controller.idle_release"
	_keyIdleAfter     = "controller.idle_after"
	_keyPollInterval  = "controller.poll_interval"
)

// _idleAfterSite is how long a GPU must be idle, in site time, before a
// replay lets it give up its power.
const _idleAfterSite = 30 * time.Minute

// _on and _off are the values of controller.idle_release; _on is also
// what the Replay page's switch posts.
const _on, _off = "on", "off"

// _defaultPoll is the controller's tick when the settings name none.
const _defaultPoll = 2 * time.Second

// idleAfter returns controller.idle_after for a replay at speed. The
// setting counts on the controller's own clock and a replay plays a day in
// minutes, so it is _idleAfterSite of site time at the replay's speed, and
// never less than two ticks of the controller, poll apart: a GPU is seen
// idle at least twice before it is released.
func idleAfter(speed float64, poll time.Duration) time.Duration {
	if poll <= 0 {
		poll = _defaultPoll
	}
	after := 2 * poll
	if speed > 0 {
		after = max(after, time.Duration(float64(_idleAfterSite)/speed))
	}
	return after.Round(100 * time.Millisecond)
}

// The workload classes as a run's samples name them. A GPU with no class
// counts as flexible.
const (
	_classFirm     = "firm"
	_classFlexible = "flexible"
)

// _runSettings are the settings a run changes, and puts back when it ends
// or is stopped.
var _runSettings = []string{_keyBatteryUntil, _keyHoldLimit, _keyIdleAfter, _keyIdleRelease, _keyReadyBy}

const (
	// _replayStart is the time of day every run starts at, as the demo
	// does: early afternoon, with the battery as the simulator's site
	// starts it.
	_replayStart        = "14:00"
	_replayStartSeconds = 14 * 3600
	// _fetchOverlap is how far back each read of a going run's rows
	// starts before the end of the one before, so that a row stored late
	// is not missed.
	_fetchOverlap = 10 * time.Second
)

// _speeds are the speeds the Replay page offers: site seconds per second,
// by how long one day takes.
var _speeds = []struct {
	Speed   float64
	Minutes int
}{{_realTime, 24 * 60}, {72, 20}, {144, 10}, {288, 5}}

// _realTime is the speed of "Real time": a day in 24 hours.
const _realTime = 1

// _defaultSpeed is the speed chosen when the page opens.
const _defaultSpeed = 144

// Inventory is the calls the console makes on the inventory manager: its
// QueryService, SettingsService and RunService.
type Inventory interface {
	NodeLister
	report.Source
	ListSettings(ctx context.Context, in *inventoryv1.ListSettingsRequest, opts ...grpc.CallOption) (*inventoryv1.ListSettingsResponse, error)
	UpdateSettings(ctx context.Context, in *inventoryv1.UpdateSettingsRequest, opts ...grpc.CallOption) (*inventoryv1.UpdateSettingsResponse, error)
	CreateRun(ctx context.Context, in *inventoryv1.CreateRunRequest, opts ...grpc.CallOption) (*inventoryv1.CreateRunResponse, error)
	UpdateRun(ctx context.Context, in *inventoryv1.UpdateRunRequest, opts ...grpc.CallOption) (*inventoryv1.UpdateRunResponse, error)
	ListRuns(ctx context.Context, in *inventoryv1.ListRunsRequest, opts ...grpc.CallOption) (*inventoryv1.ListRunsResponse, error)
	SaveTrace(ctx context.Context, in *inventoryv1.SaveTraceRequest, opts ...grpc.CallOption) (*inventoryv1.SaveTraceResponse, error)
	ListTraces(ctx context.Context, in *inventoryv1.ListTracesRequest, opts ...grpc.CallOption) (*inventoryv1.ListTracesResponse, error)
	GetTrace(ctx context.Context, in *inventoryv1.GetTraceRequest, opts ...grpc.CallOption) (*inventoryv1.GetTraceResponse, error)
	EnsureSiteToken(ctx context.Context, in *inventoryv1.EnsureSiteTokenRequest, opts ...grpc.CallOption) (*inventoryv1.EnsureSiteTokenResponse, error)
	ListSites(ctx context.Context, in *inventoryv1.ListSitesRequest, opts ...grpc.CallOption) (*inventoryv1.ListSitesResponse, error)
	CreateSite(ctx context.Context, in *inventoryv1.CreateSiteRequest, opts ...grpc.CallOption) (*inventoryv1.CreateSiteResponse, error)
	OpenSite(ctx context.Context, in *inventoryv1.OpenSiteRequest, opts ...grpc.CallOption) (*inventoryv1.OpenSiteResponse, error)
	DeleteSite(ctx context.Context, in *inventoryv1.DeleteSiteRequest, opts ...grpc.CallOption) (*inventoryv1.DeleteSiteResponse, error)
}

// liveRun is the run that is going, as the console last saw it. A value
// is never changed once the pages can read it: the watcher puts a new one
// in its place.
type liveRun struct {
	run *inventoryv1.Run
	// sun is the run's trace. loaded is false until it has been read
	// from the simulator, which a console that restarted does again.
	sun    sun
	loaded bool
	// restartPct is the charge above which a dark site comes back.
	restartPct float64
	// data is the rows the inventory manager stored for the run so far,
	// points its good readings and summary its numbers.
	data      *report.Run
	points    []report.Point
	summary   report.Summary
	fetchedTo time.Time
	// state is the simulator's last answer. stateOK is false before the
	// first.
	state   simState
	stateOK bool
	// simDownSince is when the simulator first failed to answer, zero
	// while it answers.
	simDownSince time.Time
	// budgetUntil is the real time the budget from outside that the run
	// last handed in ends at. Zero before the first.
	budgetUntil time.Time
	// ending is set once the run has to end, and says how.
	ending *ending
}

// ending is how a run ends.
type ending struct {
	outcome inventoryv1.RunOutcome
	failure string
}

// hours is the site hours the run replays.
func (lr *liveRun) hours() float64 { return float64(lr.run.GetDays()) * 24 }

// first is the site time of the run's first reading. ok is false before
// it.
func (lr *liveRun) first() (time.Time, bool) {
	if len(lr.points) == 0 {
		return time.Time{}, false
	}
	return lr.points[0].SiteTime, true
}

// Watch follows the run that is going until ctx ends: the console itself
// watches a run, so a closed browser changes nothing.
func (s *Server) Watch(ctx context.Context) {
	t := time.NewTicker(s.cfg.WatchEvery)
	defer t.Stop()
	for {
		s.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick is one look at the run that is going: it reads what is new of it,
// and ends it when it has covered its hours or cannot go on.
func (s *Server) Tick(ctx context.Context) {
	s.finishRestores(ctx)
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.resume(ctx); err != nil {
		s.cfg.Logger.Printf("console: read the run that is going: %v", err)
		return
	}
	lr := s.live()
	if lr == nil {
		return
	}
	if lr.ending == nil {
		lr = s.follow(ctx, lr)
		s.setLive(lr)
	}
	if lr.ending != nil {
		s.finish(ctx, lr)
	}
}

// live returns the run that is going, or nil.
func (s *Server) live() *liveRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *Server) setLive(lr *liveRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = lr
}

// resume picks up a run that was going when the console last stopped. It
// does so once; opMu is held.
func (s *Server) resume(ctx context.Context) error {
	if s.resumed {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.ListRuns(ctx, &inventoryv1.ListRunsRequest{
		Outcomes: []inventoryv1.RunOutcome{inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING}, PageSize: 1,
	})
	if err != nil {
		return err
	}
	if runs := resp.GetRuns(); len(runs) > 0 {
		s.setLive(&liveRun{run: runs[0], data: &report.Run{}, fetchedTo: runs[0].GetStartedAt().AsTime()})
	}
	s.resumed = true
	return nil
}

// follow reads what is new of a going run and returns it as it stands
// now.
func (s *Server) follow(ctx context.Context, lr *liveRun) *liveRun {
	next := *lr
	now := s.cfg.Now()

	st, err := s.simulatorState(ctx, &next)
	switch {
	case err != nil:
		if next.simDownSince.IsZero() {
			next.simDownSince = now
		}
		s.cfg.Logger.Printf("console: run %d: %v", next.run.GetId(), err)
		if now.Sub(next.simDownSince) >= s.cfg.SimulatorGrace {
			next.ending = &ending{inventoryv1.RunOutcome_RUN_OUTCOME_FAILED, "The simulator stopped answering."}
		}
	case !st.Running || !playsRun(st, next.run):
		next.ending = &ending{inventoryv1.RunOutcome_RUN_OUTCOME_FAILED, "The simulator stopped replaying this day."}
	default:
		next.simDownSince, next.state, next.stateOK = time.Time{}, st, true
	}
	fresh := err == nil && next.ending == nil

	if err := s.readRows(ctx, &next, now); err != nil {
		s.cfg.Logger.Printf("console: run %d: read its rows: %v", next.run.GetId(), err)
		return &next
	}
	if fresh {
		s.applyBudget(ctx, &next, now)
	}
	first, ok := next.first()
	if !ok {
		return &next
	}
	last := next.points[len(next.points)-1].SiteTime
	if next.run.GetFirstSiteTime() == nil {
		// Kept with the run from its first reading on, so that the run
		// says where it began even if it never ends well.
		if run, err := s.updateRun(ctx, &inventoryv1.UpdateRunRequest{
			Id: next.run.GetId(), FirstSiteTime: timestamppb.New(first), LastSiteTime: timestamppb.New(last),
		}); err == nil {
			next.run = run
		}
	}
	if next.ending == nil && last.Sub(first).Hours() >= next.hours() {
		next.ending = &ending{outcome: inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED}
	}
	return &next
}

// simulatorState asks the simulator how the replay stands. A run picked
// up after a restart first reads its trace again.
func (s *Server) simulatorState(ctx context.Context, lr *liveRun) (simState, error) {
	if !lr.loaded && isGrid(lr.run) {
		// A grid run's day of other load, or the day with nothing else
		// on the connection, which has no trace to read again.
		lr.sun, lr.loaded = s.gridSun(ctx, lr.run.GetTrace(), lr.run.GetStartedAt().AsTime()), true
	}
	if !lr.loaded {
		d, err := s.dayByFile(ctx, lr.run.GetTrace())
		if errors.Is(err, errNoTrace) {
			return simState{}, nil // Not running this day: the run cannot go on.
		}
		if err != nil {
			return simState{}, err
		}
		site, err := s.sim.site(ctx)
		if err != nil {
			return simState{}, err
		}
		fractions, err := s.fractions(ctx, d)
		if err != nil {
			return simState{}, err
		}
		// The run's own days and scales, should the file have changed.
		d.Days, d.Scales = int(lr.run.GetDays()), lr.run.GetDayScalePct()
		lr.sun, lr.loaded = sun{day: d, fractions: fractions}, true
		lr.restartPct = lr.run.GetSite().GetBatteryReservePct() + site.Battery.RestartMarginPct
	}
	return s.sim.state(ctx)
}

// readRows reads the rows stored since the last read and works the run's
// readings and numbers out again.
func (s *Server) readRows(ctx context.Context, lr *liveRun, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, 4*s.cfg.Timeout)
	defer cancel()
	started := lr.run.GetStartedAt().AsTime()
	from := lr.fetchedTo.Add(-_fetchOverlap)
	if from.Before(started) {
		from = started
	}
	to := now.Add(time.Minute) // Every row so far, whatever the clocks say.
	more, err := report.Fetch(ctx, s.inv, from, to)
	if err != nil {
		return err
	}
	// The pages may be reading the rows held so far: add to a copy.
	data := &report.Run{
		Meta:      report.Meta{Label: lr.run.GetTitle(), From: started, To: now},
		Readings:  append([]report.Reading(nil), lr.data.Readings...),
		Decisions: append([]report.Decision(nil), lr.data.Decisions...),
		Samples:   append([]report.Sample(nil), lr.data.Samples...),
		NodePower: append([]report.NodePower(nil), lr.data.NodePower...),
		Budgets:   append([]report.OutsideBudget(nil), lr.data.Budgets...),
		GPUs:      lr.data.GPUs,
	}
	data.Merge(more)
	data.Meta.To = now
	// Only the rows of the replay itself count.
	ofReplay(data, false)
	lr.data, lr.fetchedTo = data, now
	lr.points, lr.summary = report.Timeline(data), report.Summarize(data)
	return nil
}

// finish ends a run: the simulator serves its scenario again, the
// settings the run stored are put back, and the run is kept with how it
// ended and its numbers. A step that fails is tried again on the next
// tick. opMu is held.
func (s *Server) finish(ctx context.Context, lr *liveRun) {
	id := lr.run.GetId()
	s.clearBudget(ctx, lr)
	if err := s.sim.stop(ctx); err != nil {
		// A simulator that is gone replays nothing; one that comes back
		// starts from its config file.
		s.cfg.Logger.Printf("console: run %d: stop the replay: %v", id, err)
	}
	if err := s.storeSettings(ctx, lr.run.GetSettingsBefore()); err != nil {
		s.cfg.Logger.Printf("console: run %d: put the settings back: %v", id, err)
		if status.Code(err) != codes.InvalidArgument {
			return
		}
		// What was stored before is no longer accepted. Leave the site
		// as a fresh one is: with none of the three stored.
		var none []*inventoryv1.SettingChange
		for _, key := range _runSettings {
			none = append(none, &inventoryv1.SettingChange{Key: key})
		}
		if err := s.storeSettings(ctx, none); err != nil {
			s.cfg.Logger.Printf("console: run %d: remove the settings: %v", id, err)
			return
		}
	}
	// The rows stored since the last look, now that no more are coming:
	// the numbers kept are then the ones the Overview works out again.
	if lr.loaded {
		last := *lr
		if err := s.readRows(ctx, &last, s.cfg.Now()); err != nil {
			s.cfg.Logger.Printf("console: run %d: read its last rows: %v", id, err)
		} else {
			lr = &last
		}
	}
	req := &inventoryv1.UpdateRunRequest{Id: id, Outcome: lr.ending.outcome, Failure: lr.ending.failure}
	if len(lr.points) > 0 {
		req.FirstSiteTime = timestamppb.New(lr.points[0].SiteTime)
		req.LastSiteTime = timestamppb.New(lr.points[len(lr.points)-1].SiteTime)
		// The numbers of the run as it is kept: from its first reading to
		// its last, as the Overview works them out again.
		final := &report.Run{
			Meta:      lr.data.Meta,
			Readings:  append([]report.Reading(nil), lr.data.Readings...),
			Decisions: append([]report.Decision(nil), lr.data.Decisions...),
			Samples:   append([]report.Sample(nil), lr.data.Samples...),
			NodePower: append([]report.NodePower(nil), lr.data.NodePower...),
		}
		ofReplay(final, true)
		req.Numbers = numbersOf(report.Summarize(final))
	}
	if _, err := s.updateRun(ctx, req); err != nil {
		s.cfg.Logger.Printf("console: run %d: keep how it ended: %v", id, err)
		if status.Code(err) != codes.FailedPrecondition && status.Code(err) != codes.NotFound {
			return
		}
		// The run was ended or removed behind the console's back: there
		// is nothing left to keep.
	}
	s.cfg.Logger.Printf("console: run %d of %s ended: %s", id, lr.run.GetTrace(), outcomeText(lr.ending.outcome))
	s.setLive(nil)
	if lr.ending.outcome == inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED && comparedWithFixed(lr.run) {
		// What the run is compared with. The Overview asks again if this
		// fails.
		if _, err := s.compare(ctx, lr.run); err != nil {
			s.cfg.Logger.Printf("console: run %d: the fixed limits: %v", id, err)
		}
	}
}

// comparedWithFixed reports whether a finished run is set beside the
// calculated fixed limits: a run on a solar site that followed the site.
// A run that held a fixed cap itself is not, so the simulator is never
// asked for one.
func comparedWithFixed(run *inventoryv1.Run) bool {
	if _, fixed := fixedCap(run); fixed {
		return false
	}
	return !isGrid(run)
}

// runFleet is the fleet as a run keeps it for the comparison with fixed
// limits, which takes every GPU alike: the limits are the fleet's means.
// The margin is the controller's, or the stored setting's when the
// controller does not say.
func (s *Server) runFleet(ctx context.Context, f fleet) *inventoryv1.RunFleet {
	out := &inventoryv1.RunFleet{Gpus: int32(f.GPUs), BaseW: float64(f.BaseMW) / 1000}
	if f.GPUs > 0 {
		out.GpuMinW = float64(f.GPUMinMW) / 1000 / float64(f.GPUs)
		out.GpuMaxW = float64(f.GPUMaxMW) / 1000 / float64(f.GPUs)
	}
	margin, ok := s.reserveMargin(ctx)
	if !ok {
		if settings, err := s.settings(ctx); err == nil {
			margin = storedReserveMargin(settings)
		}
	}
	out.ReserveMarginPct = margin
	// What the run line is made of, kept with the run.
	switch f.Mode() {
	case _modeSimulation:
		out.GpuMode = inventoryv1.RunGpuMode_RUN_GPU_MODE_SIMULATION
	case _modeReal:
		out.GpuMode = inventoryv1.RunGpuMode_RUN_GPU_MODE_REAL
		if f.TestSwitch > 0 {
			out.GpuMode = inventoryv1.RunGpuMode_RUN_GPU_MODE_REAL_TEST_SWITCH
		}
	}
	for _, m := range f.Models() {
		out.GpuModels = append(out.GpuModels, &inventoryv1.RunGpuModel{Model: m.Model, Count: int32(m.Count)})
	}
	return out
}

// compare asks the simulator what two fixed limits give for the days of a
// finished run, on the run's site and fleet: every GPU at its highest
// limit, and the best fixed limit. It keeps both answers with the run and
// returns the run with them. A run that has both already is returned as
// it is.
func (s *Server) compare(ctx context.Context, run *inventoryv1.Run) (*inventoryv1.Run, error) {
	f := run.GetFleet()
	if run.GetFullPower() != nil && run.GetBestFixed() != nil {
		return run, nil
	}
	if f.GetGpus() == 0 {
		return run, errors.New("the run was kept without its fleet")
	}
	h := simHold{
		Days: int(run.GetDays()), GPUs: int(f.GetGpus()), BaseW: f.GetBaseW(), MinW: f.GetGpuMinW(), MaxW: f.GetGpuMaxW(),
		MarginPct: f.GetReserveMarginPct(),
	}
	play, err := s.playOf(ctx, run.GetTrace())
	if err != nil {
		return run, err
	}
	h.simPlay, h.Speed, h.Start, h.DayScalePct = play, run.GetSpeed(), _replayStart, run.GetDayScalePct()
	if h.Speed < _speeds[1].Speed {
		// The fixed caps of a run in real time are worked out in the
		// steps of the default speed: in its own, a day is more steps
		// than the simulator plays for an answer.
		h.Speed = _defaultSpeed
	}
	h.Site.RatedACW, h.Site.PVPeakW = run.GetSite().GetRatedAcW(), run.GetSite().GetPvPeakW()
	h.Site.Battery = &simBattery{CapacityWh: run.GetSite().GetBatteryCapacityWh(), ReservePct: run.GetSite().GetBatteryReservePct()}

	req := &inventoryv1.UpdateRunRequest{Id: run.GetId()}
	if run.GetFullPower() == nil {
		full := h
		full.LimitW = &h.MaxW
		answer, err := s.sim.hold(ctx, full)
		if err != nil {
			return run, err
		}
		req.FullPower = runHold(answer)
	}
	if run.GetBestFixed() == nil {
		answer, err := s.sim.hold(ctx, h)
		if err != nil {
			return run, err
		}
		req.BestFixed = runHold(answer)
	}
	stored, err := s.updateRun(ctx, req)
	if err != nil {
		return run, err
	}
	return stored, nil
}

// runHold is the simulator's answer as a run keeps it.
func runHold(a simHoldAnswer) *inventoryv1.RunHold {
	h := &inventoryv1.RunHold{Found: a.Found, Reason: a.Reason, Hours: int32(a.Hours)}
	if !a.Found {
		return h
	}
	if a.LimitW != nil {
		h.LimitW = *a.LimitW
	}
	if a.DarkHours != nil {
		h.DarkSeconds = *a.DarkHours * 3600
	}
	if a.GPUEnergyWh != nil {
		h.GpuEnergyWh = *a.GPUEnergyWh
	}
	if a.LowestChargePct != nil {
		h.LowestChargePct = *a.LowestChargePct
	}
	return h
}

// numbersOf is a run's summary as the inventory manager keeps it.
func numbersOf(sum report.Summary) *inventoryv1.RunNumbers {
	n := &inventoryv1.RunNumbers{
		Readings: int64(sum.Readings), DarkSeconds: sum.DarkHours * 3600, GpuEnergyWh: sum.GPUEnergyKWh * 1000,
		FirmEnergyWh:     sum.EnergyByClassKWh[_classFirm] * 1000,
		FlexibleEnergyWh: (sum.EnergyByClassKWh[_classFlexible] + sum.EnergyByClassKWh[report.ClassUnspecified]) * 1000,
		LowestChargePct:  sum.LowestChargePct, BudgetReadings: int64(sum.BudgetReadings), OverBudgetReadings: int64(sum.OverBudget),
	}
	if !sum.LowestChargeAt.IsZero() {
		n.LowestChargeAt = timestamppb.New(sum.LowestChargeAt)
	}
	if g := sum.Grid; g != nil {
		n.Grid = &inventoryv1.RunGridNumbers{
			LimitReadings: int64(g.Readings - g.NoLimit), OverLimitReadings: int64(g.Over),
			LongestOverSeconds: g.LongestSpell().Seconds(), SpareEnergyWh: g.SpareKWh * 1000,
			ComputeEnergyWh: g.ComputeKWh * 1000, OtherEnergyWh: g.OtherKWh * 1000,
			Overshoots: int64(len(g.Spells)), LongestOverWallSeconds: g.LongestWall().Seconds(),
			OverWallSeconds: g.TotalWall().Seconds(),
		}
	}
	return n
}

func (s *Server) updateRun(ctx context.Context, req *inventoryv1.UpdateRunRequest) (*inventoryv1.Run, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.UpdateRun(ctx, req)
	if err != nil {
		return nil, err
	}
	return resp.GetRun(), nil
}

func (s *Server) storeSettings(ctx context.Context, changes []*inventoryv1.SettingChange) error {
	if len(changes) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	_, err := s.inv.UpdateSettings(ctx, &inventoryv1.UpdateSettingsRequest{Changes: changes})
	return err
}

// plan is a day and what a run of it on this site would be: what the
// Replay page shows, and what "Start replay" starts.
type plan struct {
	sun   sun
	fleet fleet
	site  simSite
	// carries is false for a day whose sun never reaches the fleet's full
	// draw. carryFirst and carryLast are the first and the last time it
	// does, in seconds since midnight.
	carries               bool
	carryFirst, carryLast int
	// batteryUntil and readyBy are the settings a run stores, on the
	// trace's clock. readyBy is empty when the day has no such time:
	// when the sun never carries the fleet, batteryUntil is the time of
	// the highest sun and there is no readyBy.
	batteryUntil, readyBy string
}

// plan works out what a run of a day would be on the fleet as it is now.
func (s *Server) plan(ctx context.Context, d day, f fleet, site simSite) (plan, error) {
	fractions, err := s.fractions(ctx, d)
	if err != nil {
		return plan{}, err
	}
	return planOf(sun{day: d, fractions: fractions}, f, site), nil
}

// planOf works out what a run of a day's sun would be on a fleet.
func planOf(sn sun, f fleet, site simSite) plan {
	p := plan{sun: sn, fleet: f, site: site}
	if site.PVPeakW <= 0 || f.GPUs == 0 {
		return p
	}
	share := float64(f.FullDrawMW()) / 1000 / site.PVPeakW
	p.carryFirst, p.carryLast, p.carries = p.sun.Carries(share)
	if p.carries {
		until, at, ok := batteryUntil(p.carryFirst)
		if ok {
			p.batteryUntil = until
			p.readyBy, _ = readyBy(p.carryLast, at)
			return p
		}
		p.carries = false
	}
	// A day that never carries the fleet has no time by the rule: the
	// battery is paced to the highest sun, and the day rule stays off.
	until, _, ok := batteryUntil(p.sun.Highest())
	if !ok {
		until = clock(p.sun.Highest() / _quarter * _quarter)
	}
	p.batteryUntil = until
	return p
}

// onClock writes a time of day on a day's clock, HH:MM, as the time of
// day of the same moment in zone: the controller's clock, which its
// battery_until and ready_by are read on.
func (d day) onClock(hhmm string, zone *time.Location) string {
	at, err := time.Parse("15:04", hhmm)
	if hhmm == "" || err != nil {
		return hhmm
	}
	return d.Date.Add(time.Duration(at.Hour())*time.Hour + time.Duration(at.Minute())*time.Minute).In(zone).Format("15:04")
}

// errRunGoing says a replay could not start because one is going.
var errRunGoing = errors.New("a replay is already running")

// startError is a reason a replay could not start that the page shows as
// it is.
type startError struct{ text string }

func (e *startError) Error() string { return e.text }

// start starts a replay of a day at a speed: it keeps the run, stores the
// run's settings and starts the simulator's replay. idleRelease is the
// Replay page's switch: whether idle GPUs give up their power in the run.
// budget is the budget from outside the run applies on each of its days,
// nil for none. fixed is the switch "Fixed cap": with it on the run holds
// every GPU at its watts, which are checked here against the fleet.
func (s *Server) start(ctx context.Context, file string, speed float64, idleRelease bool, budget *inventoryv1.RunBudget, fixed fixedForm) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if budget != nil && s.cfg.Budgets == nil {
		return &startError{_noBudgetToken}
	}
	if budget != nil && fixed.On {
		return &startError{_fixedOrBudget}
	}
	if err := s.resume(ctx); err != nil {
		return err
	}
	if s.live() != nil {
		return errRunGoing
	}

	f, err := s.fleet(ctx)
	if err != nil {
		return fmt.Errorf("list nodes: %w", err)
	}
	settings, err := s.settings(ctx)
	if err != nil {
		return fmt.Errorf("list settings: %w", err)
	}
	if problem := f.replayProblem(limitStateOf(f, settings)); problem != "" {
		return &startError{problem}
	}
	if st := siteOf(settings); st.Grid() {
		// A site on a grid connection replays no day of sun.
		return s.startGrid(ctx, st, f, file, speed, idleRelease, budget, fixed)
	}
	if err := budgetClearOfEnd(budget, _replayStartSeconds); err != nil {
		return err
	}
	site, err := s.siteSizes(ctx)
	if err != nil {
		return err
	}
	d, err := s.dayByFile(ctx, file)
	if err != nil {
		return err
	}
	p, err := s.plan(ctx, d, f, site)
	if err != nil {
		return err
	}
	switch {
	case f.GPUs == 0:
		return &startError{"No GPU server is reporting, so there is nothing to replay the day on."}
	case p.batteryUntil == "":
		return &startError{"The site has no solar size. Set it on the Site page."}
	}
	fixedW, err := fixed.cap(siteOf(settings), f)
	if err != nil {
		return err
	}
	if err := s.working(ctx, f); err != nil {
		return err
	}
	// The times are stored on the controller's clock.
	zone, err := s.siteZone(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: the site's time zone: %v", err)
		return &startError{"The site controller is not answering, so the times the run stores cannot be put on its clock. Try again in a moment."}
	}

	before, poll, err := s.storedSettings(ctx)
	if err != nil {
		return fmt.Errorf("list settings: %w", err)
	}
	release := _off
	if idleRelease {
		release = _on
	}
	during := []*inventoryv1.SettingChange{
		{Key: _keyBatteryUntil, Value: d.onClock(p.batteryUntil, zone)},
		{Key: _keyHoldLimit},
		// How long a GPU must be idle before it gives up its power is put
		// on the replay's clock.
		{Key: _keyIdleAfter, Value: idleAfter(speed, poll).String()},
		{Key: _keyIdleRelease, Value: release},
		{Key: _keyReadyBy, Value: d.onClock(p.readyBy, zone)},
	}
	fixedDuring(during, fixedW)
	run := &inventoryv1.Run{
		Trace: d.File, Title: d.Name, Speed: speed, Days: int32(d.Days), DayScalePct: d.Scales,
		Site: &inventoryv1.RunSite{
			RatedAcW: site.RatedACW, PvPeakW: site.PVPeakW,
			BatteryCapacityWh: site.Battery.CapacityWh, BatteryReservePct: site.Battery.ReservePct,
			Place: _placeSolar,
		},
		SettingsBefore: before, SettingsDuring: during,
		Fleet:         s.runFleet(ctx, f),
		OutsideBudget: budget,
	}
	return s.launch(ctx, run, p.sun, site.Battery.ReservePct+site.Battery.RestartMarginPct, func() (simReplay, error) {
		play, err := s.playOf(ctx, d.File)
		if err != nil {
			return simReplay{}, err
		}
		req := simReplay{simPlay: play, Speed: speed, Start: _replayStart, DayScalePct: d.Scales}
		req.Site.RatedACW, req.Site.PVPeakW = site.RatedACW, site.PVPeakW
		req.Site.Battery = &simBattery{CapacityWh: site.Battery.CapacityWh, ReservePct: site.Battery.ReservePct}
		return req, nil
	})
}

// working refuses a run on GPUs that do no work, which would show only
// their idle power. Some idle GPUs are fine: they are what idle release is
// for.
func (s *Server) working(ctx context.Context, f fleet) error {
	if below := s.idleBelowPct(ctx); f.working(below) == 0 {
		return &startError{fmt.Sprintf("No GPU is working: no GPU with a pod reports use of %s%% or more, so the replay would only show GPUs at their idle power. Start work on the GPUs, then start the replay.", trim(below, 1))}
	}
	return nil
}

// launch keeps a run, stores the settings it changes and starts the
// simulator's replay of it. sn is what the pages draw of the run's day and
// restartPct the charge above which a dark site comes back. replay makes
// the request to the simulator. opMu is held.
func (s *Server) launch(ctx context.Context, run *inventoryv1.Run, sn sun, restartPct float64, replay func() (simReplay, error)) error {
	// A replay left running by something else would give the run readings
	// of another day.
	if st, err := s.sim.state(ctx); err == nil && st.Running {
		if err := s.sim.stop(ctx); err != nil {
			return err
		}
	}
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	resp, err := s.inv.CreateRun(cctx, &inventoryv1.CreateRunRequest{Run: run})
	cancel()
	if status.Code(err) == codes.FailedPrecondition {
		// Another console's run: pick it up.
		s.resumed = false
		return errRunGoing
	}
	if err != nil {
		return fmt.Errorf("keep the run: %w", err)
	}
	lr := &liveRun{
		run: resp.GetRun(), sun: sn, loaded: true, data: &report.Run{},
		restartPct: restartPct,
		fetchedTo:  resp.GetRun().GetStartedAt().AsTime(),
	}
	if isGrid(lr.run) && !sn.day.Load {
		lr.sun = sun{day: gridDay(lr.run.GetStartedAt().AsTime())}
	}
	s.setLive(lr)

	// From here on the run exists: a step that fails ends it, which puts
	// back what was changed.
	fail := func(err error) error {
		failed := *lr
		failed.ending = &ending{inventoryv1.RunOutcome_RUN_OUTCOME_FAILED, "The replay could not start: " + err.Error()}
		s.setLive(&failed)
		s.finish(ctx, &failed)
		return err
	}
	req, err := replay()
	if err != nil {
		return fail(err)
	}
	if isGrid(lr.run) {
		// The simulator serves the meter before the run's settings are
		// stored: a limit held to bring the GPUs under the connection
		// limit (settle) stays held until the simulator serves the
		// meter, and is let go by the run's settings.
		if err := s.sim.start(ctx, req); err != nil {
			return fail(err)
		}
		if err := s.storeSettings(ctx, run.GetSettingsDuring()); err != nil {
			return fail(fmt.Errorf("store the run's settings: %w", err))
		}
		return nil
	}
	if err := s.storeSettings(ctx, run.GetSettingsDuring()); err != nil {
		return fail(fmt.Errorf("store the run's settings: %w", err))
	}
	if err := s.sim.start(ctx, req); err != nil {
		return fail(err)
	}
	return nil
}

// stop ends the run that is going because a person said so.
func (s *Server) stop(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.resume(ctx); err != nil {
		return err
	}
	lr := s.live()
	if lr == nil {
		return nil
	}
	if lr.ending == nil {
		next := *lr
		next.ending = &ending{outcome: inventoryv1.RunOutcome_RUN_OUTCOME_STOPPED}
		lr = &next
		s.setLive(lr)
	}
	s.finish(ctx, lr)
	return nil
}

// storedSettings returns the values stored for the settings a run
// changes: empty for one with none stored. poll is the controller's tick
// as the settings give it: the stored value, or the default.
func (s *Server) storedSettings(ctx context.Context) (stored []*inventoryv1.SettingChange, poll time.Duration, err error) {
	settings, err := s.settings(ctx)
	if err != nil {
		return nil, 0, err
	}
	if st := settings[_keyPollInterval]; st != nil {
		text := st.GetValue()
		if text == "" {
			text = st.GetDefaultValue()
		}
		// One that does not read counts as none: idleAfter has its own.
		poll, _ = time.ParseDuration(text)
	}
	var out []*inventoryv1.SettingChange
	for _, key := range _runSettings {
		c := &inventoryv1.SettingChange{Key: key}
		// A setting with no stored value has no time it was stored at.
		if st := settings[key]; st.GetUpdatedAt() != nil {
			c.Value = st.GetValue()
		}
		out = append(out, c)
	}
	return out, poll, nil
}

// settings returns every setting by its key.
func (s *Server) settings(ctx context.Context) (map[string]*inventoryv1.Setting, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.ListSettings(ctx, &inventoryv1.ListSettingsRequest{})
	if err != nil {
		return nil, err
	}
	out := make(map[string]*inventoryv1.Setting, len(resp.GetSettings()))
	for _, st := range resp.GetSettings() {
		out[st.GetKey()] = st
	}
	return out, nil
}

// storedReserveMargin is the points of charge the controller keeps above
// the reserve as the settings have it: the stored value, or the setting's
// default. A controller started with another value in its config file
// uses that one, see Server.reserveMargin.
func storedReserveMargin(settings map[string]*inventoryv1.Setting) float64 {
	st := settings[_keyReserveMargin]
	raw := st.GetValue()
	if raw == "" {
		raw = st.GetDefaultValue()
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0
	}
	return v
}

// days returns the traces the Replay pages list: the days in the order
// the simulator gives them, by file name, then the runs of several days.
func (s *Server) days(ctx context.Context) ([]day, error) {
	traces, err := s.sim.traces(ctx)
	if err != nil {
		return nil, err
	}
	var out []day
	for _, t := range traces {
		d, ok, err := newDay(t)
		if err != nil {
			s.cfg.Logger.Printf("console: %v", err)
			continue
		}
		if ok {
			out = append(out, d)
		}
	}
	sortDays(out)
	// Then the days people brought, if the inventory manager answers.
	return append(out, s.savedDays(ctx, false)...), nil
}

// _regionOrder is the order of the regions on the Replay page. A region
// not listed comes after them, in the order of its first file's name.
var _regionOrder = []string{"Australia", "Nordics", "Central Asia"}

// sortDays puts the days in the order the Replay page lists them: by
// region; in a region, recorded data first, then data worked out from
// weather records, then calculated and scaled days; of one kind, the
// place nearest the equator first, then the
// sunniest day first, then a day before the runs of several days made
// from it. Recordings of several days come after a place's days: the
// shorter run first, and of two as long the sunnier.
func sortDays(days []day) {
	rank := map[string]int{}
	for i, region := range _regionOrder {
		rank[region] = i
	}
	for _, d := range days {
		if _, ok := rank[d.Region]; !ok {
			rank[d.Region] = len(rank)
		}
	}
	sort.SliceStable(days, func(i, j int) bool {
		a, b := days[i], days[j]
		switch {
		case rank[a.Region] != rank[b.Region]:
			return rank[a.Region] < rank[b.Region]
		case a.kindRank() != b.kindRank():
			return a.kindRank() < b.kindRank()
		case math.Abs(a.Latitude) != math.Abs(b.Latitude):
			return math.Abs(a.Latitude) < math.Abs(b.Latitude)
		case a.recorded() != b.recorded():
			return b.recorded()
		case a.recorded() && a.Days != b.Days:
			return a.Days < b.Days
		case a.recorded():
			return a.meanFullHours() > b.meanFullHours()
		case a.FullHours != b.FullHours:
			return a.FullHours > b.FullHours
		}
		return a.Days < b.Days
	})
}

// dayByFile returns the listed trace of a file name, or errNoTrace.
func (s *Server) dayByFile(ctx context.Context, file string) (day, error) {
	days, err := s.days(ctx)
	if err != nil {
		return day{}, err
	}
	for _, d := range days {
		if d.File == file {
			return d, nil
		}
	}
	return day{}, errNoTrace
}

// fractions returns a trace's day at the resolution of its rows. A
// trace's rows do not change, so they are read once.
func (s *Server) fractions(ctx context.Context, d day) ([]float64, error) {
	if id, ok := savedID(d.File); ok {
		saved, err := s.savedTrace(ctx, id)
		return saved.fractions, err
	}
	key := d.File + "\x00" + d.Date.Format(time.RFC3339) + "\x00" + strconv.Itoa(d.StepSeconds)
	s.mu.Lock()
	cached := s.rows[key]
	s.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	fractions, err := s.sim.series(ctx, d.File, d.Rows())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.rows[key] = fractions
	s.mu.Unlock()
	return fractions, nil
}
