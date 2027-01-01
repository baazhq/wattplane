// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/report"
)

const (
	// _ruleNightSaving is the budget rule of a reading whose plan held
	// the GPUs back to fill the batteries for the night.
	_ruleNightSaving = "night_saving"
	// _ruleOutside is the budget rule of a reading whose limit a budget
	// from outside lowered.
	_ruleOutside = "outside"
	// _fullPct is the charge from which the pages call a battery full.
	_fullPct = 99.0
	// _trendWindow is the site time the battery's trend is taken over.
	_trendWindow = 30 * time.Minute
)

// runningPage is what the page of a running replay shows.
type runningPage struct {
	// Name is the run's day, such as "Sunny day, 7 Sep 2019". Title is
	// the page's title, "Replaying" and the day's name, and Sub the line
	// under it: the date and the place.
	Name       string
	Title, Sub string
	// ChartTitle names the chart and Legend is its legend.
	ChartTitle string
	Legend     []legendItem
	// SiteTime is the site's time, with the day for a run of several.
	// Empty before the simulator's first answer.
	SiteTime string
	// Progress is the share of the run's hours replayed, in percent.
	// Percent is the same as a whole number.
	Progress   float64
	Percent    int
	HoursDone  int
	HoursTotal int
	Left       string
	// Ending says that the run is being ended. Empty while it goes.
	Ending string
	// Budget is the line about the budget from outside in force now.
	// Empty with none.
	Budget string
	// Fixed is the line of a fixed-cap replay, in the same place: "Fixed
	// cap: every GPU held at 200 W." Empty for any other replay.
	Fixed string

	Sun, SunNote           string
	Battery, BatteryNote   string
	GPUPower, GPUPowerNote string
	Dark, DarkNote         string
	// Tiles is the four tiles the page shows: the four above on a solar
	// site, and the connection's on a grid connection.
	Tiles []tile
	// Kind is the kind of site the run is on, as the pill beside the
	// title names it.
	Kind string

	Chart   powerChart
	Moments []moment
	GPUs    []gpuNow
	// FleetProblem says that the GPUs could not be read. Empty when they
	// were.
	FleetProblem string
}

// gpuNow is one row of "Each GPU right now".
type gpuNow struct {
	Name  string
	Firm  bool
	Limit string
	Share float64
}

// moment is one line of "What has happened".
type moment struct {
	// Time is the site time as HH:MM, and Day the day of a run of
	// several, such as "Day 2". Empty for a run of one day.
	Time, Day   string
	Title, Text string
	// at is the site time itself, which orders the lines.
	at time.Time
}

// powerChart is the chart of GPU power since the start of the run.
type powerChart struct {
	Description string
	// YLabels are the labels and grid lines of the power axis, with
	// their distance from the top in percent.
	YLabels []axisLabel
	// Nights are the nights of the run's hours, each from the trace's
	// last output to its first.
	Nights []band
	// Line is the path of GPU power so far and Area the same path closed
	// along the bottom. Both are empty before the second reading.
	Line, Area string
	// NowX is where the run stands on the chart's 1000 units, NowLeft
	// and NowTop the same place in percent.
	NowX, NowLeft, NowTop float64
	// NowRight is the same place from the right edge, in percent.
	NowRight float64
	NowLabel string
	HasNow   bool
	// LabelRight is true when "Now" is written to the left of its line,
	// near the chart's right edge.
	LabelRight bool
	Axis       []axisLabel
	Spread     bool
	// Plot is the chart as the template "plot" draws it.
	Plot plot
}

// band is a stretch of a chart, in percent of its width.
type band struct{ Left, Width float64 }

