// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// _secondsPerDay is the length of one day of a trace.
const _secondsPerDay = 86400

// _maxTraceDays is the most whole days of rows a trace file holds: a run of
// 31 days and the day it ends in.
const _maxTraceDays = 32

// _traceHeader is the line between a solar trace's "#" lines and its rows,
// and _loadHeader the same line of a trace of other load.
const (
	_traceHeader = "t_seconds,pv_fraction"
	_loadHeader  = "t_seconds,load_fraction"
)

// Trace is one day of a solar array's output, or several whole days in a
// row, read from a trace file.
//
// The file starts with lines "# key: value" that carry source, date, clock,
// step_seconds and peak_mw. Then comes the header line
// "t_seconds,pv_fraction" and one row per step. t_seconds counts from
// midnight of date on the trace's clock; pv_fraction is the array's output
// as a fraction of its rating, from 0 to 1.
//
// The rows cover K whole days, K from 1 to 32. A file of one day may carry
// "# day_scale_pct", which a run of several days scales that day by. A file
// of several days is a recording of those days: it carries "# days: N", the
// length of the run it is for, and holds N + 1 days of rows, since a run
// starts in the afternoon of day 1 and ends in the afternoon of day N + 1.
// It cannot also be scaled.
//
// A second kind of file is a recorded day of the other load on a grid
// connection, or several whole days in a row. Its header line is
// "t_seconds,load_fraction", and load_fraction is the load as a fraction of
// its peak, from 0 to 1. Its "#" lines carry peak_w, the peak of the source
// in watts, in place of peak_mw, and use, what the load is, such as
// "apartment charging". step_seconds is the source's own step: an hourly
// source has 24 rows a day, and each value holds until the next row. A file
// of several days carries "# days: N" and holds N days of rows.
type Trace struct {
	// Name is the name of the file the trace was read from, without its
	// directory. Empty for a trace that was not read from a file.
	Name string
	// Fields holds every "# key: value" line of the file, the five the
	// loader needs and any other.
	Fields map[string]string
	// Source says where the day is from.
	Source string
	// Date is the day, or the first of the days, as YYYY-MM-DD.
	Date string
	// Clock is the trace's clock as an offset from UTC, such as "+10:00".
	Clock string
	// StepSeconds is the time between two rows.
	StepSeconds int
	// PeakMW is the output, in megawatts, that the fractions are of.
	// Zero for a trace of other load.
	PeakMW float64

	// Load is true for a day of the other load on a grid connection: the
	// fractions are then of that load's peak, not of a solar array's
	// rating.
	Load bool
	// PeakW is the load, in watts, that the fractions of a trace of other
	// load are of: the peak of its source. A replay does not use it: it
	// scales the fractions to the site's own other load peak.
	PeakW float64
	// Use is what the other load is, such as "apartment charging".
	Use string

	// midnight is the start of Date on the trace's clock.
	midnight time.Time
	// fractions has one value per step, from midnight of Date, for every
	// day of the trace.
	fractions []float64
}

