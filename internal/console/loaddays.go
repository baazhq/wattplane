// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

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
	_noPeakStored = "The site has no charger peak to scale a recorded day to."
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
	d.Caption, d.Licence = strings.TrimSpace(f["caption"]), strings.TrimSpace(f["licence"])
	if w, err := strconv.ParseFloat(f["peak_w"], 64); err == nil && w > 0 {
		d.PeakW = w
	}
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
		return a.shortName() < b.shortName()
	})
	// Then the days people brought, if the inventory manager answers.
	return append(out, s.savedDays(ctx, true)...), nil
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

// _otherUses are the uses of recorded load that are not chargers: an EV
// charging site does not list them.
var _otherUses = map[string]bool{"office building": true}

// shortName is a day's name without its article: "Busiest day" for "The
// busiest day".
func (d day) shortName() string {
	if d.saved() {
		// A file's name, as it was uploaded.
		return d.Name
	}
	return upperFirst(strings.TrimPrefix(strings.TrimPrefix(d.Name, "The "), "A "))
}

// stepWord says how often a source has a reading: "Hourly", "Every
// minute", "Every 4 s".
func stepWord(seconds int) string {
	switch {
	case seconds == 3600:
		return "Hourly"
	case seconds == 60:
		return "Every minute"
	case seconds%3600 == 0:
		return fmt.Sprintf("Every %d h", seconds/3600)
	case seconds%60 == 0:
		return fmt.Sprintf("Every %d min", seconds/60)
	}
	return fmt.Sprintf("Every %d s", seconds)
}

// caption is the one line about a day's source: what was measured and
// where, how often, and the licence. A day worked out from weather
// records says so first. A day a person uploaded says only that.
func (d day) caption() string {
	if d.saved() {
		return "Uploaded."
	}
	parts := []string{stepWord(d.StepSeconds)}
	if d.Caption != "" {
		parts = []string{d.Caption, stepWord(d.StepSeconds)}
	}
	switch {
	case d.weather():
		parts = append([]string{"Worked out from weather records, not recorded"}, parts...)
	case d.calculated():
		parts = append([]string{"Calculated for a clear sky, not recorded"}, parts...)
	}
	if d.Licence != "" {
		parts = append(parts, d.Licence)
	}
	return strings.Join(parts, ". ") + "."
}

// dates is a day's date, or the dates of a run of several days: "Tue 8
// Oct 2019", "3 to 9 Jun 2019", "28 Jun to 4 Jul 2019".
func (d day) dates() string {
	if d.Days <= 1 {
		return d.Date.Format("Mon 2 Jan 2006")
	}
	// A run of charger days plays whole days from midnight; a solar run
	// starts in the afternoon and ends on the day after its last.
	last := d.Date.AddDate(0, 0, d.Days-1)
	if !d.Load {
		last = d.lastDate()
	}
	switch {
	case last.Year() != d.Date.Year():
		return d.Date.Format("2 Jan 2006") + " to " + last.Format("2 Jan 2006")
	case last.Month() != d.Date.Month():
		return d.Date.Format("2 Jan") + " to " + last.Format("2 Jan 2006")
	}
	return d.Date.Format("2") + " to " + last.Format("2 Jan 2006")
}

