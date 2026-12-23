// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"fmt"
	"math"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// A site on a grid connection: its pages. Such a site has a connection
// limit in place of sun and a battery, so its Replay, Running and Result
// pages show the connection, the other load on it and what that leaves
// for the servers and their GPUs.

const (
	// _gridTrace is the trace a grid run keeps when it replays no file:
	// the day on which nothing else draws on the connection.
	_gridTrace = "no-other-load"
	// _gridTitle is the name that day is shown by.
	_gridTitle = "Nothing else drawing"
	// _settleFor is the longest a grid run waits for the GPUs to come
	// under the connection limit before it starts, and _settlePoll how
	// often it looks.
	_settleFor  = 15 * time.Second
	_settlePoll = 500 * time.Millisecond
	// _gridDayLine is the Replay page's line about that day. Its %s is
	// what the place calls its limit.
	_gridDayLine = "Nothing else draws on this day, so the GPUs get all of %s."
)

// isGrid reports whether a run was on a grid connection.
func isGrid(run *inventoryv1.Run) bool { return run.GetSite().GetKind() == _kindGrid }

// playsRun reports whether the simulator's replay is the run's.
func playsRun(st simState, run *inventoryv1.Run) bool {
	if !isGrid(run) {
		return st.Trace.Name == run.GetTrace()
	}
	// The day with nothing else on the connection has no file name.
	return st.Kind == _kindGrid && (st.Trace.Name == run.GetTrace() || (run.GetTrace() == _gridTrace && st.Trace.Name == ""))
}

// gridDay is the day a grid run with no trace plays, as the pages need it
// to write times: the date of at on a UTC clock, as the simulator plays
// it. It has no sun, so it has no nights.
func gridDay(at time.Time) day {
	at = at.UTC()
	return day{
		File: _gridTrace, Name: _gridTitle, Days: 1, StepSeconds: _daySeconds,
		Date: time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC),
	}
}

// startGrid starts a replay on a site on a grid connection: a day with
// nothing else on the connection. A site with no connection limit stored
// can be replayed too: the run then shows every GPU at its safe limit.
// opMu is held.
func (s *Server) startGrid(ctx context.Context, st siteSettings, f fleet, file string, speed float64, idleRelease bool, budget *inventoryv1.RunBudget, fixed fixedForm) error {
	if f.GPUs == 0 {
		return &startError{"No GPU server is reporting, so there is nothing to replay the day on."}
	}
	// A recorded day of other load, on a shared connection only: a rack
	// and a breaker have nothing else on them.
	trace, title, days, starts, startSeconds := _gridTrace, _gridTitle, 1, _replayStart, _replayStartSeconds
	sn := sun{}
	if file != "" && file != _gridTrace {
		if !st.Place.Shared() {
			return &startError{"Only an EV charging site replays a recorded charging day."}
		}
		d, err := s.loadDayByFile(ctx, file)
		if err != nil {
			return err
		}
		if st.OtherLoadPeakW <= 0 {
			return &startError{_noPeakStored}
		}
		fractions, err := s.fractions(ctx, d)
		if err != nil {
			return err
		}
		sn = sun{day: d, fractions: fractions}
		trace, title, days, starts, startSeconds = d.File, d.Name, d.Days, _loadStart, 0
	}
	if err := budgetClearOfEnd(budget, startSeconds); err != nil {
		return err
	}
	fixedW, err := fixed.cap(st, f)
	if err != nil {
		return err
	}
	if err := s.working(ctx, f); err != nil {
		return err
	}
	before, poll, err := s.storedSettings(ctx)
	if err != nil {
		return fmt.Errorf("list settings: %w", err)
	}
	release := _off
	if idleRelease {
		release = _on
	}
	// The battery's two times do not apply on a grid connection: the run
	// stores none, and what was stored comes back when it ends.
	during := []*inventoryv1.SettingChange{
		{Key: _keyBatteryUntil},
		{Key: _keyHoldLimit},
		{Key: _keyIdleAfter, Value: idleAfter(speed, poll).String()},
		{Key: _keyIdleRelease, Value: release},
		{Key: _keyReadyBy},
	}
	// A fixed cap takes the place of the empty hold: the run's settings
	// then replace the hold at the lowest limit (settle) with the cap.
	fixedDuring(during, fixedW)
	run := &inventoryv1.Run{
		Trace: trace, Title: title, Speed: speed, Days: int32(days), //nolint:gosec // at most 31
		Site: &inventoryv1.RunSite{
			Kind: _kindGrid, Place: st.Place.Value, ConnectionLimitW: st.ConnectionLimitW, OtherLoadPeakW: st.OtherLoadPeakW,
		},
		SettingsBefore: before, SettingsDuring: during,
		Fleet:         s.runFleet(ctx, f),
		OutsideBudget: budget,
	}
	// The load the day opens with, at this site's size: nothing for a
	// rack, a room and a venue, which replay no day of other load.
	var firstMW int64
	if len(sn.fractions) > 0 {
		firstMW = int64(math.Round(sn.fractions[0] * st.OtherLoadPeakW * 1000))
	}
	held := s.settle(ctx, st, f, firstMW)
	err = s.launch(ctx, run, sn, 0, func() (simReplay, error) {
		req := simReplay{Kind: _kindGrid, Speed: speed, Start: starts}
		if sn.day.Load {
			// A day a person uploaded is sent as its content.
			play, err := s.playOf(ctx, sn.day.File)
			if err != nil {
				return simReplay{}, err
			}
			req.simPlay = play
		}
		if st.ConnectionLimitW > 0 {
			req.Site.ConnectionLimitW = &st.ConnectionLimitW
		}
		req.Site.OtherLoadPeakW = &st.OtherLoadPeakW
		return req, nil
	})
	if err != nil && held {
		// The run did not start, or ended as failed: the limit held for
		// it goes back to what was stored. A run that failed has put it
		// back already, and storing it again changes nothing.
		for _, c := range before {
			if c.GetKey() == _keyHoldLimit {
				if rerr := s.storeSettings(ctx, []*inventoryv1.SettingChange{c}); rerr != nil {
					s.cfg.Logger.Printf("console: put %s back: %v", _keyHoldLimit, rerr)
				}
			}
		}
	}
	return err
}

