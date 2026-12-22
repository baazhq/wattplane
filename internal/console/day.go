// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	_daySeconds = 24 * 3600
	_quarter    = 15 * 60
	// _readyAhead is how long before the sun stops carrying the fleet's
	// full draw the batteries should hold the night's energy: the rule of
	// controller.ready_by.
	_readyAhead = 2 * 3600
	// _readyGap is the least the inventory manager takes between
	// controller.battery_until and controller.ready_by.
	_readyGap = 3600
	// _maxDays is the most days one run replays.
	_maxDays = 31
)

// day is one trace the Replay pages list: a day of sun, or a run of
// several days made from one.
type day struct {
	// File is the trace's file name: what the simulator knows it by.
	File string
	// Name, Region, Place and Kind are the trace's "# name", "# region",
	// "# place" and "# kind" lines.
	Name, Region, Place, Kind string
	Source                    string
	// Load is true for a recorded day of other load on a grid
	// connection, and Use its "# use" line: what the load is. Such a day
	// has no sun: its fractions are of the other load's peak, FullHours
	// is its energy as hours at that peak, and a recording of several
	// days holds as many days of rows as its run has.
	Load bool
	Use  string
	// SourceURL is the "# source_url" line: the page of the dataset the
	// trace was made from. Empty for a trace with none, or with one that
	// is no https address.
	SourceURL string
	// Caption is the "# caption" line: what was measured and where, in
	// ten words or fewer. Licence is the "# licence" line. PeakW is the
	// peak of the source the fractions are of, in watts: the "# peak_w"
	// line, or the "# peak_mw" line of a solar trace. Zero with none.
	Caption, Licence string
	PeakW            float64
	// Note is the "# note" line: something to know about the trace's
	// days that its rows do not say, such as "snow on the modules on
	// every day". Empty for most traces.
	Note string
	// Latitude is the "# latitude" line in degrees, north above zero, and
	// HasLatitude whether the trace has one. Tilt is the
	// "# panel_tilt_degrees" line as written.
	Latitude    float64
	HasLatitude bool
	Tilt        string
	// Date is the day's midnight on the trace's clock.
	Date        time.Time
	StepSeconds int
	// Days is how many site days a run of it replays. Scales is each
	// day's share of the recorded sun in percent; with none every day
	// plays as recorded.
	Days   int
	Scales []float64
	// Each is the facts of each day of rows the trace holds: one for a
	// trace of a single day, and Days + 1 for a recording of several
	// days, whose run plays each day's own rows.
	Each []dayFacts
	// FullHours is the day's output as hours at full output. First and
	// Last are the first and the last time with output, in seconds since
	// midnight; HasOutput is false for a day with none. Highest is the
	// day's highest fraction of the solar peak.
	FullHours   float64
	First, Last int
	HasOutput   bool
	Highest     float64
}

// dayFacts is what one day of a trace's rows holds.
type dayFacts struct {
	// FullHours is the day's output as hours at full output and Highest
	// its highest fraction of the solar peak.
	FullHours, Highest float64
	// First and Last are the first and the last time with output, in
	// seconds since that day's midnight; HasOutput is false for a day
	// with none.
	First, Last int
	HasOutput   bool
}

// newDayFacts reads a day's facts as the simulator gives them.
func newDayFacts(f simFacts) dayFacts {
	out := dayFacts{FullHours: f.FullOutputHours, Highest: f.HighestFraction}
	if f.FirstOutputSeconds != nil && f.LastOutputSeconds != nil {
		out.First, out.Last, out.HasOutput = *f.FirstOutputSeconds, *f.LastOutputSeconds, true
	}
	return out
}

