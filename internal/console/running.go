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
	// _fullPct is the charge from which the pages call a battery full.
	_fullPct = 99.0
	// _trendWindow is the site time the battery's trend is taken over.
	_trendWindow = 30 * time.Minute
)

// runningPage is what the page of a running replay shows.
type runningPage struct {
	// Name is the run's day, such as "Sunny day, 7 Sep 2019".
	Name string
	// SiteTime is the site's time, with the day for a run of several.
	// Empty before the simulator's first answer.
	SiteTime string
	// Progress is the share of the run's hours replayed, in percent.
	Progress   float64
	HoursDone  int
	HoursTotal int
	Left       string
	// Ending says that the run is being ended. Empty while it goes.
	Ending string
	Doing  string
	// Budget is the line about the budget from outside in force now.
	// Empty with none.
	Budget string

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
	p := s.newPage(r, sess, "replay", "", &f)
	p.Parent, p.ParentURL = "Replay", "/replay"
	view := s.runningView(r, lr, f, err)
	p.Run, p.Title = view, view.Name
	s.withSteps(r.Context(), &p, f, _stepRun)
	s.render(w, http.StatusOK, s.pages["running"], "layout", p)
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
	p := page{DocsURL: s.cfg.DocsURL, Shell: shell{Token: s.auth.token(sess)}, Run: s.runningView(r, lr, f, err)}
	s.render(w, http.StatusOK, s.pages["running"], "live", p)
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
		Sun:        "–", Battery: "–", Dark: "0 h", DarkNote: "The site has stayed up so far",
		GPUPower:     kw(float64(f.GPUDrawMW) / 1000),
		GPUPowerNote: fmt.Sprintf("Of %s at full power", kw(float64(f.GPUMaxMW)/1000)),
	}
	grid := isGrid(lr.run)
	view.Kind = runPlace(lr.run).Name
	if lr.loaded && !grid {
		view.Name = d.Name + ", " + d.Date.Format("2 Jan 2006")
		if d.Days > 1 {
			view.Name = d.Name
		}
	}
	// The tiles are worked out last, whichever way the page is left.
	defer func() {
		if grid {
			view.Tiles = gridRunTiles(lr, f)
			return
		}
		view.Tiles = []tile{
			{"Sun now", view.Sun, view.SunNote}, {"Battery", view.Battery, view.BatteryNote},
			{"GPU power", view.GPUPower, view.GPUPowerNote}, {"Time without power", view.Dark, view.DarkNote},
		}
	}()
	if lr.ending != nil {
		view.Ending = "The replay is ending."
	}
	for _, g := range f.each() {
		row := gpuNow{Name: fmt.Sprintf("%s, GPU %d", g.Server, g.Index), Firm: g.Firm, Limit: "–"}
		if g.HasSample {
			row.Limit, row.Share = g.Limit, g.SharePct()
		}
		view.GPUs = append(view.GPUs, row)
	}
	view.Doing = "The replay has started. WattPlane's first reading of the replayed site is on its way."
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
		default:
			view.Left = fmt.Sprintf("About %d minutes left", n)
		}
	} else if lr.stateOK {
		view.SiteTime = lr.timeText(lr.state.SiteTime)
	}
	view.HoursDone = int(done)
	view.Progress = round1(done / lr.hours() * 100)

	if grid {
		if started {
			view.Doing = gridDoing(runPlace(lr.run), last, f)
			view.Moments = gridMoments(lr, f)
			view.Budget = runBudgetLine(lr)
		}
		view.Chart = newPowerChart(lr, f, first, started)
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
			view.DarkNote = fmt.Sprintf("Dark for %s so far", duration(dark))
		}
		view.Doing = doingNow(lr, last, f, margin)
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
	rate := (last.Reading.MinSoCPct - from.Reading.MinSoCPct) / hours
	switch n := int(math.Round(math.Abs(rate))); {
	case n == 0:
		return "Holding steady"
	case rate > 0:
		return fmt.Sprintf("Rising about %s an hour", plural(n, "point", "points"))
	default:
		return fmt.Sprintf("Falling about %s an hour", plural(n, "point", "points"))
	}
}

// sunW is what the sun gives at a site time of the run, in watts: the
// trace's share of the solar peak, with the day's scale.
func (lr *liveRun) sunW(site time.Time) float64 {
	return lr.sun.At(site) * lr.run.GetSite().GetPvPeakW()
}