// realSize is the line under a day's chart: where the day comes from,
// how much this site resizes it, and that nothing else is changed.
// shownW is the size the site shows the day at, its charger peak or,
// with solar set, its solar size.
func realSize(d day, shownW float64, solar bool) string {
	if d.PeakW <= 0 || shownW <= 0 {
		return ""
	}
	mine := d.ownFile()
	var first string
	switch {
	case mine && solar:
		first = fmt.Sprintf("Your file was saved at %s of solar.", power(d.PeakW))
	case mine:
		first = fmt.Sprintf("Your file was saved at a %s charger peak.", power(d.PeakW))
	case d.Kind == "recorded":
		first = fmt.Sprintf("The recorded site peaks at %s.", power(d.PeakW))
	default:
		first = fmt.Sprintf("The source's peak is %s.", power(d.PeakW))
	}
	if sameSize(d.PeakW, shownW) {
		if mine {
			return "Your file. Shown at its real size."
		}
		return strings.TrimSuffix(first, ".") + ", the same as this site. Shown at its real size."
	}
	second := fmt.Sprintf("This site's chargers peak at %s, ", power(shownW))
	if solar {
		second = fmt.Sprintf("This site has %s of solar, ", power(shownW))
	}
	times, word := d.PeakW/shownW, "smaller"
	if shownW > d.PeakW {
		times, word = shownW/d.PeakW, "larger"
	}
	switch {
	case times >= 99.5:
		second += "so the day is shown at that size."
	case times >= 9.95:
		second += fmt.Sprintf("so the day is shown %s times %s.", trim(times, 0), word)
	default:
		second += fmt.Sprintf("so the day is shown %s times %s.", trim(times, 1), word)
	}
	return first + " " + second + " Only the size is changed."
}

// sameSize says whether a day's own peak and the size a site shows it
// at are within 5% of each other.
func sameSize(recordedW, shownW float64) bool {
	return math.Max(recordedW, shownW) <= 1.05*math.Min(recordedW, shownW)
}

// shortSize is the real size in the last line of Results and of
// Compare.
func shortSize(d day, shownW float64) string {
	if sameSize(d.PeakW, shownW) {
		return fmt.Sprintf("Recorded peak %s, shown at its real size.", power(d.PeakW))
	}
	return fmt.Sprintf("Recorded peak %s, shown at %s.", power(d.PeakW), power(shownW))
}

// ownFile says whether d was saved from the person's own file.
func (d day) ownFile() bool {
	return d.Use == _savedUse || d.Region == _savedRegion
}

// power writes watts as kW, or as MW from 1,000 kW.
func power(w float64) string {
	if w >= 1e6 {
		return trim(w/1e6, 1) + " MW"
	}
	return kw(w)
}

// fillChooseLoad fills the left of the Replay page of an EV charging
// site: the toggle of charger sources, the chosen source's caption and
// its days. file is the day asked for and use the source asked for; with
// neither the first source's first day is chosen. It returns the chosen
// day, or false when the simulator has no day of charger load.
func fillChooseLoad(view *choosePage, days []day, use, file string) (day, bool) {
	var listed []day
	for _, d := range days {
		if !_otherUses[d.Use] {
			listed = append(listed, d)
		}
	}
	if len(listed) == 0 {
		return day{}, false
	}
	chosen := listed[0]
	for _, d := range listed {
		if d.Use == use {
			chosen = d
			break
		}
	}
	for _, d := range listed {
		if d.File == file {
			chosen = d
		}
	}
	seen := map[string]bool{}
	for _, d := range listed {
		if !seen[d.Use] {
			seen[d.Use] = true
			view.Sources = append(view.Sources, choice{
				Label: upperFirst(d.Use), Chosen: d.Use == chosen.Use,
				URL: "/replay?use=" + url.QueryEscape(d.Use) + "&speed=" + view.Speed,
			})
		}
		if d.Use != chosen.Use {
			continue
		}
		view.Days = append(view.Days, dayChoice{
			File: d.File, Name: d.shortName(), Line: d.dates(), Tag: plural(d.Days, "day", "days"), Chosen: d.File == chosen.File,
			URL: "/replay?day=" + url.QueryEscape(d.File) + "&speed=" + view.Speed,
		})
	}
	view.Caption, view.SourceURL = chosen.caption(), chosen.SourceURL
	view.File = chosen.File
	return chosen, true
}

