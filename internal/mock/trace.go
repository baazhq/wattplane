package mock

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// _secondsPerDay is the length of the day a trace covers.
const _secondsPerDay = 86400

// _traceHeader is the line between a trace's "#" lines and its rows.
const _traceHeader = "t_seconds,pv_fraction"

// Trace is one day of a solar array's output, read from a trace file.
//
// The file starts with lines "# key: value" that carry source, date, clock,
// step_seconds and peak_mw. Then comes the header line
// "t_seconds,pv_fraction" and one row per step. t_seconds counts from
// midnight of date on the trace's clock; pv_fraction is the array's output
// as a fraction of its rating, from 0 to 1.
type Trace struct {
	// Name is the name of the file the trace was read from, without its
	// directory. Empty for a trace that was not read from a file.
	Name string
	// Fields holds every "# key: value" line of the file, the five the
	// loader needs and any other.
	Fields map[string]string
	// Source says where the day is from.
	Source string
	// Date is the day, as YYYY-MM-DD.
	Date string
	// Clock is the trace's clock as an offset from UTC, such as "+10:00".
	Clock string
	// StepSeconds is the time between two rows.
	StepSeconds int
	// PeakMW is the output, in megawatts, that the fractions are of.
	PeakMW float64

	// midnight is the start of Date on the trace's clock.
	midnight time.Time
	// fractions has one value per step, from midnight.
	fractions []float64
}

// LoadTrace reads and checks a trace file. The rows must cover the day from
// midnight, one every step_seconds.
func LoadTrace(path string) (*Trace, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	t, err := ParseTrace(f, path)
	if err != nil {
		return nil, err
	}
	t.Name = filepath.Base(path)
	return t, nil
}