// doingNow is the text of "What WattPlane is doing now", picked from the
// latest reading. The first case that fits wins.
func doingNow(lr *liveRun, p report.Point, f fleet, margin float64) string {
	d, site := lr.sun.day, lr.run.GetSite()
	sunW := lr.sunW(p.SiteTime)
	fullW, lowestW := float64(f.FullDrawMW())/1000, float64(f.LowestDrawMW())/1000
	held := kw(float64(f.GPULimitMW) / 1000)
	until, ready := lr.setting(_keyBatteryUntil), lr.setting(_keyReadyBy)
	charge := p.Reading.MinSoCPct
	switch {
	case p.Dark:
		return fmt.Sprintf("The battery is at its reserve and the sun is not enough, so the site is dark. It comes back when the battery is above %s%%.", trim(lr.restartPct, 0))
	case p.Reading.BudgetRule == _ruleNightSaving && sunW > lowestW:
		need := site.GetBatteryReservePct() + margin
		if p.Reading.NightNeedWh != nil && site.GetBatteryCapacityWh() > 0 {
			need += *p.Reading.NightNeedWh / site.GetBatteryCapacityWh() * 100
		}
		by := ""
		if ready != "" && beforeReady(d.secondsOfDay(p.SiteTime), until, ready) {
			by = " by " + ready
		}
		return fmt.Sprintf("The battery is at %s%% and the night needs it at %s%%%s. WattPlane is holding the GPUs at %s and leaving the rest of the sun for the battery.",
			trim(charge, 0), trim(math.Min(need, 100), 0), by, held)
	case sunW >= float64(p.Reading.LoadMW)/1000 && sunW > 0 && f.AllAtFull():
		if charge >= _fullPct {
			return "The sun covers the whole load. Every GPU is at full power and the battery is full."
		}
		return "The sun covers the whole load. Every GPU is at full power and the battery is charging."
	case sunW >= fullW && sunW > 0:
		// Between the texts of the design: the sun is enough again and
		// the limits are on their way up.
		return "The sun covers the whole load. WattPlane is bringing every GPU back to full power."
	case sunW > 0:
		return fmt.Sprintf("The sun covers part of the load and the battery covers the rest. WattPlane is holding the GPUs at %s so the battery lasts until %s.", held, until)
	}
	text := fmt.Sprintf("It is night, so the site runs on the battery alone. WattPlane is holding the GPUs at %s so the battery lasts until the sun can carry the load again, at about %s.", held, until)
	if lo, hi, _, ok := limitRange(f, true); ok {
		text += fmt.Sprintf(" Firm work keeps %s per GPU.", wattRange(lo, hi))
	}
	if lo, hi, lowest, ok := limitRange(f, false); ok {
		if lowest {
			text += fmt.Sprintf(" Flexible work is at its lowest, %s.", watts(lo))
		} else {
			text += fmt.Sprintf(" Flexible work is at %s.", wattRange(lo, hi))
		}
	}
	return text
}

// beforeReady reports whether a time of day, in seconds, is in the part
// of the day that still leads up to ready: from until to ready, both as
// HH:MM.
func beforeReady(secs int, until, ready string) bool {
	u, okU := seconds(until)
	r, okR := seconds(ready)
	if !okU || !okR {
		return false
	}
	return secs >= u && secs < r
}

// seconds reads HH:MM as seconds since midnight.
func seconds(hhmm string) (int, bool) {
	t, err := time.Parse("15:04", hhmm)
	if err != nil {
		return 0, false
	}
	return t.Hour()*3600 + t.Minute()*60, true
}

// limitRange returns the lowest and the highest limit the GPUs of a class
// enforce, and whether every one of them is at its own lowest limit. ok
// is false with no such GPU.
func limitRange(f fleet, firm bool) (lo, hi int64, lowest, ok bool) {
	lowest = true
	for _, g := range f.each() {
		if g.Firm != firm || !g.HasSample {
			continue
		}
		if !ok || g.LimitMW < lo {
			lo = g.LimitMW
		}
		hi = max(hi, g.LimitMW)
		lowest = lowest && g.LimitMW <= g.MinMW
		ok = true
	}
	return lo, hi, lowest && ok, ok
}

// wattRange writes one limit, or a range of two.
func wattRange(lo, hi int64) string {
	if watts(lo) == watts(hi) {
		return watts(lo)
	}
	return fmt.Sprintf("%d to %s", (lo+500)/1000, watts(hi))
}

