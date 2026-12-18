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

// choosePage is what the Replay page shows while no replay runs.
type choosePage struct {
	// Problem says why the page has no days to show. Empty when it has.
	Problem string
	// LastRun says how the last replay ended. Empty with none.
	LastRun string
	// Regions is the row of regions, empty when the days are all of one.
	Regions []choice
	Days    []dayChoice
	// File is the chosen day's file name and Speed the chosen speed.
	File   string
	Speed  string
	Speeds []choice
	// Rows is the table of run settings.
	Rows []labelled
	// StartProblem says why this day cannot be replayed. Empty when it
	// can.
	StartProblem string
	// Warning says that the day has too little sun for the site. Empty
	// when it has enough.
	Warning string
	// Comparison is the line under "Start replay".
	Comparison string
	// IdleRelease is how the switch "Release power from idle GPUs"
	// stands when the page opens: as controller.idle_release is stored.
	IdleRelease bool
	// Budget is the switch "Apply a budget from outside" and its fields:
	// off with the usual times when the page opens. NoBudget says why the
	// switch cannot be used, empty when it can.
	Budget   budgetForm
	NoBudget string

	// Grid is true on a site on a grid connection, whose page has no
	// list of days: GridLine says what the day is, and GridWarning that
	// the site has no connection limit. Both empty on a solar site.
	Grid                  bool
	GridLine, GridWarning string
	// Loads is true on a site on a shared connection: its page lists the
	// day with nothing else on the connection and the recorded days of
	// other load, grouped by use where a solar site's are by region.
	// Shape is true when a recorded day is chosen: the page then draws
	// its shape, and ShapeLegend names the line.
	Loads, Shape bool
	ShapeLegend  string

	Title, Subtitle string
	// DrawLegend names the dashed line.
	DrawLegend string
	Tiles      []tile
	Chart      sunChart
	// Note is the line under the chart and Source the page's last line.
	// SourceURL is the page of the dataset the day was made from, which
	// the last line links to. Empty for a day with none.
	Note, Source string
	SourceURL    string
}

// choice is one of a row of choices.
type choice struct {
	Label, Value string
	Chosen       bool
	// URL is where choosing it leads, for a choice that is a link.
	URL string
}

// dayChoice is one day of the list.
type dayChoice struct {
	File, Name, Line, Tag string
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
	view := &choosePage{LastRun: s.lastRunLine(r)}
	p.Choose = view
	s.withSteps(ctx, &p, f, _stepChooseData)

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
			if d, ok := fillChooseLoad(view, st, days, region, file); ok {
				chosen.day = d
				if chosen.fractions, err = s.fractions(ctx, d); err != nil {
					s.cfg.Logger.Printf("console: %v", err)
				}
			}
			view.Loads = true
		}
		fillChooseGrid(view, st, f, parseSpeed(speed), chosen)
		s.chooseSwitches(r, &p, view, problem)
		s.render(w, status, s.pages["replay"], "layout", p)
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
		s.render(w, http.StatusBadGateway, s.pages["replay"], "layout", p)
		return
	}

	chosen := chooseDay(days, region, file)
	pl, err := s.plan(ctx, chosen, f, site)
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
		view.Problem = "The simulator is not answering, so the day cannot be shown."
		s.render(w, http.StatusBadGateway, s.pages["replay"], "layout", p)
		return
	}
	fillChoose(view, days, pl, parseSpeed(speed))
	s.chooseSwitches(r, &p, view, problem)
	s.render(w, status, s.pages["replay"], "layout", p)
}

