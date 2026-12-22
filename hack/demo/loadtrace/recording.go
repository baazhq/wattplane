// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"
)

const (
	// The peak the fractions are of is this percentile of the whole
	// series, so that a few stray readings do not set it.
	_peakPercentile = 0.999
	// _weekDays is the length of the run of several days.
	_weekDays = 7
)

// recording is the whole days of one source, ready to be listed and
// written as trace files.
type recording struct {
	// file is what a trace file's name starts with, such as
	// "charging-station".
	file string
	// source, sourceURL, use, place and clock go into the trace file's
	// "#" lines. A day may carry a clock of its own.
	source, sourceURL, use, place string
	// note is said in every trace file's "# note" line. Empty for none.
	note string
	// caption is what was measured and where, in ten words or fewer, and
	// licence the licence of the source: the console's line under the
	// source.
	caption, licence string
	// stepSeconds is the source's own step: the time between two rows of
	// a trace file.
	stepSeconds int
	// peakW is the load the fractions are of, in watts.
	peakW float64
	// readings is how many readings of the source the peak is from.
	readings int
	days     []loadDay
}

// loadDay is one day of a recording at the source's step.
type loadDay struct {
	date string
	// clock is the offset from UTC of the day's times, such as "+02:00".
	clock string
	// watts has one value per step from midnight, as the source gives
	// them. Nil for an unfit day whose rows are not whole.
	watts []float64
	// unfit says why the day is never written, such as a gap in its
	// source. Empty for a day that can be.
	unfit string
	// joined is true when the next day of the list is the next day of the
	// calendar and follows with nothing missing between them.
	joined bool
}

// setPeak works out the recording's peak from every reading of its days,
// fit or not.
func (r *recording) setPeak() error {
	var all []float64
	for _, d := range r.days {
		all = append(all, d.watts...)
	}
	if len(all) == 0 {
		return errors.New("the source has no readings")
	}
	sort.Float64s(all)
	r.readings = len(all)
	r.peakW = all[int(_peakPercentile*float64(len(all)-1))]
	if r.peakW <= 0 {
		return errors.New("the source's peak is zero: nothing was drawn")
	}
	return nil
}

// fraction is a reading as a fraction of the peak: a reading above the
// peak is 1.
func (r *recording) fraction(watts float64) float64 {
	return min(max(watts/r.peakW, 0), 1)
}

// peakHours is the day's energy as hours at the peak, from the fractions
// a trace file of it holds.
func (r *recording) peakHours(d loadDay) float64 {
	var sum float64
	for _, w := range d.watts {
		sum += r.fraction(w)
	}
	return sum * float64(r.stepSeconds) / 3600
}

// weekday reports whether the day is a Monday to a Friday.
func (d loadDay) weekday() bool {
	wd := d.day().Weekday()
	return wd != time.Saturday && wd != time.Sunday
}

func (d loadDay) day() time.Time {
	t, _ := time.Parse("2006-01-02", d.date)
	return t
}

// typicalWeekday is the index of the fit weekday whose energy is the
// median of all fit weekdays' energy: of an even number, the lower of the
// two in the middle. Of days alike the earliest is taken.
func (r *recording) typicalWeekday() (int, error) {
	var idx []int
	for i, d := range r.days {
		if d.unfit == "" && d.weekday() {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return 0, errors.New("the source has no weekday fit to be written")
	}
	sort.SliceStable(idx, func(a, b int) bool { return r.peakHours(r.days[idx[a]]) < r.peakHours(r.days[idx[b]]) })
	return idx[(len(idx)-1)/2], nil
}

// busiestDay is the index of the fit day with the highest energy. Of days
// alike the earliest is taken.
func (r *recording) busiestDay() (int, error) {
	best := -1
	for i, d := range r.days {
		if d.unfit == "" && (best < 0 || r.peakHours(d) > r.peakHours(r.days[best])) {
			best = i
		}
	}
	if best < 0 {
		return 0, errors.New("the source has no day fit to be written")
	}
	return best, nil
}

// weeks returns the index of the Monday of every week of seven fit days
// that follow one another with nothing missing.
func (r *recording) weeks() []int {
	var out []int
	for i := 0; i+_weekDays <= len(r.days); i++ {
		if r.days[i].day().Weekday() != time.Monday {
			continue
		}
		ok := true
		for j := i; j < i+_weekDays && ok; j++ {
			d := r.days[j]
			// One clock for the whole file: a week the clocks change in
			// is not written.
			ok = d.unfit == "" && d.clock == r.days[i].clock && (j == i+_weekDays-1 || d.joined)
		}
		if ok {
			out = append(out, i)
		}
	}
	return out
}

// weekHours is the energy of the week from the day at index first.
func (r *recording) weekHours(first int) float64 {
	var sum float64
	for _, d := range r.days[first : first+_weekDays] {
		sum += r.peakHours(d)
	}
	return sum
}

// typicalWeek is the index of the Monday of the week whose energy is the
// median of all the weeks' energy: of an even number, the lower of the two
// in the middle. Of weeks alike the earliest is taken.
func (r *recording) typicalWeek() (int, error) {
	ws := r.weeks()
	if len(ws) == 0 {
		return 0, errors.New("the source has no week of seven fit days from a Monday")
	}
	sort.SliceStable(ws, func(a, b int) bool { return r.weekHours(ws[a]) < r.weekHours(ws[b]) })
	return ws[(len(ws)-1)/2], nil
}

// list prints one line per day and the three runs convert writes.
func (r *recording) list(out io.Writer) error {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format, args...) }
	fit := 0
	for _, d := range r.days {
		if d.unfit == "" {
			fit++
		}
	}
	p("%s: %d days from %s to %s, %d fit to be written; one reading every %s; peak %s W (the %.1fth percentile of %d readings)\n",
		r.use, len(r.days), r.days[0].date, r.days[len(r.days)-1].date, fit, stepText(r.stepSeconds), wattsText(r.peakW), _peakPercentile*100, r.readings)
	for _, d := range r.days {
		if d.unfit != "" {
			p("%s %s  unfit: %s\n", d.date, d.day().Weekday().String()[:3], d.unfit)
			continue
		}
		p("%s %s  %5.2f hours at the peak\n", d.date, d.day().Weekday().String()[:3], r.peakHours(d))
	}
	typical, err := r.typicalWeekday()
	if err != nil {
		return err
	}
	busiest, err := r.busiestDay()
	if err != nil {
		return err
	}
	p("typical weekday: %s, %.2f hours at the peak\n", r.days[typical].date, r.peakHours(r.days[typical]))
	p("busiest day: %s, %.2f hours at the peak\n", r.days[busiest].date, r.peakHours(r.days[busiest]))
	if week, err := r.typicalWeek(); err != nil {
		p("typical week: none: %v\n", err)
	} else {
		p("typical week: from %s, %.2f hours at the peak, of %d weeks\n", r.days[week].date, r.weekHours(week), len(r.weeks()))
	}
	return nil
}

