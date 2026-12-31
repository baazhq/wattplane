// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// The charts are drawn in a box of 1000 by 240, as the design draws them.
const (
	_chartW = 1000.0
	_chartH = 240.0
	// _sunTop is the height the solar peak is drawn at: a little under
	// the top of the box.
	_sunTop = 228.0
)

// choosePage is what the Replay page shows while no replay runs: the
// data on the left, the chosen day on the right, and a bar at the foot
// with the speed, the options and "Start replay".
type choosePage struct {
	// Problem says why the page has no days to show. Empty when it has.
	Problem string

	// Heading names the data: "Charger data" or "Solar data".
	Heading string
	// Sources is the toggle of sources, empty when the days are all of
	// one. Caption is the one line about the chosen source, and
	// SourceURL the page of its dataset, empty with none.
	Sources   []choice
	Caption   string
	SourceURL string
	Days      []dayChoice
	// Upload offers "Upload your own data".
	Upload bool
	// Numbers offers "How these numbers are worked out": on an EV
	// charging site.
	Numbers bool
	// Empty is the line in place of the list on a site with no days to
	// choose from, and GridWarning says that the site has no connection
	// limit. Both empty on most sites.
	Empty, GridWarning string

	// Shown is true when a day is chosen and drawn. Title is its name
	// and Date its date; Subtitle a line under them, empty for most.
	Shown                 bool
	Title, Date, Subtitle string
	Legend                []legendItem
	// Warning says that the day does not fit the site, under
	// WarningTitle. Empty when it does.
	WarningTitle, Warning string
	Tiles                 []tile
	Chart                 sunChart
	// Note is the line under the chart: the data's real size.
	Note string

	// File is the chosen day's file name and Speed the chosen speed.
	File   string
	Speed  string
	Speeds []choice
	// NoServers is true when no GPU server is connected: the bar then
	// asks for one in place of "Start replay".
	NoServers bool
	// Gate is said in place of "Start replay" when the servers cannot
	// replay whatever the day is: "Limits are recommended only." on real
	// GPUs that set no limit, with the button "Set limits" when
	// SetLimits is true, or that simulated and real servers are both
	// connected.
	Gate      string
	SetLimits bool
	// StartProblem says why this day cannot be replayed. Empty when it
	// can.
	StartProblem string
	// LastRun says how the last replay ended when it did not run to its
	// end: stopped by a person, or failed.
	LastRun string
	// OptionsOpen shows the options when the page opens: after a start
	// that failed.
	OptionsOpen bool
	// IdleRelease is how the switch "Reclaim power from idle GPUs"
	// stands when the page opens: as controller.idle_release is stored.
	IdleRelease bool
	// Budget is the switch "External cap" and its fields: off with the
	// usual times when the page opens. NoBudget says why the switch
	// cannot be used, empty when it can.
	Budget   budgetForm
	NoBudget string
	// Fixed is the switch "Fixed cap" and its field: off, with the
	// highest limit every GPU accepts, when the page opens. FixedRange
	// is the line under the field, empty with no GPU server connected:
	// the switch is then disabled.
	Fixed      fixedForm
	FixedRange string
}

// choice is one of a row of choices.
type choice struct {
	Label, Value string
	Chosen       bool
	// URL is where choosing it leads, for a choice that is a link.
	URL string
}

// dayChoice is one day of the list: its name, its date, its length, and
// where choosing it leads.
type dayChoice struct {
	File, Name, Line, Tag string
	URL                   string
	Chosen                bool
}

// labelled is a name with its value.
type labelled struct{ Label, Value string }

// tile is one of the three facts above the chart.
type tile struct{ Label, Value, Note string }

// sunChart is the chart of the day's solar power.
type sunChart struct {
	// Description says what the chart shows, for a screen reader.
	Description string
	TopLabel    string
	MidLabel    string
	// Line is the path of the solar power and Area the same path closed
	// along the bottom.
	Line, Area string
	// DrawY is the height of the dashed line of the fleet's full draw.
	// Negative when it is above the chart.
	DrawY float64
	// Midnights are where the days of a run of several meet.
	Midnights []float64
	// Axis is the labels under the chart. Spread is true when they are
	// spread evenly, false when each has its own place.
	Axis   []axisLabel
	Spread bool
	// Height is the chart's height on the page, in pixels.
	Height int
	// Plot is the chart as the template "plot" draws it.
	Plot plot
}