// newDay reads a trace of the simulator's list. It returns false for a
// trace the pages do not list: one that could not be read, or has no
// "# region" line.
func newDay(t simTrace) (day, bool, error) {
	if t.Error != "" || t.Facts == nil || t.Load || t.Fields["region"] == "" {
		return day{}, false, nil
	}
	f := t.Fields
	d := day{
		File: t.Name, Name: f["name"], Region: f["region"], Place: f["place"], Kind: f["kind"], Source: f["source"],
		Days: 1, FullHours: t.Facts.FullOutputHours, Highest: t.Facts.HighestFraction,
	}
	if d.Name == "" {
		d.Name = t.Name
	}
	d.SourceURL = sourceURL(f["source_url"])
	d.Note = strings.TrimSpace(f["note"])
	d.Caption, d.Licence = strings.TrimSpace(f["caption"]), strings.TrimSpace(f["licence"])
	if mw, err := strconv.ParseFloat(f["peak_mw"], 64); err == nil && mw > 0 {
		d.PeakW = mw * 1e6
	}
	if raw := f["latitude"]; raw != "" {
		lat, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(lat >= -90 && lat <= 90) {
			return day{}, false, fmt.Errorf("trace %s: \"# latitude: %s\": want degrees from -90 to 90", t.Name, raw)
		}
		d.Latitude, d.HasLatitude = lat, true
	}
	d.Tilt = f["panel_tilt_degrees"]
	var err error
	if d.Date, err = time.Parse("2006-01-02 -07:00", f["date"]+" "+f["clock"]); err != nil {
		return day{}, false, fmt.Errorf("trace %s: date %q and clock %q", t.Name, f["date"], f["clock"])
	}
	if d.StepSeconds, err = strconv.Atoi(f["step_seconds"]); err != nil || d.StepSeconds <= 0 || _daySeconds%d.StepSeconds != 0 {
		return day{}, false, fmt.Errorf("trace %s: step_seconds %q", t.Name, f["step_seconds"])
	}
	if raw := f["days"]; raw != "" {
		if d.Days, err = strconv.Atoi(raw); err != nil || d.Days < 1 || d.Days > _maxDays {
			return day{}, false, fmt.Errorf("trace %s: \"# days: %s\": want a number from 1 to %d", t.Name, raw, _maxDays)
		}
	}
	if raw := f["day_scale_pct"]; raw != "" {
		for _, part := range strings.Split(raw, ",") {
			pct, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
			if err != nil || !(pct >= 0 && pct <= 100) {
				return day{}, false, fmt.Errorf("trace %s: \"# day_scale_pct: %s\": want numbers from 0 to 100", t.Name, raw)
			}
			d.Scales = append(d.Scales, pct)
		}
	}
	first := newDayFacts(*t.Facts)
	d.First, d.Last, d.HasOutput = first.First, first.Last, first.HasOutput
	d.Each = []dayFacts{first}
	if len(t.Days) > 1 {
		// A recording of several days: a run of N days has N + 1 days of
		// rows, and is not scaled.
		if len(t.Days) != d.Days+1 || len(d.Scales) > 0 {
			return day{}, false, fmt.Errorf("trace %s: %d days of rows: want \"# days: %d\" and no \"# day_scale_pct\"", t.Name, len(t.Days), len(t.Days)-1)
		}
		d.Each = d.Each[:0]
		for _, f := range t.Days {
			d.Each = append(d.Each, newDayFacts(f))
		}
	}
	return d, true, nil
}

// recorded reports whether the trace holds the rows of every day of its
// run, rather than one day that a run repeats.
func (d day) recorded() bool { return len(d.Each) > 1 }

// of is the facts of the n-th day of a run, from 1: that day's own rows
// for a recording of several days, and the trace's one day for any other.
// Days outside the trace use its nearest day.
func (d day) of(n int) dayFacts {
	if len(d.Each) == 0 {
		return dayFacts{FullHours: d.FullHours, Highest: d.Highest, First: d.First, Last: d.Last, HasOutput: d.HasOutput}
	}
	return d.Each[min(max(n, 1), len(d.Each))-1]
}

// peak is the highest share of the solar peak the sun gives on the n-th
// day of a run, with that day's scale.
func (d day) peak(n int) float64 { return d.of(n).Highest * d.Scale(n) }