// fillLoadShape fills the right of the Replay page of an EV charging
// site for a chosen day: its name and date, three figures, its chart and
// the data's real size.
func fillLoadShape(view *choosePage, st siteSettings, f fleet, sn sun) {
	d, peakW, limitW := sn.day, st.OtherLoadPeakW, st.ConnectionLimitW
	fullW := float64(f.FullDrawMW()) / 1000
	view.Shown = true
	view.Title, view.Date = d.shortName(), d.dates()
	view.Legend = []legendItem{{Name: "Chargers", Colour: _colourChargers}}
	if fullW > 0 {
		view.Legend = append(view.Legend, legendItem{Name: "GPUs at full power", Colour: _colourGPUs})
	}

	var hours, highest float64
	for _, e := range d.Each {
		hours += e.FullHours
		highest = math.Max(highest, e.Highest)
	}
	// The hours in which the chargers and the fleet at full power are
	// above the grid connection: worked out from the day's rows.
	over, known := 0.0, peakW > 0 && limitW > 0 && fullW > 0 && len(sn.fractions) > 0
	for _, v := range sn.fractions {
		if known && v*peakW+fullW > limitW+0.5 {
			over += float64(d.StepSeconds) / 3600
		}
	}
	overText := "–"
	if known {
		overText = trim(over, 1) + " h"
		if over > 0 {
			view.Legend = append(view.Legend, legendItem{Name: "Over the limit", Colour: _colourOver})
		}
	}
	if peakW > 0 {
		view.Tiles = []tile{
			{Label: "Highest charger load", Value: kw(highest * peakW)},
			{Label: "Charger energy", Value: kwh(hours * peakW)},
			{Label: "Over the limit at full power", Value: overText},
		}
	} else {
		view.Tiles = []tile{
			{Label: "Highest charger load", Value: pct(highest), Note: "Of the charger peak"},
			{Label: "Charger energy", Value: hoursOf(hours), Note: "At the charger peak"},
			{Label: "Over the limit at full power", Value: overText},
		}
		view.WarningTitle, view.Warning = "Nothing to scale the day to", _noPeakStored
	}
	view.Chart = newLoadChart(sn, peakW, limitW, fullW, st.Place.LimitName)
	view.Note = realSize(d, peakW, false)
}

// pct writes a fraction as a whole percentage.
func pct(v float64) string { return fmt.Sprintf("%.0f%%", v*100) }

// scale is a graph's one vertical scale: its top, and the round values
// its hairlines and labels stand at.
type scale struct {
	Top   float64
	Ticks []float64
}

// newScale is a scale that holds highest with a little room above it,
// with two to five round values on it.
func newScale(highest float64) scale {
	if highest <= 0 {
		highest = 1
	}
	step := math.Pow(10, math.Floor(math.Log10(highest)))
	for _, m := range []float64{0.2, 0.5, 1, 2, 5} {
		if n := highest / (step * m); n >= 2 && n < 5 {
			step *= m
			break
		}
	}
	sc := scale{Top: highest * 1.06}
	for v := step; v <= sc.Top*0.97; v += step {
		sc.Ticks = append(sc.Ticks, v)
	}
	return sc
}

// y is a value's height in the plot's 240 units.
func (sc scale) y(v float64) float64 { return _chartH * (1 - v/sc.Top) }

// labels are the scale's labels, written by text: "0" and each round
// value.
func (sc scale) labels(text func(float64) string) []axisLabel {
	out := []axisLabel{{Text: "0", At: 100}}
	for _, v := range sc.Ticks {
		out = append(out, axisLabel{Text: text(v), At: round1((1 - v/sc.Top) * 100)})
	}
	return out
}

// steps draws values as steps across the whole plot, each held until the
// next: nothing is worked out between two readings. back draws it from
// right to left, to close an area along it.
func steps(values []float64, y func(float64) float64, back bool) string {
	n := len(values)
	var b strings.Builder
	point := func(x, v float64) {
		cmd := "L"
		if b.Len() == 0 && !back {
			cmd = "M"
		}
		fmt.Fprintf(&b, "%s%s,%s", cmd, trim(x, 1), trim(y(v), 1))
	}
	for k := range values {
		i := k
		if back {
			i = n - 1 - k
		}
		x0, x1 := float64(i)/float64(n)*_chartW, float64(i+1)/float64(n)*_chartW
		if back {
			x0, x1 = x1, x0
		}
		point(x0, values[i])
		point(x1, values[i])
	}
	return b.String()
}

