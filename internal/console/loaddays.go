package console

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Recorded days of other load: what a site on a shared connection
// replays in place of the day with nothing else on the connection. Each
// is a trace of the simulator's with the header t_seconds,load_fraction.
// The replay scales its fractions to the site's "Other load at its peak".

const (
	// _loadStart is the time of day a run of a recorded day of other load
	// starts at: the day's first reading. Such a run plays the day, or the
	// days, from midnight to midnight, as recorded.
	_loadStart = "00:00"
	// _noPeakStored says why a recorded day cannot be replayed yet.
	_noPeakStored = "The site has no \"Other load at its peak\", so a recorded day has nothing to be scaled to. Set it in Settings."
)

// newLoadDay reads a trace of other load from the simulator's list. It
// returns false for any other trace, and for one that could not be read.
func newLoadDay(t simTrace) (day, bool, error) {
	if t.Error != "" || t.Facts == nil || !t.Load {
		return day{}, false, nil
	}
	f := t.Fields
	d := day{
		File: t.Name, Name: f["name"], Place: f["place"], Kind: f["kind"], Source: f["source"],
		Load: true, Use: strings.TrimSpace(f["use"]),
		Days: 1, FullHours: t.Facts.FullOutputHours, Highest: t.Facts.HighestFraction,
	}
	if d.Name == "" {
		d.Name = t.Name
	}
	d.SourceURL = sourceURL(f["source_url"])
	d.Note = strings.TrimSpace(f["note"])
	var err error
	if d.Date, err = time.Parse("2006-01-02 -07:00", f["date"]+" "+f["clock"]); err != nil {
		return day{}, false, fmt.Errorf("trace %s: date %q and clock %q", t.Name, f["date"], f["clock"])
	}
	if d.StepSeconds, err = strconv.Atoi(f["step_seconds"]); err != nil || d.StepSeconds <= 0 || _daySeconds%d.StepSeconds != 0 {
		return day{}, false, fmt.Errorf("trace %s: step_seconds %q", t.Name, f["step_seconds"])
	}
	// A recording of other load holds as many days of rows as its run
	// has.
	if d.Days = len(t.Days); d.Days < 1 || d.Days > _maxDays {
		return day{}, false, fmt.Errorf("trace %s: %d days of rows: want from 1 to %d", t.Name, len(t.Days), _maxDays)
	}
	for _, facts := range t.Days {
		d.Each = append(d.Each, newDayFacts(facts))
	}
	return d, true, nil
}

// loadDays returns the recorded days of other load: by use, and of one
// use the single days before the runs of several, each in the order of
// their file names.
func (s *Server) loadDays(ctx context.Context) ([]day, error) {
	traces, err := s.sim.traces(ctx)
	if err != nil {
		return nil, err
	}
	var out []day
	for _, t := range traces {
		d, ok, err := newLoadDay(t)
		if err != nil {
			s.cfg.Logger.Printf("console: %v", err)
			continue
		}
		if ok {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.Use != b.Use:
			return a.Use < b.Use
		case a.Days != b.Days:
			return a.Days < b.Days
		}
		return a.Name < b.Name
	})
	return out, nil
}