// draw fills the chart's plot: one series in a colour, and its dashed
// line named by limit.
func (c *sunChart) draw(colour, limit string) {
	c.Plot = plot{
		Description: c.Description, Height: c.Height, Axis: c.Axis, Spread: c.Spread,
		YLabels: []axisLabel{{Text: c.TopLabel, At: 5}, {Text: c.MidLabel, At: 52.5}, {Text: "0", At: 100}},
		Series:  []plotSeries{{Colour: colour, Line: c.Line, Area: c.Area}},
	}
	if c.DrawY >= 0 {
		at := round1(c.DrawY / _chartH * 100)
		c.Plot.Limits = []plotLimit{{Y: c.DrawY, At: at, Label: limit, Below: at < 10}}
	}
}

// axisLabel is one label of an axis, with its place in percent.
type axisLabel struct {
	Text string
	At   float64
}

func (s *Server) handleReplay(w http.ResponseWriter, r *http.Request, sess session) {
	if s.live() != nil {
		http.Redirect(w, r, "/replay/run", http.StatusSeeOther)
		return
	}
	q := r.URL.Query()
	region := q.Get("region")
	if use := q.Get("use"); use != "" {
		// A site on a shared connection groups its days by use.
		region = use
	}
	s.renderChoose(w, r, sess, http.StatusOK, region, q.Get("day"), q.Get("speed"), "")
}

// renderChoose writes the Replay page with a day and a speed chosen.
// problem is a line to show under "Start replay".
func (s *Server) renderChoose(w http.ResponseWriter, r *http.Request, sess session, status int, region, file, speed, problem string) {
	ctx := r.Context()
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	p := s.newPage(r, sess, "replay", "Replay", &f)
	view := &choosePage{}
	p.Choose = view

	if st := siteOf(p.settings); p.settings != nil && st.Grid() {
		// A site on a grid connection has no days of sun to choose from.
		// A shared connection lists the recorded days of other load.
		var chosen sun
		if st.Place.Shared() {
			view.Speed = trim(parseSpeed(speed), 0)
			days, err := s.loadDays(ctx)
			if err != nil {
				s.cfg.Logger.Printf("console: %v", err)
			}
			if d, ok := fillChooseLoad(view, days, region, file); ok {
				chosen.day = d
				if chosen.fractions, err = s.fractions(ctx, d); err != nil {
					s.cfg.Logger.Printf("console: %v", err)
				}
			}
		}
		fillChooseGrid(view, st, f, parseSpeed(speed), chosen)
		s.chooseSwitches(r, &p, view, f, problem)
		s.render(w, r, status, s.pages["replay"], "layout", p)
		return
	}

	days, err := s.days(ctx)
	var site simSite
	if err == nil {
		site, err = s.siteSizes(ctx)
	}
	switch {
	case err != nil:
		s.cfg.Logger.Printf("console: %v", err)
		view.Problem = "The simulator is not answering, so there are no days to choose from."
	case len(days) == 0:
		view.Problem = "The simulator has no days to replay."
	}
	if view.Problem != "" {
		s.render(w, r, http.StatusBadGateway, s.pages["replay"], "layout", p)
		return
	}

	chosen := chooseDay(days, region, file)
	pl, err := s.plan(ctx, chosen, f, site)
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
		view.Problem = "The simulator is not answering, so the day cannot be shown."
		s.render(w, r, http.StatusBadGateway, s.pages["replay"], "layout", p)
		return
	}
	fillChoose(view, days, pl, parseSpeed(speed))
	s.chooseSwitches(r, &p, view, f, problem)
	s.render(w, r, status, s.pages["replay"], "layout", p)
}