// newLoadChart draws a day of charger load from midnight to midnight, or
// the days of a run of several: the chargers, the servers and GPUs at
// full power on top of them as one line, the grid connection as a dashed
// line, and what is above it in red. peakW is the site's charger peak,
// zero with none stored: the chart is then in percent of the peak, with
// the chargers alone. limitW and fullW are zero with none.
func newLoadChart(sn sun, peakW, limitW, fullW float64, limitName string) (c sunChart) {
	d := sn.day
	c = sunChart{Height: 260}
	unit, text := peakW, func(v float64) string { return kw(v) }
	if peakW <= 0 {
		unit, limitW, fullW = 1, 0, 0
		text = pct
	}
	chargers := make([]float64, len(sn.fractions))
	total := make([]float64, len(sn.fractions))
	highest := limitW
	for i, v := range sn.fractions {
		chargers[i], total[i] = v*unit, v*unit+fullW
		highest = math.Max(highest, total[i])
	}
	if len(chargers) == 0 {
		highest = math.Max(highest, unit)
	}
	sc := newScale(highest)
	p := plot{Height: c.Height, YLabels: sc.labels(text)}
	if len(chargers) > 0 {
		line := steps(chargers, sc.y, false)
		p.Series = []plotSeries{{Colour: _colourChargers, Line: line, Area: line + "L1000,240L0,240Z"}}
		if fullW > 0 {
			top := steps(total, sc.y, false)
			p.Series = append(p.Series, plotSeries{Colour: _colourGPUs, Line: top, Area: top + steps(chargers, sc.y, true) + "Z"})
		}
	}
	if limitW > 0 {
		at := round1((1 - limitW/sc.Top) * 100)
		p.Limits = []plotLimit{{Y: round1(sc.y(limitW)), At: at, Label: limitName + " " + kw(limitW), Left: true}}
		// What is above the limit, hour by hour.
		var b strings.Builder
		n := len(total)
		for i, v := range total {
			if v <= limitW+0.5 {
				continue
			}
			x0, x1 := trim(float64(i)/float64(n)*_chartW, 1), trim(float64(i+1)/float64(n)*_chartW, 1)
			fmt.Fprintf(&b, "M%s,%s L%s,%s L%s,%s L%s,%s Z", x0, trim(sc.y(limitW), 1), x0, trim(sc.y(v), 1), x1, trim(sc.y(v), 1), x1, trim(sc.y(limitW), 1))
		}
		p.Over = b.String()
	}

	var top float64
	for _, e := range d.Each {
		top = math.Max(top, e.Highest)
	}
	drawn := ""
	if limitW > 0 {
		drawn = fmt.Sprintf(" A dashed line marks the %s of %s.", strings.ToLower(limitName), kw(limitW))
	}
	what := "Charger load"
	if fullW > 0 {
		what = "Charger load, and the servers and GPUs at full power on top of it,"
	}
	if d.Days > 1 {
		p.Axis = []axisLabel{{Text: d.Date.Format("Mon")}}
		for n := 1; n < d.Days; n++ {
			x := round1(float64(n) / float64(d.Days) * _chartW)
			c.Midnights = append(c.Midnights, x)
			p.Axis = append(p.Axis, axisLabel{Text: d.Date.AddDate(0, 0, n).Format("Mon"), At: round1(x / 10)})
		}
		p.Description = fmt.Sprintf("%s over the %s days, as recorded, one reading every %s. The chargers' highest is %s.%s",
			what, word(d.Days), every(d.StepSeconds), text(top*unit), drawn)
	} else {
		p.Spread = true
		for _, t := range []string{"00:00", "06:00", "12:00", "18:00", "24:00"} {
			p.Axis = append(p.Axis, axisLabel{Text: t})
		}
		p.Description = fmt.Sprintf("%s over the day, as recorded, one reading every %s. The chargers' highest is %s.%s",
			what, every(d.StepSeconds), text(top*unit), drawn)
	}
	c.Description, c.Axis, c.Spread, c.Plot = p.Description, p.Axis, p.Spread, p
	return c
}
