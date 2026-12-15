package console

import (
	"fmt"
	"math"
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
	// FullHours is the day's output as hours at full output. First and
	// Last are the first and the last time with output, in seconds since
	// midnight; HasOutput is false for a day with none. Highest is the
	// day's highest fraction of the solar peak.
	FullHours   float64
	First, Last int
	HasOutput   bool
	Highest     float64
}

// newDay reads a trace of the simulator's list. It returns false for a
// trace the pages do not list: one that could not be read, or has no
// "# region" line.
func newDay(t simTrace) (day, bool, error) {
	if t.Error != "" || t.Facts == nil || t.Fields["region"] == "" {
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
	if t.Facts.FirstOutputSeconds != nil && t.Facts.LastOutputSeconds != nil {
		d.First, d.Last, d.HasOutput = *t.Facts.FirstOutputSeconds, *t.Facts.LastOutputSeconds, true
	}
	return d, true, nil
}

// calculated reports whether the day was calculated, not recorded.
func (d day) calculated() bool { return d.Kind == "calculated" }

// City is the first part of the day's place, such as "Helsinki" of
// "Helsinki, Finland".
func (d day) City() string {
	city, _, _ := strings.Cut(d.Place, ",")
	return strings.TrimSpace(city)
}

// Rows is the number of rows of the trace.
func (d day) Rows() int { return _daySeconds / d.StepSeconds }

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

// Night reports whether a time of day, in seconds since midnight, is
// outside the trace's hours with output.
func (d day) Night(secs int) bool {
	return !d.HasOutput || secs < d.First || secs >= d.Last
}

// secondsOfDay is a site time's time of day on the trace's clock, in
// seconds since midnight.
func (d day) secondsOfDay(site time.Time) int {
	t := site.In(d.Zone())
	return t.Hour()*3600 + t.Minute()*60 + t.Second()
}

// sun is a trace's day at the resolution of its rows.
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
	i := s.day.secondsOfDay(site) * len(s.fractions) / _daySeconds
	return s.fractions[min(i, len(s.fractions)-1)] * s.day.Scale(s.day.DayOf(site))
}

// Carries returns the first and the last time of the recorded day, in
// seconds since midnight, at which the sun gives at least share of the
// solar peak. ok is false for a day that never does.
func (s sun) Carries(share float64) (first, last int, ok bool) {
	step := _daySeconds / max(len(s.fractions), 1)
	for i, v := range s.fractions {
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

// Highest is the time of the recorded day's highest sun, in seconds since
// midnight: the first row with the largest share.
func (s sun) Highest() int {
	best := 0
	for i, v := range s.fractions {
		if v > s.fractions[best] {
			best = i
		}
	}
	return best * _daySeconds / max(len(s.fractions), 1)
}

// Mean is the sun's share of the solar peak averaged over a stretch of
// the recorded day, in seconds since midnight. A stretch past midnight
// reads the day again.
func (s sun) Mean(from, to float64) float64 {
	n := len(s.fractions)
	if n == 0 {
		return 0
	}
	step := float64(_daySeconds) / float64(n)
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
	return trim(w/1000, 2) + " kW"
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