// settle brings the GPUs under the site's connection limit before a
// replay on a grid connection starts, and reports whether it held a
// limit to do so. Between replays the simulator plays a solar site, on
// which the GPUs may sit at limits that the connection cannot carry; a
// replay started from there would open with readings over the limit that
// say nothing about the day replayed. So the console holds every GPU at
// its lowest limit (controller.hold_limit) and waits, at most
// Config.SettleFor, until the servers, the limits the GPUs enforce and the
// load the day opens with are together at or under the connection limit.
// firstMW is that load: the day's first reading at this site's size, and
// zero on a connection with nothing else on it. Without it a fleet that
// fits under the limit alone would open the day over it, an overshoot the
// day did not cause. The run lets go of the hold once the simulator
// serves the meter. With no limit stored, or with the fleet and that load
// under it already, nothing is held.
func (s *Server) settle(ctx context.Context, st siteSettings, f fleet, firstMW int64) bool {
	limitMW := int64(math.Round(st.ConnectionLimitW * 1000))
	wait := s.cfg.SettleFor
	if wait == 0 {
		wait = _settleFor
	}
	if limitMW <= 0 || wait < 0 || f.BaseMW+f.GPULimitMW+firstMW <= limitMW {
		return false
	}
	lowest := int64(math.MaxInt64)
	for _, g := range f.each() {
		if g.MinMW > 0 {
			lowest = min(lowest, g.MinMW)
		}
	}
	if lowest == math.MaxInt64 {
		return false
	}
	hold := []*inventoryv1.SettingChange{{Key: _keyHoldLimit, Value: number(float64(lowest) / 1000)}}
	if err := s.storeSettings(ctx, hold); err != nil {
		s.cfg.Logger.Printf("console: hold the GPUs before the replay: %v", err)
		return false
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return true
		case <-time.After(min(_settlePoll, wait)):
		}
		now, err := s.fleet(ctx)
		if err != nil {
			continue
		}
		// Under the limit, or as low as the GPUs go.
		if now.BaseMW+now.GPULimitMW+firstMW <= limitMW || now.GPULimitMW <= now.GPUMinMW {
			break
		}
	}
	return true
}

// fillChooseGrid fills the Replay page of a site on a grid connection.
// chosen is the day of charger load an EV charging site has chosen; a
// site with none replays the day with nothing else on the connection.
func fillChooseGrid(view *choosePage, st siteSettings, f fleet, speed float64, chosen sun) {
	pl := st.Place
	view.Heading, view.Upload, view.Numbers = "Charger data", pl.Shared(), pl.Shared()
	if chosen.day.Load {
		fillLoadShape(view, st, f, chosen)
	} else {
		view.Heading = "The day"
		view.Empty = fmt.Sprintf(_gridDayLine, pl.limit)
	}
	fillSpeeds(view, speed)
	if st.ConnectionLimitW <= 0 {
		view.GridWarning = pl.missing()
	}
	view.NoServers = f.GPUs == 0
	if chosen.day.Load && st.OtherLoadPeakW <= 0 && !view.NoServers {
		view.StartProblem = _noPeakStored
	}
}

// gridResult is the part of the Results page that only a run on a grid
// connection has.
type gridResult struct {
	// Spells lists each overshoot, oldest first. Empty for a run that
	// stayed under its limit.
	Spells []overshootRow
	// Plot is the chart as the template "plot" draws it and Legend its
	// legend.
	Plot   plot
	Legend []legendItem
}

// times writes how often something happened: "once", "twice", "3 times".
func times(n int) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	}
	return fmt.Sprintf("%d times", n)
}

// allRun writes "all day" for a run of one day, and "for the whole run"
// for a longer one.
func allRun(days int) string {
	if days > 1 {
		return "for the whole run"
	}
	return "all day"
}