// lastDate is the date a run of the trace ends on: Days after its first.
func (d day) lastDate() time.Time { return d.Date.AddDate(0, 0, d.Days) }

// sourceURL returns a "# source_url" line if it is a plain https address,
// and nothing otherwise: the pages link to it.
func sourceURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

// The order of the kinds of data in a region's list: measured data
// first, then output worked out from weather records, then the rest.
func (d day) kindRank() int {
	switch d.Kind {
	case "recorded":
		return 0
	case "weather":
		return 1
	}
	return 2
}

// weather reports whether the day's output was worked out from weather
// records for its dates: real weather, calculated power.
func (d day) weather() bool { return d.Kind == "weather" }

// calculated reports whether the day was calculated, not recorded.
func (d day) calculated() bool { return d.Kind == "calculated" }

// City is the first part of the day's place, such as "Helsinki" of
// "Helsinki, Finland".
func (d day) City() string {
	city, _, _ := strings.Cut(d.Place, ",")
	return strings.TrimSpace(city)
}

// Rows is the number of rows of the trace, over all its days.
func (d day) Rows() int { return max(len(d.Each), 1) * _daySeconds / d.StepSeconds }

// Zone is the trace's clock.
func (d day) Zone() *time.Location { return d.Date.Location() }

// Scale is the share of the recorded sun on the n-th day of a run, from
// 1, as a fraction. Days past the end of the list use the last number.
func (d day) Scale(n int) float64 {
	if len(d.Scales) == 0 {
		return 1
	}
	return d.Scales[min(max(n, 1), len(d.Scales))-1] / 100
}

// DayOf is the day of a run a site time falls in, from 1: day 1 is the
// trace's own date.
func (d day) DayOf(site time.Time) int {
	return int(math.Floor(site.Sub(d.Date).Hours()/24)) + 1
}

// Night reports whether a site time is outside the hours with output of
// the day of the run it falls in.
func (d day) Night(site time.Time) bool {
	if d.Load {
		// A day of other load has no sun, and so no night.
		return false
	}
	f, secs := d.of(d.DayOf(site)), d.secondsOfDay(site)
	return !f.HasOutput || secs < f.First || secs >= f.Last
}

// nights returns the nights between two site times, each from one day's
// last output to the first output of the next day that has any, cut to
// the two times. A run whose days have no output has no nights to show.
func (d day) nights(from, to time.Time) [][2]time.Time {
	var out [][2]time.Time
	if d.Load {
		return out
	}
	for n := d.DayOf(from) - 1; ; n++ {
		midnight := d.Date.AddDate(0, 0, n-1)
		if !midnight.Before(to) {
			break
		}
		today := d.of(n)
		if !today.HasOutput {
			continue
		}
		start, end := midnight.Add(time.Duration(today.Last)*time.Second), to
		for m := n + 1; ; m++ {
			morning := d.Date.AddDate(0, 0, m-1)
			if !morning.Before(to) {
				break
			}
			if next := d.of(m); next.HasOutput {
				end = morning.Add(time.Duration(next.First) * time.Second)
				break
			}
		}
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		if end.After(start) {
			out = append(out, [2]time.Time{start, end})
		}
	}
	return out
}

// secondsOfDay is a site time's time of day on the trace's clock, in
// seconds since midnight.
func (d day) secondsOfDay(site time.Time) int {
	t := site.In(d.Zone())
	return t.Hour()*3600 + t.Minute()*60 + t.Second()
}

// sun is a trace's rows: its day, or each of the days of a recording of
// several, one after the other.
type sun struct {
	day       day
	fractions []float64
}