func (s *Server) handleRunning(w http.ResponseWriter, r *http.Request, sess session) {
	lr := s.live()
	if lr == nil {
		// A run that reached its end leads to its result, any other end
		// back to the choice of a day.
		to := "/replay"
		if run, err := s.lastRun(r); err == nil && run.GetOutcome() == inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
			to = "/"
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	f, err := s.fleet(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	p := s.newPage(r, sess, "replay", "Replay", &f)
	p.Run = s.runningView(r, lr, f, err)
	s.render(w, r, http.StatusOK, s.pages["running"], "layout", p)
}

// handleRunningLive serves the part of the running page that reloads.
// With no replay running it answers 204, and the page leaves.
func (s *Server) handleRunningLive(w http.ResponseWriter, r *http.Request, sess session) {
	lr := s.live()
	if lr == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f, err := s.fleet(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	p := page{DocsURL: docsIndexURL(s.cfg.DocsURL), Shell: shell{Token: s.auth.token(sess), SourceURL: s.cfg.SourceURL}, Run: s.runningView(r, lr, f, err)}
	s.render(w, r, http.StatusOK, s.pages["running"], "live", p)
}

// runningView reads what the running page needs beside the run itself.
func (s *Server) runningView(r *http.Request, lr *liveRun, f fleet, fleetErr error) *runningPage {
	// Without the controller's answer the stored setting is the best
	// there is: a margin of the controller's config file is not in it.
	margin, ok := s.reserveMargin(r.Context())
	if !ok {
		if settings, err := s.settings(r.Context()); err == nil {
			margin = storedReserveMargin(settings)
		} else {
			s.cfg.Logger.Printf("console: list settings: %v", err)
		}
	}
	view := newRunningPage(lr, f, margin)
	if fleetErr != nil {
		view.FleetProblem = "The inventory manager is not answering."
	}
	return view
}

// timeText writes a site time as the pages show it: "02:00", or with the
// day for a run of several, "Day 2, 10:15".
func (lr *liveRun) timeText(site time.Time) string {
	d := lr.sun.day
	hhmm := site.In(d.Zone()).Format("15:04")
	if lr.run.GetDays() > 1 {
		return fmt.Sprintf("Day %d, %s", d.DayOf(site), hhmm)
	}
	return hhmm
}

// newRunningPage works the running page out from the run as the watcher
// last saw it, the fleet as it is now and the margin the controller keeps
// above the reserve.
func newRunningPage(lr *liveRun, f fleet, margin float64) *runningPage {
	d := lr.sun.day
	view := &runningPage{
		Name:       lr.run.GetTitle(),
		HoursTotal: int(lr.hours()),
		Left:       "Waiting for the first reading",
		Sun:        "–", Battery: "–", Dark: "0 h", DarkNote: "None so far",
		GPUPower:     kw(float64(f.GPUDrawMW) / 1000),
		GPUPowerNote: fmt.Sprintf("Of %s at full power", kw(float64(f.GPUMaxMW)/1000)),
	}
	grid := isGrid(lr.run)
	view.Kind = runPlace(lr.run).Name
	view.Title, view.Sub = "Replaying", view.Name
	view.ChartTitle, view.Legend = "Power", []legendItem{{Name: "GPUs", Colour: _colourGPUs}}
	if lr.loaded && !grid {
		view.Name = d.Name + ", " + d.Date.Format("2 Jan 2006")
		if d.Days > 1 {
			view.Name = d.Name
		}
	}
	// The tiles are worked out last, whichever way the page is left.
	defer func() {
		if grid {
			view.Tiles = evFigures(lr, f)
			view.Title, view.Sub = evHead(lr)
			return
		}
		if lr.loaded {
			// "Replaying the clear day", and its dates and place.
			view.Title = "Replaying " + withArticle(lowerFirst(d.Name))
			if d.saved() {
				// A file's name, as it was uploaded.
				view.Title = "Replaying " + d.Name
			}
			view.Sub = d.dates()
			if d.Place != "" {
				view.Sub += ", " + d.Place
			}
		}
		view.Tiles = []tile{
			{"Solar", view.Sun, view.SunNote}, {"Battery", view.Battery, view.BatteryNote},
			{"GPU power", view.GPUPower, view.GPUPowerNote}, {"Downtime", view.Dark, view.DarkNote},
		}
	}()
	if lr.ending != nil {
		view.Ending = "The replay is ending."
	}
	if w, ok := fixedCap(lr.run); ok {
		view.Fixed = fmt.Sprintf("Fixed cap: every GPU held at %s W.", trim(w, 0))
	}
	for _, g := range f.each() {
		row := gpuNow{Name: fmt.Sprintf("%s, GPU %d", g.Server, g.Index), Firm: g.Firm, Limit: "–"}
		if _, pod, ok := strings.Cut(g.Work, "/"); ok && pod != "" {
			// The work on it names a GPU better than its place does.
			row.Name = pod
		}
		if g.HasSample {
			row.Limit, row.Share = g.Limit, g.SharePct()
		}
		view.GPUs = append(view.GPUs, row)
	}
	if !lr.loaded {
		return view
	}

	// Progress, from the run's readings: they are what the run is kept
	// by. The simulator's own count runs a moment ahead of them.
	first, started := lr.first()
	var last report.Point
	done := 0.0
	if started {
		last = lr.points[len(lr.points)-1]
		done = math.Min(last.SiteTime.Sub(first).Hours(), lr.hours())
		view.SiteTime = lr.timeText(last.SiteTime)
		left := (lr.hours() - done) * 60 / lr.run.GetSpeed()
		switch n := int(math.Ceil(left)); {
		case n <= 1:
			view.Left = "About 1 minute left"
		case n >= 120:
			view.Left = fmt.Sprintf("About %d hours left", int(math.Round(left/60)))
		default:
			view.Left = fmt.Sprintf("About %d minutes left", n)
		}
	} else if lr.stateOK {
		view.SiteTime = lr.timeText(lr.state.SiteTime)
	}
	view.HoursDone = int(done)
	view.Progress = round1(done / lr.hours() * 100)
	view.Percent = int(view.Progress)

	if grid {
		if started {
			view.Moments = evMoments(lr, f)
			view.Budget = runBudgetLine(lr)
		}
		view.ChartTitle = "Power"
		view.Chart.Plot, view.Legend = evLiveChart(lr, first, started)
		return view
	}
	if lr.stateOK {
		view.Sun = kw(lr.state.PVAvailableW)
		view.Battery = trim(lr.state.ChargePct, 0) + "%"
		// The sun of the day the site is in, and after its sunset the
		// next day's.
		today := d.DayOf(lr.state.SiteTime)
		secs, f := d.secondsOfDay(lr.state.SiteTime), d.of(today)
		switch next := d.of(today + 1); {
		case f.HasOutput && secs < f.First:
			view.SunNote = "Back at " + clock(f.First)
		case f.HasOutput && secs < f.Last:
			view.SunNote = "Until " + clock(f.Last)
		case next.HasOutput:
			view.SunNote = "Back at " + clock(next.First)
		}
	}
	if started {
		view.BatteryNote = batteryTrend(lr.points)
		if dark := lr.summary.DarkHours; dark > 0 {
			view.Dark = duration(dark)
			view.DarkNote = fmt.Sprintf("Down for %s so far", duration(dark))
		}
		view.Moments = moments(lr, f)
		view.Budget = runBudgetLine(lr)
	}
	view.Chart = newPowerChart(lr, f, first, started)
	return view
}

// duration writes site hours as "0 h", "3 h" or "1 h 25 min".
func duration(hours float64) string {
	minutes := int(math.Round(hours * 60))
	switch h, m := minutes/60, minutes%60; {
	case h == 0 && m > 0:
		return fmt.Sprintf("%d min", m)
	case m == 0:
		return fmt.Sprintf("%d h", h)
	default:
		return fmt.Sprintf("%d h %d min", h, m)
	}
}

// batteryTrend says where the charge is going, from the readings of the
// last 30 site minutes.
func batteryTrend(points []report.Point) string {
	last := points[len(points)-1]
	if last.Reading.MinSoCPct >= _fullPct {
		return "Full"
	}
	from := last
	for i := len(points) - 1; i >= 0 && last.SiteTime.Sub(points[i].SiteTime) <= _trendWindow; i-- {
		from = points[i]
	}
	hours := last.SiteTime.Sub(from.SiteTime).Hours()
	if hours <= 0 {
		return ""
	}
	return trendOf((last.Reading.MinSoCPct - from.Reading.MinSoCPct) / hours)
}

// trendOf names a rate of the charge, in percent an hour.
func trendOf(rate float64) string {
	switch n := int(math.Round(math.Abs(rate))); {
	case n == 0:
		return "Holding steady"
	case rate > 0:
		return fmt.Sprintf("Rising about %d%% an hour", n)
	default:
		return fmt.Sprintf("Falling about %d%% an hour", n)
	}
}

// sunW is what the sun gives at a site time of the run, in watts: the
// trace's share of the solar peak, with the day's scale.
func (lr *liveRun) sunW(site time.Time) float64 {
	return lr.sun.At(site) * lr.run.GetSite().GetPvPeakW()
}

// moments lists what has happened in the run, newest first. A fixed-cap
// replay has one line for its hold, and none that says a limit was
// lowered or raised.
func moments(lr *liveRun, f fleet) []moment {
	d := lr.sun.day
	heldW, fixed := fixedCap(lr.run)
	fullW, lowestW := float64(f.FullDrawMW())/1000, float64(f.LowestDrawMW())/1000
	highest := map[string]int64{}
	for _, g := range f.each() {
		highest[g.UUID] = g.MaxMW
	}
	// allFull reports whether every GPU enforced its highest limit at a
	// reading.
	allFull := func(p report.Point) bool {
		if len(p.GPUs) == 0 || len(p.GPUs) < f.GPUs {
			return false
		}
		for _, sm := range p.GPUs {
			if top, ok := highest[sm.GPU]; !ok || sm.EnforcedLimitMW < top {
				return false
			}
		}
		return true
	}

	var out []moment
	add := func(p report.Point, title string) {
		m := moment{Time: p.SiteTime.In(d.Zone()).Format("15:04"), Title: title, at: p.SiteTime}
		if lr.run.GetDays() > 1 {
			m.Day = fmt.Sprintf("Day %d", d.DayOf(p.SiteTime))
		}
		out = append(out, m)
	}
	var (
		// mayLose is true while "the sun could no longer carry the
		// load" has not been said since the sun last carried it.
		mayLose = true
		// afterNight is true from a sunset until the sun carries the
		// load again.
		afterNight          bool
		prevNight, prevDark bool
		savingDay           int
		saving              bool
	)
	for i, p := range lr.points {
		night := d.Night(p.SiteTime)
		sunW := lr.sunW(p.SiteTime)
		charge := trim(p.Reading.MinSoCPct, 0)
		switch {
		case i == 0:
			add(p, fmt.Sprintf("Replay started. Battery at %s%%", charge))
			if fixed {
				add(p, fmt.Sprintf("Every GPU held at %s W", trim(heldW, 0)))
			}
		case night && !prevNight:
			afterNight = true
			if lo, _, ok := enforcedRange(p); ok && !allFull(p) && !fixed {
				// Firm GPUs that stayed above it were not lowered to it.
				who := "GPUs"
				if firmAbove(p, lo) {
					who = "Flexible GPUs"
				}
				add(p, fmt.Sprintf("%s lowered to %s for the night", who, watts(lo)))
			} else {
				add(p, "Sun down. On battery")
			}
		case !night && prevNight:
			add(p, "Sun up")
		}
		if !night {
			switch {
			case sunW >= fullW && allFull(p):
				if afterNight {
					afterNight = false
					if !fixed {
						add(p, "Sun covers the GPUs. Back to full power")
					}
				}
				mayLose = true
			case sunW < fullW && mayLose && !afterNight:
				mayLose = false
				add(p, "Sun below the GPUs' draw. On battery")
			}
		}
		switch day := d.DayOf(p.SiteTime); {
		case p.Reading.BudgetRule == _ruleNightSaving && sunW > lowestW && day != savingDay:
			savingDay, saving = day, true
			add(p, fmt.Sprintf("Saving for the night. Battery at %s%%", charge))
		case saving && p.Reading.BudgetRule != _ruleNightSaving:
			saving = false
			add(p, "Battery ready for the night")
		}
		switch {
		case p.Dark && !prevDark:
			add(p, "Site down. Battery at its reserve")
		case !p.Dark && prevDark:
			add(p, "Site back up")
		}
		prevNight, prevDark = night, p.Dark
	}
	for _, im := range idleMoments(lr, f) {
		add(im.point, im.title)
	}
	for _, bm := range budgetMoments(lr) {
		add(report.Point{SiteTime: bm.at}, bm.title)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// enforcedRange returns the lowest and the highest limit the GPUs
// enforced at a reading. ok is false with no GPU.
func enforcedRange(p report.Point) (lo, hi int64, ok bool) {
	for _, sm := range p.GPUs {
		if !ok || sm.EnforcedLimitMW < lo {
			lo = sm.EnforcedLimitMW
		}
		hi = max(hi, sm.EnforcedLimitMW)
		ok = true
	}
	return lo, hi, ok
}

// firmAbove reports whether a reading has GPUs with firm work and every
// one of them enforces a limit above lo.
func firmAbove(p report.Point, lo int64) bool {
	firm := false
	for _, sm := range p.GPUs {
		if sm.Class != _classFirm {
			continue
		}
		if sm.EnforcedLimitMW <= lo {
			return false
		}
		firm = true
	}
	return firm
}

// newPowerChart draws GPU power at each reading since the start of the
// run, over the run's hours, with every night shaded.
func newPowerChart(lr *liveRun, f fleet, first time.Time, started bool) (c powerChart) {
	d := lr.sun.day
	hours := lr.hours()
	// The power axis ends at the next whole kilowatt above what the GPUs
	// take at full power.
	top := math.Max(math.Ceil(float64(f.GPUMaxMW)/1e6-1e-9), 1)
	for _, p := range lr.points {
		top = math.Max(top, math.Ceil(float64(p.GPUPowerMW())/1e6-1e-9))
	}
	c = powerChart{Description: "GPU power so far: no reading yet."}
	var out readout
	defer func() {
		c.Plot = plot{
			Description: c.Description, Height: 260, YLabels: c.YLabels, Axis: c.Axis, Spread: c.Spread,
			Series: []plotSeries{{Colour: _colourGPUs, Line: c.Line, Area: c.Area}}, Readout: out.String(),
		}
		for i, n := range c.Nights {
			name := ""
			if i == 0 {
				name = "Night"
			}
			c.Plot.Bands = append(c.Plot.Bands, plotBand{band: n, Name: name})
		}
		if c.HasNow {
			c.Plot.Now = &plotNow{
				Left: c.NowLeft, Label: c.NowLabel, LabelRight: !c.LabelRight,
				Dots: []plotMarker{{Left: c.NowLeft, Top: c.NowTop, Colour: _colourGPUs}},
			}
		}
	}()
	step := math.Max(math.Ceil(top/4), 1)
	for v := top; v > 0; v -= step {
		c.YLabels = append(c.YLabels, axisLabel{Text: trim(v, 0) + " kW", At: round1((1 - v/top) * 100)})
	}
	c.YLabels = append(c.YLabels, axisLabel{Text: "0", At: 100})

	// Before the first reading the chart is laid out from the start time
	// the run asked for.
	origin := d.Date.Add(_replayStartSeconds * time.Second)
	if d.Load {
		// A recorded day of other load is played from its midnight.
		origin = d.Date
	}
	if started {
		origin = first
	}
	end := origin.Add(time.Duration(hours * float64(time.Hour)))
	at := func(t time.Time) float64 { return t.Sub(origin).Hours() / hours }

	for _, n := range d.nights(origin, end) {
		c.Nights = append(c.Nights, band{Left: round2(at(n[0]) * 100), Width: round2((at(n[1]) - at(n[0])) * 100)})
	}
	if lr.run.GetDays() > 1 {
		c.Axis = []axisLabel{{Text: fmt.Sprintf("Day %d", d.DayOf(origin))}}
		for day := d.DayOf(origin) + 1; ; day++ {
			midnight := d.Date.AddDate(0, 0, day-1)
			if !midnight.Before(end) {
				break
			}
			c.Axis = append(c.Axis, axisLabel{Text: fmt.Sprintf("Day %d", day), At: round2(at(midnight) * 100)})
		}
	} else {
		c.Spread = true
		for i := 0; i <= 4; i++ {
			t := origin.Add(time.Duration(float64(i) * hours / 4 * float64(time.Hour)))
			c.Axis = append(c.Axis, axisLabel{Text: t.In(d.Zone()).Format("15:04")})
		}
	}
	if !started {
		return c
	}

	var b strings.Builder
	var x, y float64
	for i, p := range lr.points {
		x = math.Min(at(p.SiteTime), 1) * _chartW
		y = _chartH - float64(p.GPUPowerMW())/1e6/top*_chartH
		out.Points = append(out.Points, readoutPoint{
			X: math.Round(x/_chartW*1e4) / 1e4, T: lr.timeText(p.SiteTime),
			V: []string{kw(float64(p.GPUPowerMW()) / 1000)}, Y: []*float64{fromTop(float64(p.GPUPowerMW())/1e6, top)},
		})
		if i == 0 {
			fmt.Fprintf(&b, "M%s,%s", trim(x, 1), trim(y, 1))
			continue
		}
		fmt.Fprintf(&b, "L%s,%s", trim(x, 1), trim(y, 1))
	}
	last := lr.points[len(lr.points)-1]
	if len(lr.points) > 1 {
		c.Line = b.String()
		c.Area = fmt.Sprintf("%sL%s,240L0,240Z", c.Line, trim(x, 1))
	}
	c.HasNow, c.NowX = true, round1(x)
	c.NowLeft, c.NowTop = round2(x/_chartW*100), round2(y/_chartH*100)
	c.NowLabel = last.SiteTime.In(d.Zone()).Format("15:04")
	out.Rows = []readoutRow{{Name: "GPUs", Colour: _colourGPUs}}
	c.NowRight, c.LabelRight = round2(100-c.NowLeft), c.NowLeft > 80
	lowest, highest := last.GPUPowerMW(), last.GPUPowerMW()
	for _, p := range lr.points {
		lowest, highest = min(lowest, p.GPUPowerMW()), max(highest, p.GPUPowerMW())
	}
	c.Description = fmt.Sprintf("GPU power so far, from %s to %s: between %s and %s kilowatts, and %s kilowatts now.",
		lr.timeText(first), lr.timeText(last.SiteTime), trim(float64(lowest)/1e6, 2), trim(float64(highest)/1e6, 2),
		trim(float64(last.GPUPowerMW())/1e6, 2))
	return c
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// outcomeText names an outcome in the console's log.
func outcomeText(o inventoryv1.RunOutcome) string {
	return strings.ToLower(strings.TrimPrefix(o.String(), "RUN_OUTCOME_"))
}

// idleMoment is a line of "What has happened" about an idle GPU, at the
// reading that caused it.
type idleMoment struct {
	point report.Point
	title string
}

// idleMoments are the lines for the GPUs the site controller released and
// woke: its decisions with the reasons idle_release and idle_wake. A GPU
// gets one line each time it is released and one each time it wakes,
// however many decisions either took.
func idleMoments(lr *liveRun, f fleet) []idleMoment {
	if lr.data == nil {
		return nil
	}
	points := map[int64]report.Point{}
	for _, p := range lr.points {
		points[p.Reading.ID] = p
	}
	rows := map[string]gpu{}
	for _, g := range f.each() {
		rows[g.UUID] = g
	}
	last := map[string]string{}
	var out []idleMoment
	for _, d := range lr.data.Decisions {
		if d.Reason != decision.ReasonIdleRelease && d.Reason != decision.ReasonIdleWake {
			continue
		}
		p, ok := points[d.ReadingID]
		if !ok || last[d.GPU] == d.Reason {
			continue
		}
		last[d.GPU] = d.Reason
		pod := ""
		for _, sm := range p.GPUs {
			if sm.GPU == d.GPU {
				pod = sm.PodName
			}
		}
		name := pod
		if pod == "" {
			name = "A GPU"
			if g, ok := rows[d.GPU]; ok {
				name = fmt.Sprintf("GPU %d on %s", g.Index, g.Server)
			}
		}
		if d.Reason == decision.ReasonIdleWake {
			out = append(out, idleMoment{p, fmt.Sprintf("%s working again. Back to %s", name, watts(d.NewLimitMW))})
		} else {
			out = append(out, idleMoment{p, fmt.Sprintf("%s idle. Lowered to %s", name, watts(d.NewLimitMW))})
		}
	}
	return out
}

// withArticle puts "a" or "an" before a day's name that has no article
// and is of one day: "a clear day", "the busiest day", "three typical
// June days".
func withArticle(name string) string {
	first, _, _ := strings.Cut(name, " ")
	switch {
	case name == "":
		return "a day"
	case first == "the" || first == "a" || first == "an" || strings.HasSuffix(name, "days") || strings.Contains(name, ".") || strings.Contains(name, ","):
		return name
	case strings.ContainsRune("aeiou", rune(name[0])):
		return "an " + name
	}
	return "a " + name
}