// LoadTrace reads and checks a trace file. The rows must cover whole days
// from midnight, one every step_seconds.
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
			switch text {
			case _traceHeader:
			case _loadHeader:
				t.Load = true
			default:
				return nil, fmt.Errorf("%s:%d: want the header line %q, or %q for a day of other load", path, line, _traceHeader, _loadHeader)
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
				return nil, fmt.Errorf("%s:%d: want a row %q", path, line, t.header())
			case at != len(t.fractions)*t.StepSeconds:
				return nil, fmt.Errorf("%s:%d: t_seconds is %d, want %d: rows must run from midnight, one every %d seconds",
					path, line, at, len(t.fractions)*t.StepSeconds, t.StepSeconds)
			case math.IsNaN(v) || v < 0 || v > 1:
				return nil, fmt.Errorf("%s:%d: %s %s is not between 0 and 1", path, line, t.column(), frac)
			}
			t.fractions = append(t.fractions, v)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !inRows {
		return nil, fmt.Errorf("%s: no header line %q, or %q for a day of other load", path, _traceHeader, _loadHeader)
	}
	if err := t.checkDays(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// checkDays checks that the rows cover whole days, and that a trace of
// several days says how long its run is and is not scaled.
func (t *Trace) checkDays() error {
	got := len(t.fractions) * t.StepSeconds
	if got == 0 || got%_secondsPerDay != 0 || got/_secondsPerDay > _maxTraceDays {
		return fmt.Errorf("the rows cover %d seconds, want whole days of %d seconds each, from 1 to %d days", got, _secondsPerDay, _maxTraceDays)
	}
	k := got / _secondsPerDay
	if t.Load {
		// A recording of other load is played from its first midnight to
		// its last: N days of rows for a run of N days.
		raw := t.Fields["days"]
		if n, err := strconv.Atoi(raw); (k > 1 || raw != "") && (err != nil || n != k) {
			return fmt.Errorf("the rows cover %d days of other load, so \"# days\" must be %d, and is %q", k, k, raw)
		}
		return nil
	}
	if k == 1 {
		return nil
	}
	if t.Fields["day_scale_pct"] != "" {
		return fmt.Errorf("the rows cover %d days and the file has \"# day_scale_pct\": a recording of several days cannot also be scaled", k)
	}
	raw := t.Fields["days"]
	if n, err := strconv.Atoi(raw); err != nil || n != k-1 {
		return fmt.Errorf("the rows cover %d days, so the file must have \"# days: %d\", and has %q: a run of N days needs N + 1 days of rows", k, k-1, raw)
	}
	return nil
}

// setFields takes the trace's "#" lines.
func (t *Trace) setFields(fields map[string]string) error {
	keys := []string{"source", "date", "clock", "step_seconds", "peak_mw"}
	if t.Load {
		keys = []string{"source", "use", "date", "clock", "step_seconds", "peak_w"}
		if fields["day_scale_pct"] != "" {
			return errors.New("a day of other load cannot have \"# day_scale_pct\": it is played as recorded")
		}
	}
	for _, key := range keys {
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
	if t.Load {
		t.Use = fields["use"]
		t.PeakW, err = strconv.ParseFloat(fields["peak_w"], 64)
		if err != nil || math.IsNaN(t.PeakW) || math.IsInf(t.PeakW, 0) || t.PeakW <= 0 {
			return fmt.Errorf("peak_w %q: want a positive number", fields["peak_w"])
		}
		return nil
	}
	t.PeakMW, err = strconv.ParseFloat(fields["peak_mw"], 64)
	if err != nil || math.IsNaN(t.PeakMW) || t.PeakMW <= 0 {
		return fmt.Errorf("peak_mw %q: want a positive number", fields["peak_mw"])
	}
	return nil
}

// header is the header line of the trace's kind of file, and column the
// name of its second column.
func (t *Trace) header() string {
	if t.Load {
		return _loadHeader
	}
	return _traceHeader
}

func (t *Trace) column() string {
	_, name, _ := strings.Cut(t.header(), ",")
	return name
}

// Midnight is the start of the trace's first day, on the trace's clock.
func (t *Trace) Midnight() time.Time {
	return t.midnight
}

// Days is the number of whole days the trace's rows cover.
func (t *Trace) Days() int {
	return len(t.fractions) * t.StepSeconds / _secondsPerDay
}

// MeanFraction is the mean pv_fraction from from to to, both in seconds
// since midnight of the trace's first day. Each day is read from its own
// rows. A time past the end of the trace is read from its start again, so
// a trace of one day repeats that day.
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

// Rows is the number of rows of the trace: one per step of each of its
// days.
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

// Facts works out the facts of the trace's first day: the only day of most
// traces.
func (t *Trace) Facts() DayFacts {
	return t.FactsOf(1)
}

// FactsOf works out the facts of one day of the trace, from 1 to Days.
// Its times are in seconds since that day's midnight.
func (t *Trace) FactsOf(day int) DayFacts {
	var f DayFacts
	if day < 1 || day > t.Days() {
		return f
	}
	perDay := _secondsPerDay / t.StepSeconds
	var sum float64
	for i, v := range t.fractions[(day-1)*perDay : day*perDay] {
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

// Series is the fractions of all the trace's days averaged into points
// equal parts, from midnight of the first day. points is from 1 to the
// number of rows.
func (t *Trace) Series(points int) ([]float64, error) {
	if points < 1 || points > len(t.fractions) {
		return nil, fmt.Errorf("points %d: must be from 1 to %d, the trace's number of rows", points, len(t.fractions))
	}
	out := make([]float64, points)
	part := float64(t.Days()*_secondsPerDay) / float64(points)
	for i := range out {
		out[i] = t.MeanFraction(float64(i)*part, float64(i+1)*part)
	}
	return out, nil
}

// _noOtherLoadSource is the source a day with nothing else on the
// connection names: it is no recording.
const _noOtherLoadSource = "nothing else on the connection: the other load is 0 W all day"

// NoOtherLoad is the day a grid replay plays when it is given no trace: a
// day on which nothing else draws on the connection, so the other load is
// 0 W from midnight to midnight and the connection limit is all there is.
// It is not a recording and holds no made-up curve: its one value is zero.
// date is the day, as YYYY-MM-DD, and the clock is UTC.
func NoOtherLoad(date string) (*Trace, error) {
	midnight, err := time.Parse("2006-01-02 -07:00", date+" +00:00")
	if err != nil {
		return nil, fmt.Errorf("date %q: want a date such as 2000-03-20", date)
	}
	return &Trace{
		Fields:      map[string]string{"source": _noOtherLoadSource, "date": date, "clock": "+00:00", "step_seconds": strconv.Itoa(_secondsPerDay)},
		Source:      _noOtherLoadSource,
		Date:        date,
		Clock:       "+00:00",
		StepSeconds: _secondsPerDay,
		Load:        true,
		midnight:    midnight,
		fractions:   []float64{0},
	}, nil
}