// At is the share of the solar peak the sun gives at a site time, with
// the scale of the run's day.
func (s sun) At(site time.Time) float64 {
	if len(s.fractions) == 0 {
		return 0
	}
	if s.day.recorded() {
		// Each day from its own rows; past the last, from the first again,
		// as the simulator plays it.
		n := len(s.fractions)
		i := int(math.Floor(site.Sub(s.day.Date).Seconds() / float64(s.day.StepSeconds)))
		return s.fractions[((i%n)+n)%n]
	}
	i := s.day.secondsOfDay(site) * len(s.fractions) / _daySeconds
	return s.fractions[min(i, len(s.fractions)-1)] * s.day.Scale(s.day.DayOf(site))
}

// first is the rows of the trace's first day: the day the settings of a
// run are worked out from.
func (s sun) first() []float64 {
	return s.fractions[:len(s.fractions)/max(len(s.day.Each), 1)]
}

// Carries returns the first and the last time of the trace's first day, in
// seconds since midnight, at which the sun gives at least share of the
// solar peak. ok is false for a day that never does.
func (s sun) Carries(share float64) (first, last int, ok bool) {
	rows := s.first()
	step := _daySeconds / max(len(rows), 1)
	for i, v := range rows {
		if v < share {
			continue
		}
		if !ok {
			first, ok = i*step, true
		}
		last = i * step
	}
	return first, last, ok
}

// Highest is the time of the highest sun of the trace's first day, in
// seconds since midnight: the first row with the largest share.
func (s sun) Highest() int {
	rows := s.first()
	best := 0
	for i, v := range rows {
		if v > rows[best] {
			best = i
		}
	}
	return best * _daySeconds / max(len(rows), 1)
}

// Mean is the sun's share of the solar peak averaged over a stretch of
// the trace, in seconds since midnight of its first day. A stretch past
// the end of the trace reads it from the start again: the same day for a
// trace of one day, and the next day's own rows for a recording of
// several.
func (s sun) Mean(from, to float64) float64 {
	n := len(s.fractions)
	if n == 0 {
		return 0
	}
	step := float64(max(len(s.day.Each), 1)*_daySeconds) / float64(n)
	lo, hi := int(math.Floor(from/step)), int(math.Ceil(to/step))
	if hi <= lo {
		hi = lo + 1
	}
	var sum float64
	for i := lo; i < hi; i++ {
		sum += s.fractions[((i%n)+n)%n]
	}
	return sum / float64(hi-lo)
}

// batteryUntil is the value of controller.battery_until for a day whose
// sun first reaches the fleet's full draw at first: the quarter hour
// after it. ok is false when that is past the end of the day.
func batteryUntil(first int) (string, int, bool) {
	at := (first + _quarter - 1) / _quarter * _quarter
	if at >= _daySeconds {
		return "", 0, false
	}
	return clock(at), at, true
}

// readyBy is the value of controller.ready_by for a day whose sun last
// carries the fleet's full draw at last: two hours before it, rounded
// down to a quarter hour. ok is false when that is not at least an hour
// after until, the time of controller.battery_until.
func readyBy(last, until int) (string, bool) {
	at := (last - _readyAhead) / _quarter * _quarter
	if last < _readyAhead || at < until+_readyGap {
		return "", false
	}
	return clock(at), true
}

// clock writes seconds since midnight as HH:MM.
func clock(secs int) string {
	return fmt.Sprintf("%02d:%02d", secs/3600, secs%3600/60)
}

// kw writes watts the way the pages show power, such as "3.3 kW",
// "1.36 kW" or "10 kW".
func kw(w float64) string {
	return trim(w/1000, 1) + " kW"
}

// trim writes v with up to decimals decimals and no trailing zeros.
func trim(v float64, decimals int) string {
	s := strconv.FormatFloat(v, 'f', decimals, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		return "0"
	}
	return s
}

// _numberWords are the numbers the pages write as words.
var _numberWords = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve"}

// word writes a small number as a word, and any other as digits.
func word(n int) string {
	if n >= 0 && n < len(_numberWords) {
		return _numberWords[n]
	}
	return strconv.Itoa(n)
}

// list joins words as "a", "a and b" or "a, b and c".
func list(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}