// chooseSwitches fills the Replay page's two switches and the line under
// "Start replay". problem is why a start failed, empty if none did.
func (s *Server) chooseSwitches(r *http.Request, p *page, view *choosePage, problem string) {
	view.IdleRelease = p.settings[_keyIdleRelease].GetValue() == _on
	view.Budget = budgetForm{From: _budgetFromDefault, To: _budgetToDefault, Watts: _budgetWattsDefault}
	if s.cfg.Budgets == nil {
		view.NoBudget = _noBudgetToken
	}
	if r.Method == http.MethodPost {
		// A start that failed: the switches as the form had them.
		view.IdleRelease = r.PostFormValue("idle_release") == _on
		view.Budget = readBudgetForm(r.PostForm)
	}
	if problem != "" {
		view.StartProblem = problem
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

// fillChoose fills the Replay page for a chosen day.
func fillChoose(view *choosePage, days []day, pl plan, speed float64) {
	d, f, site := pl.sun.day, pl.fleet, pl.site
	view.File, view.Speed = d.File, trim(speed, 0)

	var regions, places []string
	for _, other := range days {
		if !contains(regions, other.Region) {
			regions = append(regions, other.Region)
		}
		if other.Region == d.Region && !contains(places, other.Place) {
			places = append(places, other.Place)
		}
	}
	for _, other := range days {
		if other.Region == d.Region {
			view.Days = append(view.Days, dayChoice{
				File: other.File, Name: other.Name, Line: other.listLine(len(places) > 1), Tag: other.tag(), Chosen: other.File == d.File,
			})
		}
	}
	if len(regions) > 1 {
		for _, region := range regions {
			view.Regions = append(view.Regions, choice{
				Label: region, Chosen: region == d.Region,
				URL: "/replay?" + url.Values{"region": {region}, "speed": {view.Speed}}.Encode(),
			})
		}
	}
	minutes := 0
	for _, sp := range _speeds {
		view.Speeds = append(view.Speeds, choice{
			Label: fmt.Sprintf("%d min", sp.Minutes), Value: trim(sp.Speed, 0), Chosen: sp.Speed == speed,
		})
		if sp.Speed == speed {
			minutes = sp.Minutes
		}
	}

	several := d.Days > 1
	if several {
		view.Rows = append(view.Rows, labelled{"Runs for", fmt.Sprintf("%d days, about %d min", d.Days, d.Days*minutes)})
	}
	battery := "battery full"
	if site.Battery.StartSoCPct < 99.5 {
		battery = fmt.Sprintf("battery at %s%%", trim(site.Battery.StartSoCPct, 0))
	}
	gpus := "None reporting"
	if f.GPUs > 0 {
		gpus = fmt.Sprintf("%d, up to %s each", f.GPUs, watts(f.HighestLimitMW))
	}
	view.Rows = append(view.Rows,
		labelled{"Starts at", _replayStart + ", " + battery},
		labelled{"GPUs", gpus},
		labelled{"Solar at peak", kw(site.PVPeakW)},
		labelled{"Battery", fmt.Sprintf("%s kWh, %s%% reserve", trim(site.Battery.CapacityWh/1000, 1), trim(site.Battery.ReservePct, 1))},
	)
	fullW := float64(f.FullDrawMW()) / 1000
	if f.GPUs == 0 {
		view.StartProblem = "No GPU server is reporting yet. A replay needs at least one."
	}
	// Too little sun: the day's solar energy is less than what the fleet
	// draws in a day at its lowest.
	sunWh, lowestWh := d.FullHours*site.PVPeakW, float64(f.LowestDrawMW())/1000*24
	if d.recorded() {
		// The mean of the run's days.
		sunWh = d.meanFullHours() * site.PVPeakW
	}
	switch {
	case f.GPUs > 0 && sunWh < lowestWh && d.recorded():
		view.Warning = fmt.Sprintf("Over these days the panels make about %s kWh a day. The GPUs need %s kWh a day at their lowest power, so the battery drains a little more each day.",
			trim(math.Round(sunWh/1000), 0), trim(math.Round(lowestWh/1000), 0))
	case f.GPUs > 0 && sunWh < lowestWh:
		view.Warning = fmt.Sprintf("On this day the panels make about %s kWh. The GPUs need %s kWh a day at their lowest power, so the battery drains a little more each day.",
			trim(math.Round(sunWh/1000), 0), trim(math.Round(lowestWh/1000), 0))
	}
	view.Comparison = "The comparison with fixed limits is worked out from the same day."
	if several {
		view.Comparison = fmt.Sprintf("The comparison with fixed limits is worked out from the same %s days.", word(d.Days))
	}

	view.Title = d.Name + ", " + d.Date.Format("2 January 2006")
	view.Subtitle = fmt.Sprintf("Recorded at a solar farm in %s, one reading every %s.", d.Place, every(d.StepSeconds))
	switch {
	case d.saved():
		view.Subtitle = fmt.Sprintf("Readings from your site, one every %s.", every(d.StepSeconds))
	case d.calculated():
		view.Title = d.Name + ", " + d.City()
		view.Subtitle = "Calculated for a clear sky. A real day has clouds and gives less."
	case d.weather():
		view.Title = d.Name + ", " + d.City()
		view.Subtitle = _weatherNote
	}
	switch {
	case several && d.recorded() && d.weather():
		view.Title = d.Name + ", " + d.City()
		view.Subtitle = fmt.Sprintf("%s days, from %s to %s. %s", upperFirst(word(d.Days)), d.Date.Format("2 January 2006"), d.lastDate().Format("2 January 2006"), _weatherNote)
	case several && d.recorded():
		view.Title = d.Name
		view.Subtitle = fmt.Sprintf("%s recorded days, from %s to %s.", upperFirst(word(d.Days)), d.Date.Format("2 January 2006"), d.lastDate().Format("2 January 2006"))
	case several:
		view.Title = d.Name
		view.Subtitle = fmt.Sprintf("The recorded sunny day, replayed over %s days.", word(d.Days))
		if names, shares := d.scaledDays(); len(names) > 0 {
			view.Subtitle += fmt.Sprintf(" %s scaled down to %s of its sun.", daysAre(names), list(shares))
		}
	}
	if d.Note != "" {
		// What the trace says of its days, such as snow on the modules.
		view.Subtitle += " " + sentence(upperFirst(d.Note))
	}
	if f.GPUs > 0 {
		view.DrawLegend = fmt.Sprintf("Full power for %s, %s", plural(f.GPUs, "GPU", "GPUs"), kw(fullW))
	}

	switch {
	case several && d.recorded():
		view.Tiles = append(view.Tiles, tile{"Runs for", plural(d.Days, "day", "days"),
			fmt.Sprintf("%s on day 1 to %s on day %d", _replayStart, _replayStart, d.Days+1)})
		// Each day's own sun, worked out from its rows.
		for n := 1; n <= d.Days; n++ {
			view.Tiles = append(view.Tiles, tile{fmt.Sprintf("Day %d", n),
				fullSun(d.of(n).FullHours) + " full-sun hours",
				fmt.Sprintf("%s at its peak", kw(d.peak(n)*site.PVPeakW))})
		}
	case several:
		view.Tiles = append(view.Tiles, tile{"Runs for", plural(d.Days, "day", "days"),
			fmt.Sprintf("%s on day 1 to %s on day %d", _replayStart, _replayStart, d.Days+1)})
		for n := 2; n <= d.Days; n++ {
			view.Tiles = append(view.Tiles, tile{fmt.Sprintf("Day %d", n),
				fmt.Sprintf("%s%% of the sun", trim(d.Scale(n)*100, 0)),
				fmt.Sprintf("%s at its peak", kw(d.Highest*d.Scale(n)*site.PVPeakW))})
		}
	default:
		view.Tiles = dayTiles(pl)
	}

	view.Chart = newSunChart(pl)
	switch {
	case several && d.recorded():
		// The days whose sun never reaches the fleet's full draw.
		var short []string
		for n := 1; n <= d.Days; n++ {
			if d.peak(n)*site.PVPeakW < fullW {
				short = append(short, strconv.Itoa(n))
			}
		}
		switch {
		case f.GPUs == 0:
		case len(short) == 0:
			view.Note = "The sun passes the dashed line on every day of the run."
		case len(short) == d.Days:
			view.Note = "The sun never reaches the dashed line on these days. It cannot run every GPU at full power."
		case len(short) == 1:
			view.Note = fmt.Sprintf("Day %s does not reach the dashed line. Its sun cannot run every GPU at full power.", short[0])
		default:
			view.Note = fmt.Sprintf("Days %s do not reach the dashed line. Their sun cannot run every GPU at full power.", list(short))
		}
	case several:
		names, _ := d.scaledDays()
		pass := len(names) > 0
		for n := 2; n <= d.Days; n++ {
			if d.Scale(n) < 1 && d.Highest*d.Scale(n)*site.PVPeakW < fullW {
				pass = false
			}
		}
		switch {
		case len(names) == 0:
		case pass:
			view.Note = fmt.Sprintf("%s still pass the dashed line, but not by much. Their sun cannot run every GPU at full power and also refill the battery for the night.", daysOnly(names))
		default:
			view.Note = fmt.Sprintf("%s do not all reach the dashed line. Their sun cannot run every GPU at full power.", daysOnly(names))
		}
	default:
		view.Note = dayNote(pl)
	}
	view.Source = fmt.Sprintf("Solar data: %s Scaled so that the plant's peak is %s.", sentence(d.Source), kw(site.PVPeakW))
	view.SourceURL = d.SourceURL
	if d.weather() && d.HasLatitude {
		view.Source = fmt.Sprintf("Solar data: %s Worked out for %s (%s), %sscaled to this site's %s of panels. Not measured data.",
			sentence(d.Source), d.City(), latitude(d.Latitude), panels(d), kw(site.PVPeakW))
	}
	if d.calculated() && d.HasLatitude {
		view.Source = fmt.Sprintf("Solar data: calculated for %s (%s) on %s. Clear sky, %sscaled to this site's %s of panels. Not measured data.",
			d.City(), latitude(d.Latitude), d.Date.Format("2 January"), panels(d), kw(site.PVPeakW))
	}
}

// latitude writes degrees of latitude, such as "60.2° N".
func latitude(deg float64) string {
	if deg < 0 {
		return trim(-deg, 1) + "° S"
	}
	return trim(deg, 1) + "° N"
}

// panels writes how the panels of a calculated or weather-based day sit, such as "panels
// tilted 40° and facing south, ", or nothing for a trace that does not
// say.
func panels(d day) string {
	if d.Tilt == "" {
		return ""
	}
	facing := "south"
	if d.Latitude < 0 {
		facing = "north"
	}
	return fmt.Sprintf("panels tilted %s° and facing %s, ", d.Tilt, facing)
}

// dayTiles is the three facts above the chart of one day.
func dayTiles(pl plan) []tile {
	d := pl.sun.day
	up, daylight := "No sun", "The day has no output"
	if d.HasOutput {
		up = clock(d.First) + " to " + clock(d.Last)
		daylight = hoursOf(float64(d.Last-d.First)/3600) + " of daylight"
	}
	alone, helps := "Never", "The battery helps all day"
	if pl.carries {
		alone, helps = clock(pl.carryFirst)+" to "+clock(pl.carryLast), "Outside this, the battery helps"
		if span := float64(pl.carryLast-pl.carryFirst) / 3600; span < _shortCarry {
			helps = "About " + plural(int(math.Max(1, math.Round(span))), "hour", "hours") + " around midday"
		}
	}
	return []tile{
		{"Full-sun hours", trim(d.FullHours, 1) + " h", "The whole day's sun, added up"},
		{"Sun is up", up, daylight},
		{"Sun alone runs every GPU", alone, helps},
	}
}

// _shortCarry is the most hours the sun carries the fleet for which the
// tile says how long, rather than that the battery helps outside them.
const _shortCarry = 3

// hoursOf writes hours, rounded, as "12 hours", or "Under 6 hours" when
// they are a tenth or more short of the rounded number.
func hoursOf(h float64) string {
	n := int(math.Round(h))
	if float64(n)-h >= 0.1 {
		return "Under " + plural(n, "hour", "hours")
	}
	return plural(n, "hour", "hours")
}

// dayNote is the line under the chart of one day.
func dayNote(pl plan) string {
	if !pl.carries {
		return "The sun never covers the whole load on this day."
	}
	hours := int(math.Round(float64(pl.carryLast-pl.carryFirst) / 3600))
	return fmt.Sprintf("The sun covers the whole load for about %s.", pluralWord(hours, "hour", "hours"))
}

// newSunChart draws the solar power of the hours a run replays: the day
// from midnight to midnight, or for a run of several days its hours from
// the start time, with a line at each midnight.
func newSunChart(pl plan) sunChart {
	d, peakW := pl.sun.day, pl.site.PVPeakW
	fullW := float64(pl.fleet.FullDrawMW()) / 1000
	c := sunChart{TopLabel: kw(peakW), MidLabel: kw(peakW / 2), DrawY: -1, Height: 300}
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
	for i := 0; i < n; i++ {
		from := start + float64(i)*part
		share := pl.sun.Mean(from, from+part) * d.Scale(int(math.Floor(from/_daySeconds))+1)
		x := (float64(i) + 0.5) / float64(n) * _chartW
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

// listLine is the second line of a day in the list. A calculated day
// shows its place, with its country when the region has days of more
// than one place.
func (d day) listLine(places bool) string {
	if d.calculated() && d.Days == 1 {
		place := d.City()
		if places {
			place = d.Place
		}
		return place + ", " + d.Date.Format("2 January")
	}
	if d.recorded() {
		from := d.Date.Format("2 Jan")
		if d.Date.Month() == d.lastDate().Month() {
			from = d.Date.Format("2")
		}
		line := fmt.Sprintf("%s to %s, %s full-sun hours a day", from, d.lastDate().Format("2 Jan 2006"), fullSun(d.meanFullHours()))
		if d.weather() {
			// Weather-based runs are of more than one place.
			return d.City() + ", " + line
		}
		return line
	}
	if d.Days > 1 {
		if names, shares := d.scaledDays(); len(names) > 0 {
			return fmt.Sprintf("%s %s of the sun", daysHave(names), list(shares))
		}
		return plural(d.Days, "day", "days") + " of the recorded sun"
	}
	return d.Date.Format("2 Jan 2006") + ", every " + every(d.StepSeconds)
}

// _weatherNote is what the page says of data of the kind "weather".
const _weatherNote = "Hourly output worked out by PVGIS from satellite and weather records for these dates. Not a recording of a plant."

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

// fullSun writes full-sun hours: one decimal, or two for less than an
// hour, which a winter day in the north gives.
func fullSun(hours float64) string {
	if hours < 1 {
		return trim(hours, 2)
	}
	return trim(hours, 1)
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

// scaledDays returns the days of a run that are not at 100% of the sun,
// as "2", "3", and each one's share, as "54%", "45%".
func (d day) scaledDays() (names, shares []string) {
	for n := 1; n <= d.Days; n++ {
		if sc := d.Scale(n); sc < 1 {
			names = append(names, strconv.Itoa(n))
			shares = append(shares, trim(sc*100, 0)+"%")
		}
	}
	return names, shares
}

// daysOnly writes "Day 2" or "Days 2 and 3".
func daysOnly(names []string) string {
	if len(names) == 1 {
		return "Day " + names[0]
	}
	return "Days " + list(names)
}

func daysHave(names []string) string {
	if len(names) == 1 {
		return daysOnly(names) + " has"
	}
	return daysOnly(names) + " have"
}

func daysAre(names []string) string {
	if len(names) == 1 {
		return daysOnly(names) + " is"
	}
	return daysOnly(names) + " are"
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

// pluralWord is plural with the number as a word, such as "nine hours".
func pluralWord(n int, one, many string) string {
	if n == 1 {
		return "one " + one
	}
	return word(n) + " " + many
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
		return fmt.Sprintf("The last replay, %s, was stopped before its end.", run.GetTitle())
	case inventoryv1.RunOutcome_RUN_OUTCOME_FAILED:
		return fmt.Sprintf("The last replay, %s, did not run to its end. %s", run.GetTitle(), run.GetFailure())
	}
	return ""
}

// lastRun returns the newest run, or nil with none.
func (s *Server) lastRun(r *http.Request) (*inventoryv1.Run, error) {
	ctx, cancel := contextWithTimeout(r, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.ListRuns(ctx, &inventoryv1.ListRunsRequest{PageSize: 1})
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
	file, speed := r.PostFormValue("day"), r.PostFormValue("speed")
	var shown *startError
	budget, err := readBudgetForm(r.PostForm).window()
	if err == nil {
		err = s.start(r.Context(), file, parseSpeed(speed), r.PostFormValue("idle_release") == _on, budget)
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