// moments lists what has happened in the run, newest first.
func moments(lr *liveRun, f fleet) []moment {
	d := lr.sun.day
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
	add := func(p report.Point, title, text string) {
		m := moment{Time: p.SiteTime.In(d.Zone()).Format("15:04"), Title: title, Text: text, at: p.SiteTime}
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
			text := fmt.Sprintf("Battery at %s%%.", charge)
			if lo, hi, ok := enforcedRange(p); ok && lo == hi {
				text += fmt.Sprintf(" Every GPU at %s.", watts(lo))
			} else if ok {
				text += fmt.Sprintf(" The GPUs at %s.", wattRange(lo, hi))
			}
			add(p, "The replay started", text)
		case night && !prevNight:
			afterNight = true
			add(p, "The sun went down", "All power now comes from the battery. WattPlane spreads it over the hours until morning.")
		case !night && prevNight:
			add(p, "The sun came up", "The battery still carries most of the load.")
		}
		if !night {
			switch {
			case sunW >= fullW && allFull(p):
				if afterNight {
					afterNight = false
					add(p, "The sun carries the load again", "Every GPU is back at full power. The battery is charging.")
				}
				mayLose = true
			case sunW < fullW && mayLose && !afterNight:
				mayLose = false
				add(p, "The sun could no longer carry the load", "Flexible work slowed first. Firm work kept its power for longer.")
			}
		}
		switch day := d.DayOf(p.SiteTime); {
		case p.Reading.BudgetRule == _ruleNightSaving && sunW > lowestW && day != savingDay:
			savingDay, saving = day, true
			add(p, "WattPlane started saving for the night",
				fmt.Sprintf("The battery is at %s%%. The GPUs are held back until it has enough for the night.", charge))
		case saving && p.Reading.BudgetRule != _ruleNightSaving:
			saving = false
			add(p, "The battery is ready for the night", "The GPUs get what the sun can carry again.")
		}
		switch {
		case p.Dark && !prevDark:
			add(p, "The site went dark", "The battery reached its reserve.")
		case !p.Dark && prevDark:
			add(p, "The site came back", "The battery is above its reserve again.")
		}
		prevNight, prevDark = night, p.Dark
	}
	for _, im := range idleMoments(lr, f) {
		add(im.point, im.title, im.text)
	}
	for _, bm := range budgetMoments(lr) {
		add(report.Point{SiteTime: bm.at}, bm.title, bm.text)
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

// newPowerChart draws GPU power at each reading since the start of the
// run, over the run's hours, with every night shaded.
func newPowerChart(lr *liveRun, f fleet, first time.Time, started bool) powerChart {
	d := lr.sun.day
	hours := lr.hours()
	// The power axis ends at the next whole kilowatt above what the GPUs
	// take at full power.
	top := math.Max(math.Ceil(float64(f.GPUMaxMW)/1e6-1e-9), 1)
	for _, p := range lr.points {
		top = math.Max(top, math.Ceil(float64(p.GPUPowerMW())/1e6-1e-9))
	}
	c := powerChart{Description: "GPU power so far: no reading yet."}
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
	c.NowLabel = "Now, " + last.SiteTime.In(d.Zone()).Format("15:04")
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
	point       report.Point
	title, text string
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
	after := idleAfterText(lr)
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
		its, name := "Its GPU's limit", pod
		if pod == "" {
			its, name = "Its limit", "A GPU"
			if g, ok := rows[d.GPU]; ok {
				name = fmt.Sprintf("GPU %d on %s", g.Index, g.Server)
			}
		}
		switch {
		case d.Reason == decision.ReasonIdleWake:
			out = append(out, idleMoment{p, "A released GPU went back to work",
				fmt.Sprintf("%s is working again. %s is back up to %s.", name, its, watts(d.NewLimitMW))})
		case pod == "":
			out = append(out, idleMoment{p, "An idle GPU was released",
				fmt.Sprintf("%s has no work. %s is down to %s, and the power it held went to working GPUs.", name, its, watts(d.NewLimitMW))})
		case after == "":
			out = append(out, idleMoment{p, "An idle GPU was released",
				fmt.Sprintf("%s has done no work. %s is down to %s, and the power it held went to working GPUs.", name, its, watts(d.NewLimitMW))})
		default:
			out = append(out, idleMoment{p, "An idle GPU was released",
				fmt.Sprintf("%s has done no work for %s. %s is down to %s, and the power it held went to working GPUs.", name, after, its, watts(d.NewLimitMW))})
		}
	}
	return out
}

// idleAfterText is the site time a GPU is idle before it is released in
// the run, such as "30 minutes": the run's controller.idle_after at its
// speed. Empty when the run stored none.
func idleAfterText(lr *liveRun) string {
	after, err := time.ParseDuration(lr.setting(_keyIdleAfter))
	if err != nil || after <= 0 || lr.run.GetSpeed() <= 0 {
		return ""
	}
	minutes := int(math.Round(after.Minutes() * lr.run.GetSpeed()))
	switch {
	case minutes < 1:
		return ""
	case minutes == 1:
		return "1 minute"
	case minutes < 120:
		return fmt.Sprintf("%d minutes", minutes)
	default:
		return duration(float64(minutes) / 60)
	}
}