// chooseSwitches fills the Replay page's three switches and the line
// under "Start replay". problem is why a start failed, empty if none did.
func (s *Server) chooseSwitches(r *http.Request, p *page, view *choosePage, f fleet, problem string) {
	if !view.NoServers {
		view.Gate = f.replayProblem(limitStateOf(f, p.settings))
		view.SetLimits = view.Gate == _recommendedOnly
	}
	if _, high, ok := f.commonRange(); ok {
		view.Fixed.Watts = strconv.Itoa(high)
	}
	view.FixedRange = fixedRange(siteOf(p.settings), f)
	view.IdleRelease = p.settings[_keyIdleRelease].GetValue() == _on
	view.Budget = budgetForm{From: _budgetFromDefault, To: _budgetToDefault, Watts: _budgetWattsDefault}
	if s.cfg.Budgets == nil {
		view.NoBudget = _noBudgetToken
	}
	if r.Method == http.MethodPost {
		// A start that failed: the switches as the form had them.
		view.IdleRelease = r.PostFormValue("idle_release") == _on
		view.Budget = readBudgetForm(r.PostForm)
		view.Fixed = readFixedForm(r.PostForm)
		// A held limit is one limit on every GPU: idle GPUs keep it.
		view.IdleRelease = view.IdleRelease && !view.Fixed.On
	}
	if problem != "" {
		view.StartProblem, view.OptionsOpen = problem, true
	}
	view.LastRun = s.lastRunLine(r)
}

// fillSpeeds fills the bar's speeds, the fastest first and "Real time"
// last.
func fillSpeeds(view *choosePage, speed float64) {
	view.Speed = trim(speed, 0)
	for i := len(_speeds) - 1; i >= 0; i-- {
		sp := _speeds[i]
		label := fmt.Sprintf("%d min", sp.Minutes)
		if sp.Speed == _realTime {
			label = "Real time"
		}
		view.Speeds = append(view.Speeds, choice{
			Label: label, Value: trim(sp.Speed, 0), Chosen: sp.Speed == speed,
			URL: "/replay?" + url.Values{"day": {view.File}, "speed": {trim(sp.Speed, 0)}}.Encode(),
		})
	}
}

// parseSpeed returns the offered speed a form named, or the default.
func parseSpeed(raw string) float64 {
	v, err := strconv.ParseFloat(raw, 64)
	if err == nil {
		for _, sp := range _speeds {
			if sp.Speed == v {
				return v
			}
		}
	}
	return _defaultSpeed
}

// chooseDay returns the day of a file name, or with none the first day of
// a region, or with neither the first day.
func chooseDay(days []day, region, file string) day {
	for _, d := range days {
		if d.File == file {
			return d
		}
	}
	for _, d := range days {
		if d.Region == region {
			return d
		}
	}
	return days[0]
}

// fillChoose fills the Replay page of a solar site for a chosen day.
func fillChoose(view *choosePage, days []day, pl plan, speed float64) {
	d, f, site := pl.sun.day, pl.fleet, pl.site
	view.File = d.File
	fillSpeeds(view, speed)
	view.Heading, view.Upload = "Solar data", true

	var regions []string
	for _, other := range days {
		if !contains(regions, other.Region) {
			regions = append(regions, other.Region)
		}
		if other.Region == d.Region {
			line := other.dates()
			if other.weather() || other.calculated() {
				// Days worked out for a place: a region has several.
				line = other.City() + ", " + line
			}
			view.Days = append(view.Days, dayChoice{
				File: other.File, Name: other.shortName(), Line: line, Tag: plural(other.Days, "day", "days"), Chosen: other.File == d.File,
				URL: "/replay?" + url.Values{"day": {other.File}, "speed": {view.Speed}}.Encode(),
			})
		}
	}
	if len(regions) > 1 {
		for _, region := range regions {
			view.Sources = append(view.Sources, choice{
				Label: region, Chosen: region == d.Region,
				URL: "/replay?" + url.Values{"region": {region}, "speed": {view.Speed}}.Encode(),
			})
		}
	}
	view.Caption, view.SourceURL = d.caption(), d.SourceURL

	view.NoServers = f.GPUs == 0
	// Too little sun: the day's solar energy is less than what the fleet
	// draws in a day at its lowest.
	sunWh, lowestWh := d.FullHours*site.PVPeakW, float64(f.LowestDrawMW())/1000*24
	if d.recorded() {
		// The mean of the run's days.
		sunWh = d.meanFullHours() * site.PVPeakW
	}
	if f.GPUs > 0 && sunWh < lowestWh {
		view.WarningTitle = "Too little sun for this site"
		view.Warning = fmt.Sprintf("The panels make about %s kWh a day. The GPUs need %s kWh a day at their lowest.",
			trim(math.Round(sunWh/1000), 0), trim(math.Round(lowestWh/1000), 0))
	}

	view.Shown = true
	view.Title, view.Date = d.shortName(), d.dates()
	if d.weather() || d.calculated() {
		view.Title += ", " + d.City()
	}
	if d.Note != "" {
		// What the trace says of its days, such as snow on the modules.
		view.Subtitle = sentence(upperFirst(d.Note))
	}
	view.Legend = []legendItem{{Name: "Solar power", Colour: _colourSun}}
	view.Tiles = dayTiles(pl)
	view.Chart = newSunChart(pl)
	view.Note = realSize(d, site.PVPeakW, true)
}