// convert writes the three runs of the recording as trace files.
func (r *recording) convert(out io.Writer, dir string) error {
	typical, err := r.typicalWeekday()
	if err != nil {
		return err
	}
	busiest, err := r.busiestDay()
	if err != nil {
		return err
	}
	week, err := r.typicalWeek()
	if err != nil {
		return err
	}
	for _, run := range []struct {
		first, days int
		name, slug  string
	}{
		{typical, 1, "A typical weekday", "typical-weekday"},
		{busiest, 1, "The busiest day", "busiest-day"},
		{week, _weekDays, "A typical week", "typical-week"},
	} {
		path := filepath.Join(dir, fmt.Sprintf("load-%s-%s-%s.csv", r.file, r.days[run.first].date, run.slug))
		content, above := r.traceFile(run.first, run.days, run.name)
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return err
		}
		var hours float64
		for _, d := range r.days[run.first : run.first+run.days] {
			hours += r.peakHours(d)
		}
		_, _ = fmt.Fprintf(out, "wrote %s: %s, %d days of rows, %.2f hours at the peak, %d rows above the peak written as 1\n",
			path, run.name, run.days, hours, above)
	}
	return nil
}

// traceFile is the content of the trace file of days days from the day at
// index first, and how many of its rows are above the peak.
func (r *recording) traceFile(first, days int, name string) ([]byte, int) {
	run := r.days[first : first+days]
	rows, above := 0, 0
	for _, d := range run {
		for _, w := range d.watts {
			rows++
			if w > r.peakW {
				above++
			}
		}
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "# source: %s\n# source_url: %s\n# caption: %s\n# licence: %s\n# name: %s\n# use: %s\n# place: %s\n# kind: recorded\n", r.source, r.sourceURL, r.caption, r.licence, name, r.use, r.place)
	if days > 1 {
		fmt.Fprintf(&b, "# days: %d\n", days)
	}
	note := r.note
	if above > 0 {
		if note != "" {
			note += " "
		}
		note += fmt.Sprintf("%d of the %d readings are above the peak and written as 1.", above, rows)
	}
	if note != "" {
		fmt.Fprintf(&b, "# note: %s\n", note)
	}
	fmt.Fprintf(&b, "# date: %s\n# clock: %s\n# step_seconds: %d\n# peak_w: %s\nt_seconds,load_fraction\n",
		run[0].date, run[0].clock, r.stepSeconds, wattsText(r.peakW))
	row := 0
	for _, d := range run {
		for _, w := range d.watts {
			fmt.Fprintf(&b, "%d,%.4f\n", row*r.stepSeconds, r.fraction(w))
			row++
		}
	}
	return b.Bytes(), above
}

// wattsText writes a number of watts with no more decimals than it has.
func wattsText(w float64) string {
	return strconv.FormatFloat(math.Round(w*1000)/1000, 'f', -1, 64)
}

// stepText says a step in words, such as "minute" or "hour".
func stepText(seconds int) string {
	switch seconds {
	case 60:
		return "minute"
	case 3600:
		return "hour"
	}
	return fmt.Sprintf("%d seconds", seconds)
}