// loadDayByFile returns the recorded day of other load of a file name, or
// errNoTrace.
func (s *Server) loadDayByFile(ctx context.Context, file string) (day, error) {
	days, err := s.loadDays(ctx)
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

// gridSun is what the pages draw of a grid run's day: the recorded day of
// other load the run replays, with its rows, or the day with nothing else
// on the connection. at is a time of the run, which dates that day. A
// recorded day the simulator no longer has is shown on the clock of at.
func (s *Server) gridSun(ctx context.Context, trace string, at time.Time) sun {
	if trace == "" || trace == _gridTrace {
		return sun{day: gridDay(at)}
	}
	d, err := s.loadDayByFile(ctx, trace)
	if err != nil {
		if !errors.Is(err, errNoTrace) {
			s.cfg.Logger.Printf("console: the day of other load %s: %v", trace, err)
		}
		return sun{day: gridDay(at)}
	}
	fractions, err := s.fractions(ctx, d)
	if err != nil {
		s.cfg.Logger.Printf("console: the day of other load %s: %v", trace, err)
	}
	return sun{day: d, fractions: fractions}
}

// stepTag says a source's step as a tag has it: "Hourly", "1 min".
func stepTag(seconds int) string {
	switch {
	case seconds == 3600:
		return "Hourly"
	case seconds%3600 == 0:
		return fmt.Sprintf("%d h", seconds/3600)
	case seconds%60 == 0:
		return fmt.Sprintf("%d min", seconds/60)
	}
	return fmt.Sprintf("%d s", seconds)
}

// loadLine is the second line of a recorded day of other load in the
// list: its date, or the dates of a run of several days.
func (d day) loadLine() string {
	if d.Days > 1 {
		last := d.Date.AddDate(0, 0, d.Days-1)
		return fmt.Sprintf("%s to %s", d.Date.Format("Mon 2 Jan"), last.Format("Mon 2 Jan 2006"))
	}
	return d.Date.Format("Monday 2 January 2006")
}

// fillChooseLoad fills the Replay page of a site on a shared connection:
// the day with nothing else on the connection first, then the recorded
// days of other load by use. file is the day asked for and use the use
// asked for; with neither the day with nothing else is chosen. It returns
// the chosen recorded day, if one is.
func fillChooseLoad(view *choosePage, st siteSettings, days []day, use, file string) (day, bool) {
	var chosen *day
	for i := range days {
		if days[i].File == file {
			chosen = &days[i]
		}
	}
	if chosen == nil && file == "" && use != "" {
		for i := range days {
			if days[i].Use == use {
				chosen = &days[i]
				break
			}
		}
	}
	if chosen != nil {
		use = chosen.Use
	} else {
		use = ""
	}

	// The row of uses: nothing else first, then each use once.
	view.Regions = []choice{{Label: "Nothing else", Chosen: use == "", URL: "/replay?speed=" + view.Speed}}
	seen := map[string]bool{}
	for _, d := range days {
		if seen[d.Use] {
			continue
		}
		seen[d.Use] = true
		view.Regions = append(view.Regions, choice{
			Label: upperFirst(d.Use), Chosen: d.Use == use,
			URL: "/replay?use=" + url.QueryEscape(d.Use) + "&speed=" + view.Speed,
		})
	}
	if chosen == nil {
		view.Days = []dayChoice{{File: _gridTrace, Name: _gridTitle, Line: "The other load is 0 W all day", Chosen: true}}
		return day{}, false
	}
	for _, d := range days {
		if d.Use != use {
			continue
		}
		view.Days = append(view.Days, dayChoice{
			File: d.File, Name: d.Name, Line: d.loadLine(), Tag: "Recorded · " + stepTag(d.StepSeconds), Chosen: d.File == chosen.File,
		})
	}
	view.File = chosen.File
	return *chosen, true
}

// fillLoadShape fills the Replay page's right-hand side for a recorded
// day of other load: its title, three tiles, its shape drawn as a solar
// day's is, and its source.
func fillLoadShape(view *choosePage, st siteSettings, sn sun) {
	d, peakW := sn.day, st.OtherLoadPeakW
	view.Shape = true
	view.Title = fmt.Sprintf("%s, %s", d.Name, d.Date.Format("2 Jan 2006"))
	if d.Days > 1 {
		view.Title = fmt.Sprintf("%s, from %s", d.Name, d.Date.Format("2 Jan 2006"))
	}
	view.Subtitle = fmt.Sprintf("%s · %s · one reading every %s", upperFirst(d.Use), d.Place, every(d.StepSeconds))
	view.ShapeLegend = "Other load"

	var hours, highest float64
	for _, e := range d.Each {
		hours += e.FullHours
		highest = math.Max(highest, e.Highest)
	}
	if peakW > 0 {
		view.Tiles = []tile{
			{"Other load at its highest", kw(highest * peakW), fmt.Sprintf("%s of the peak of %s", pct(highest), kw(peakW))},
			{"Energy of the other load", kwh(hours * peakW), "Over the " + daysWord(d.Days)},
		}
		if st.ConnectionLimitW > 0 {
			left := math.Max(st.ConnectionLimitW-highest*peakW, 0)
			view.Tiles = append(view.Tiles, tile{"Left for compute at that moment", kw(left), "Of " + st.Place.limit + ", " + kw(st.ConnectionLimitW)})
		}
	} else {
		view.Tiles = []tile{
			{"Other load at its highest", pct(highest), "Of its peak"},
			{"Energy of the other load", hoursOf(hours), "At its peak"},
		}
		view.Warning = _noPeakStored
	}
	view.Chart = newLoadChart(sn, peakW, st.ConnectionLimitW)
	if st.ConnectionLimitW > 0 && view.Chart.DrawY >= 0 {
		view.DrawLegend = st.Place.LimitName
	}
	view.Note = d.Note
	view.Source = sentence("Source: " + d.Source)
	view.SourceURL = d.SourceURL
}

// pct writes a fraction as a whole percentage.
func pct(v float64) string { return fmt.Sprintf("%.0f%%", v*100) }

// newLoadChart draws a recorded day of other load from midnight to
// midnight, or the days of a run of several with a line at each midnight.
// Each reading is drawn flat until the next one: nothing is worked out
// between two readings. peakW is the site's other load at its peak, zero
// with none stored: the chart is then in percent of the peak. limitW is
// the connection limit, drawn as a dashed line when it fits.
func newLoadChart(sn sun, peakW, limitW float64) sunChart {
	d := sn.day
	c := sunChart{TopLabel: "100%", MidLabel: "50%", DrawY: -1, Height: 300}
	if peakW > 0 {
		c.TopLabel, c.MidLabel = kw(peakW), kw(peakW/2)
	}
	y := func(share float64) float64 { return _chartH - share*_sunTop }
	if peakW > 0 && limitW > 0 && limitW <= peakW*_chartH/_sunTop {
		c.DrawY = round1(y(limitW / peakW))
	}
	n := len(sn.fractions)
	var b strings.Builder
	for i, v := range sn.fractions {
		x0, x1 := float64(i)/float64(n)*_chartW, float64(i+1)/float64(n)*_chartW
		if i == 0 {
			fmt.Fprintf(&b, "M0,%s", trim(y(v), 1))
		} else {
			fmt.Fprintf(&b, "L%s,%s", trim(x0, 1), trim(y(v), 1))
		}
		fmt.Fprintf(&b, "L%s,%s", trim(x1, 1), trim(y(v), 1))
	}
	if n == 0 {
		b.WriteString("M0,240L1000,240")
	}
	c.Line = b.String()
	c.Area = c.Line + "L1000,240L0,240Z"

	var highest float64
	for _, e := range d.Each {
		highest = math.Max(highest, e.Highest)
	}
	top := pct(highest) + " of its peak"
	if peakW > 0 {
		top = trim(highest*peakW/1000, 2) + " kilowatts"
	}
	drawn := ""
	if c.DrawY >= 0 {
		drawn = fmt.Sprintf(" A dashed line marks the limit of %s kilowatts.", trim(limitW/1000, 2))
	}
	if d.Days > 1 {
		for n := 1; n < d.Days; n++ {
			c.Midnights = append(c.Midnights, round1(float64(n)/float64(d.Days)*_chartW))
		}
		c.Axis = []axisLabel{{Text: d.Date.Format("Mon")}}
		for i, x := range c.Midnights {
			c.Axis = append(c.Axis, axisLabel{Text: d.Date.AddDate(0, 0, i+1).Format("Mon"), At: round1(x / 10)})
		}
		c.Description = fmt.Sprintf("The other load over the %s days, as recorded, one reading every %s. Its highest is %s.%s",
			word(d.Days), every(d.StepSeconds), top, drawn)
		return c
	}
	c.Spread = true
	for _, text := range []string{"00:00", "06:00", "12:00", "18:00", "24:00"} {
		c.Axis = append(c.Axis, axisLabel{Text: text})
	}
	c.Description = fmt.Sprintf("The other load over the day, as recorded, one reading every %s. Its highest is %s.%s", every(d.StepSeconds), top, drawn)
	return c
}