// dayTiles is the three figures above the chart of a solar day, or of a
// run of several: the highest solar power, the solar energy, and when
// the sun gives at least the fleet's full draw.
func dayTiles(pl plan) []tile {
	d, peakW := pl.sun.day, pl.site.PVPeakW
	fullW := float64(pl.fleet.FullDrawMW()) / 1000
	highest, hours, covered := d.Highest, d.FullHours, 0
	if d.Days > 1 {
		highest, hours = 0, 0
		for n := 1; n <= d.Days; n++ {
			highest = math.Max(highest, d.peak(n))
			hours += d.of(n).FullHours * d.Scale(n)
			if fullW > 0 && d.peak(n)*peakW >= fullW {
				covered++
			}
		}
	}
	covers := "Never"
	switch {
	case fullW <= 0:
		covers = "–"
	case d.Days > 1 && covered == d.Days:
		covers = "Every day"
	case d.Days > 1 && covered > 0:
		covers = fmt.Sprintf("%d of %d days", covered, d.Days)
	case d.Days <= 1 && pl.carries:
		covers = clock(pl.carryFirst) + " to " + clock(pl.carryLast)
	}
	return []tile{
		{Label: "Solar peak", Value: kw(highest * peakW)},
		{Label: "Solar energy", Value: kwh(hours * peakW)},
		{Label: "Sun covers the GPUs", Value: covers},
	}
}

// hoursOf writes hours, rounded, as "12 hours", or "Under 6 hours" when
// they are a tenth or more short of the rounded number.
func hoursOf(h float64) string {
	n := int(math.Round(h))
	if float64(n)-h >= 0.1 {
		return "Under " + plural(n, "hour", "hours")
	}
	return plural(n, "hour", "hours")
}