// ParseTrace reads and checks the content of a trace file. what names the
// content in errors: a path, or what the content is.
func ParseTrace(r io.Reader, what string) (*Trace, error) {
	path := what
	t := &Trace{}
	fields := make(map[string]string)
	sc := bufio.NewScanner(r)
	line := 0
	inRows := false
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		switch {
		case text == "":
			continue
		case !inRows && strings.HasPrefix(text, "#"):
			key, value, ok := strings.Cut(strings.TrimPrefix(text, "#"), ":")
			if !ok {
				return nil, fmt.Errorf("%s:%d: want \"# key: value\"", path, line)
			}
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		case !inRows:
			if text != _traceHeader {
				return nil, fmt.Errorf("%s:%d: want the header line %q", path, line, _traceHeader)
			}
			if err := t.setFields(fields); err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			inRows = true
		default:
			secs, frac, ok := strings.Cut(text, ",")
			at, errAt := strconv.Atoi(secs)
			v, errV := strconv.ParseFloat(frac, 64)
			switch {
			case !ok || errAt != nil || errV != nil:
				return nil, fmt.Errorf("%s:%d: want a row \"t_seconds,pv_fraction\"", path, line)
			case at != len(t.fractions)*t.StepSeconds:
				return nil, fmt.Errorf("%s:%d: t_seconds is %d, want %d: rows must run from midnight, one every %d seconds",
					path, line, at, len(t.fractions)*t.StepSeconds, t.StepSeconds)
			case math.IsNaN(v) || v < 0 || v > 1:
				return nil, fmt.Errorf("%s:%d: pv_fraction %s is not between 0 and 1", path, line, frac)
			}
			t.fractions = append(t.fractions, v)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !inRows {
		return nil, fmt.Errorf("%s: no header line %q", path, _traceHeader)
	}
	if got := len(t.fractions) * t.StepSeconds; got != _secondsPerDay {
		return nil, fmt.Errorf("%s: the rows cover %d seconds, want one day of %d", path, got, _secondsPerDay)
	}
	return t, nil
}

// setFields takes the trace's "#" lines.
func (t *Trace) setFields(fields map[string]string) error {
	for _, key := range []string{"source", "date", "clock", "step_seconds", "peak_mw"} {
		if fields[key] == "" {
			return fmt.Errorf("no \"# %s:\" line", key)
		}
	}
	t.Fields = fields
	t.Source, t.Date, t.Clock = fields["source"], fields["date"], fields["clock"]

	midnight, err := time.Parse("2006-01-02 -07:00", t.Date+" "+t.Clock)
	if err != nil {
		return fmt.Errorf("date %q and clock %q: want a date such as 2000-03-20 and an offset such as +10:00", t.Date, t.Clock)
	}
	t.midnight = midnight

	t.StepSeconds, err = strconv.Atoi(fields["step_seconds"])
	if err != nil || t.StepSeconds <= 0 || _secondsPerDay%t.StepSeconds != 0 {
		return fmt.Errorf("step_seconds %q: want a number of seconds that divides a day", fields["step_seconds"])
	}
	t.PeakMW, err = strconv.ParseFloat(fields["peak_mw"], 64)
	if err != nil || math.IsNaN(t.PeakMW) || t.PeakMW <= 0 {
		return fmt.Errorf("peak_mw %q: want a positive number", fields["peak_mw"])
	}
	return nil
}

// Midnight is the start of the trace's day, on the trace's clock.
func (t *Trace) Midnight() time.Time {
	return t.midnight
}

// MeanFraction is the mean pv_fraction from from to to, both in seconds
// since midnight. A time past the end of the day is read from the start of
// the trace again, so the same day repeats.
func (t *Trace) MeanFraction(from, to float64) float64 {
	if to <= from {
		return t.at(from)
	}
	step := float64(t.StepSeconds)
	var sum float64
	for cur := from; cur < to; {
		// The end of the row cur is in, or of the stretch asked for.
		next := math.Min((math.Floor(cur/step)+1)*step, to)
		sum += t.at(cur) * (next - cur)
		cur = next
	}
	return sum / (to - from)
}

// at is the fraction of the row that holds the time secs.
func (t *Trace) at(secs float64) float64 {
	i := int(math.Floor(secs/float64(t.StepSeconds))) % len(t.fractions)
	if i < 0 {
		i += len(t.fractions)
	}
	return t.fractions[i]
}

// Rows is the number of rows of the trace: one per step of its day.
func (t *Trace) Rows() int {
	return len(t.fractions)
}

// DayFacts is what a trace's day holds, worked out from its rows.
type DayFacts struct {
	// FullOutputHours is the day's output as hours at full output: the
	// sum of the fractions times the step.
	FullOutputHours float64
	// FirstOutput and LastOutput are the start of the first row with
	// output and the end of the last, in seconds since midnight. Both are
	// zero and HasOutput is false for a day with none.
	FirstOutput, LastOutput int
	HasOutput               bool
	// HighestFraction is the largest fraction of the day.
	HighestFraction float64
}

// Facts works the day's facts out.
func (t *Trace) Facts() DayFacts {
	var f DayFacts
	var sum float64
	for i, v := range t.fractions {
		sum += v
		f.HighestFraction = math.Max(f.HighestFraction, v)
		if v > 0 {
			if !f.HasOutput {
				f.FirstOutput, f.HasOutput = i*t.StepSeconds, true
			}
			f.LastOutput = (i + 1) * t.StepSeconds
		}
	}
	f.FullOutputHours = sum * float64(t.StepSeconds) / 3600
	return f
}

// Series is the day's fractions averaged into points equal parts, from
// midnight. points is from 1 to the number of rows.
func (t *Trace) Series(points int) ([]float64, error) {
	if points < 1 || points > len(t.fractions) {
		return nil, fmt.Errorf("points %d: must be from 1 to %d, the trace's number of rows", points, len(t.fractions))
	}
	out := make([]float64, points)
	part := float64(_secondsPerDay) / float64(points)
	for i := range out {
		out[i] = t.MeanFraction(float64(i)*part, float64(i+1)*part)
	}
	return out, nil
}