// newSunChart draws the solar power of the hours a run replays: the day
// from midnight to midnight, or for a run of several days its hours from
// the start time, with a line at each midnight.
func newSunChart(pl plan) (c sunChart) {
	d, peakW := pl.sun.day, pl.site.PVPeakW
	fullW := float64(pl.fleet.FullDrawMW()) / 1000
	c = sunChart{TopLabel: kw(peakW), MidLabel: kw(peakW / 2), DrawY: -1, Height: 300}
	y := func(share float64) float64 { return _chartH - share*_sunTop }
	if peakW > 0 && fullW > 0 && fullW <= peakW*_chartH/_sunTop {
		c.DrawY = round1(y(fullW / peakW))
	}

	// One point for each 5 minutes of a day, and for each 20 minutes of
	// a run of several.
	start, hours, part := 0.0, 24.0, 300.0
	if d.Days > 1 {
		start, hours, part = _replayStartSeconds, float64(d.Days)*24, 1200
	}
	n := int(hours * 3600 / part)
	var b strings.Builder
	// The day's peak, and where the sun crosses the fleet's full draw.
	var markers []plotMarker
	peakShare, peakX, before := 0.0, 0.0, 0.0
	for i := 0; i < n; i++ {
		from := start + float64(i)*part
		share := pl.sun.Mean(from, from+part) * d.Scale(int(math.Floor(from/_daySeconds))+1)
		x := (float64(i) + 0.5) / float64(n) * _chartW
		if share > peakShare {
			peakShare, peakX = share, x
		}
		if line := fullW / math.Max(peakW, 1); c.DrawY >= 0 && i > 0 && (before < line) != (share < line) {
			markers = append(markers, plotMarker{Left: round1(x / 10), Top: round1(c.DrawY / _chartH * 100), Colour: _colourSun})
		}
		before = share
		if i == 0 {
			fmt.Fprintf(&b, "M0,%s", trim(y(share), 1))
		}
		fmt.Fprintf(&b, "L%s,%s", trim(x, 1), trim(y(share), 1))
		if i == n-1 {
			fmt.Fprintf(&b, "L1000,%s", trim(y(share), 1))
		}
	}
	c.Line = b.String()
	c.Area = c.Line + "L1000,240L0,240Z"
	if d.Days <= 1 && peakShare > 0 {
		markers = append(markers, plotMarker{Left: round1(peakX / 10), Top: round1(y(peakShare) / _chartH * 100), Colour: _colourSun, Label: kw(peakShare * peakW)})
	}
	full := "GPUs at full power " + kw(fullW)
	defer func() {
		c.draw(_colourSun, full)
		if d.Days <= 1 {
			c.Plot.Markers = markers
		}
	}()

	drawn := ""
	if c.DrawY >= 0 {
		drawn = fmt.Sprintf(" A dashed line at %s kilowatts marks the power the GPUs need at full power.", trim(fullW/1000, 2))
	}
	if d.Days > 1 {
		for n := 1; n <= d.Days; n++ {
			at := (float64(n)*_daySeconds - start) / (hours * 3600)
			c.Midnights = append(c.Midnights, round1(at*_chartW))
		}
		c.Axis = []axisLabel{{Text: "Day 1"}}
		for i, x := range c.Midnights {
			c.Axis = append(c.Axis, axisLabel{Text: fmt.Sprintf("Day %d", i+2), At: round1(x / 10)})
		}
		var peaks []string
		for n := 1; n <= d.Days; n++ {
			peaks = append(peaks, fmt.Sprintf("day %d peaks at %s kilowatts", n, trim(d.peak(n)*peakW/1000, 1)))
		}
		c.Description = fmt.Sprintf("Solar power over the %s days of the run, from %s on day 1 to %s on day %d: %s.%s",
			word(d.Days), _replayStart, _replayStart, d.Days+1, list(peaks), drawn)
		return c
	}
	c.Spread = true
	for _, text := range []string{"00:00", "06:00", "12:00", "18:00", "24:00"} {
		c.Axis = append(c.Axis, axisLabel{Text: text})
	}
	c.Description = "Solar power over the day. No output." + drawn
	if d.HasOutput {
		c.Description = fmt.Sprintf("Solar power over the day. Nothing before %s, a peak of %s kilowatts, and nothing after %s.%s",
			clock(d.First), trim(d.Highest*peakW/1000, 1), clock(d.Last), drawn)
	}
	return c
}

// tag is the tag of a day in the list: where its data is from, or for a
// run made by scaling one day, its number of days.
func (d day) tag() string {
	switch {
	case d.weather():
		return "From weather records"
	case d.Days > 1 && !d.recorded():
		return plural(d.Days, "day", "days")
	case d.Kind == "":
		return ""
	}
	return upperFirst(d.Kind)
}

// meanFullHours is the mean full-sun hours of the days of a run, from
// each day's own rows.
func (d day) meanFullHours() float64 {
	var sum float64
	for n := 1; n <= d.Days; n++ {
		sum += d.of(n).FullHours
	}
	return sum / float64(max(d.Days, 1))
}

// upperFirst writes a word with a capital first letter.
func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// every writes a trace's step, such as "4 seconds" or "minute".
func every(seconds int) string {
	switch {
	case seconds == 1:
		return "second"
	case seconds == 60:
		return "minute"
	case seconds == 3600:
		return "hour"
	case seconds%60 == 0:
		return fmt.Sprintf("%d minutes", seconds/60)
	}
	return fmt.Sprintf("%d seconds", seconds)
}

// sentence ends text with a full stop if it has none.
func sentence(text string) string {
	text = strings.TrimSpace(text)
	if text == "" || strings.HasSuffix(text, ".") {
		return text
	}
	return text + "."
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// lastRunLine says how the last replay ended, for the Replay page.
func (s *Server) lastRunLine(r *http.Request) string {
	run, err := s.lastRun(r)
	if err != nil || run == nil {
		return ""
	}
	switch run.GetOutcome() {
	case inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED:
		// Its result is on the Overview.
		return ""
	case inventoryv1.RunOutcome_RUN_OUTCOME_STOPPED:
		return "The last replay was stopped before its end."
	case inventoryv1.RunOutcome_RUN_OUTCOME_FAILED:
		return "The last replay did not run to its end. " + run.GetFailure()
	}
	return ""
}

// lastRun returns the newest run, or nil with none.
func (s *Server) lastRun(r *http.Request) (*inventoryv1.Run, error) {
	ctx, cancel := contextWithTimeout(r, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.ListRuns(ctx, &inventoryv1.ListRunsRequest{PageSize: 1, SiteId: s.openSiteID(ctx)})
	if err != nil {
		s.cfg.Logger.Printf("console: list runs: %v", err)
		return nil, err
	}
	if len(resp.GetRuns()) == 0 {
		return nil, nil
	}
	return resp.GetRuns()[0], nil
}

func (s *Server) handleReplayStart(w http.ResponseWriter, r *http.Request, sess session) {
	// A real site has no replays: the inventory manager starts none.
	if settings, err := s.settings(r.Context()); err == nil && isLive(settings) {
		http.Redirect(w, r, sitePage(r, "/live"), http.StatusSeeOther)
		return
	}
	file, speed := r.PostFormValue("day"), r.PostFormValue("speed")
	var shown *startError
	budgetFields, fixed := readBudgetForm(r.PostForm), readFixedForm(r.PostForm)
	var (
		budget *inventoryv1.RunBudget
		err    error
	)
	if fixed.On && budgetFields.On {
		err = &startError{_fixedOrBudget}
	} else {
		budget, err = budgetFields.window()
	}
	if err == nil {
		err = s.start(r.Context(), file, parseSpeed(speed), r.PostFormValue("idle_release") == _on, budget, fixed)
	}
	switch {
	case err == nil:
		http.Redirect(w, r, "/replay/run", http.StatusSeeOther)
	case errors.Is(err, errRunGoing):
		// One replay at a time: the second start is refused.
		http.Error(w, "A replay is already running. Stop it, or wait for it to end, before starting another.", http.StatusConflict)
	case errors.As(err, &shown):
		s.renderChoose(w, r, sess, http.StatusUnprocessableEntity, "", file, speed, shown.text)
	case errors.Is(err, errNoTrace):
		s.renderChoose(w, r, sess, http.StatusUnprocessableEntity, "", "", speed, "That day is no longer on the list. Choose a day and start again.")
	default:
		s.cfg.Logger.Printf("console: start a replay: %v", err)
		s.renderChoose(w, r, sess, http.StatusBadGateway, "", file, speed, "The replay could not start. Check that the simulator and the inventory manager are running, then try again.")
	}
}

func (s *Server) handleReplayStop(w http.ResponseWriter, r *http.Request, _ session) {
	if err := s.stop(r.Context()); err != nil {
		s.cfg.Logger.Printf("console: stop the replay: %v", err)
		http.Error(w, "The replay could not be stopped. Try again.", http.StatusBadGateway)
		return
	}
	http.Redirect(w, r, "/replay", http.StatusSeeOther)
}
