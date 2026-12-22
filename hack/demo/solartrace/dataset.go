// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// _maxRunDays is the most days a run cut from a recording has: the trace
// file then holds one day more, the most a trace file takes.
const _maxRunDays = 31

// dataset is the whole days of one source, ready to be listed, searched
// for runs of several days and written as a trace file.
type dataset struct {
	// file is what a trace file's name starts with, such as "aemo-solar",
	// and kind its "# kind" line and the end of its name.
	file, kind string
	// source, sourceURL, region, place and clock go into the trace file's
	// "#" lines. lines is more "#" lines, written as they are.
	source, sourceURL, region, place, clock string
	// caption is what was measured and where, in ten words or fewer, and
	// licence the licence of the source: the console's line under the
	// source.
	caption, licence string
	lines            []string
	// stepSeconds is the time between two rows of a trace file.
	stepSeconds int
	// peakMW is the output the fractions are of, in megawatts.
	peakMW float64
	days   []wholeDay
}

// wholeDay is one day of a recording at the step of its trace files.
type wholeDay struct {
	date string
	// fractions has one value per step from midnight, each from 0 to 1.
	fractions []float64
	// fullHours is the day's energy, as hours at full output.
	fullHours float64
	// unfit says why the day cannot be part of a run, such as a stretch
	// at zero in daylight. Empty for a day that can.
	unfit string
	// note is something to say about the day, such as "snow on the
	// modules". list and convert print it, and the trace file of a run
	// with the day carries it in its "# note" line. detail is more that
	// is only printed with it, such as the mark the recording gives.
	note, detail string
	// caveat is a sentence the trace file of a run from this day adds to
	// its "# source" line. Empty for most days.
	caveat string
	// joined is true when the next day of the list follows this one with
	// nothing missing between them.
	joined bool
}

// window is a run of days+1 whole days that follow one another.
type window struct {
	// first is the index of the run's first day.
	first int
	// mean is the mean full hours of its days and lowest the least of
	// them.
	mean, lowest float64
}

// windows returns every run of days+1 whole days of the recording that
// follow one another with nothing missing and are all fit, in the order of
// their start dates. With a month, "01" to "12", every day of the run must
// be in that month, of any year.
func (r *dataset) windows(days int, month string) []window {
	var out []window
	for i := 0; i+days < len(r.days); i++ {
		w := window{first: i, lowest: r.days[i].fullHours}
		ok := true
		for j := i; j <= i+days && ok; j++ {
			d := r.days[j]
			ok = d.unfit == "" && (j == i+days || d.joined) && (month == "" || d.date[5:7] == month)
			w.mean += d.fullHours / float64(days+1)
			w.lowest = min(w.lowest, d.fullHours)
		}
		if ok {
			out = append(out, w)
		}
	}
	return out
}

// picks returns the typical run, whose mean is nearest the median of all
// the runs' means, and the dullest, whose mean is the lowest. Of two runs
// alike the earlier is taken.
func picks(ws []window) (typical, dullest window) {
	means := make([]float64, len(ws))
	for i, w := range ws {
		means[i] = w.mean
	}
	sort.Float64s(means)
	median := means[len(means)/2]
	if len(means)%2 == 0 {
		median = (means[len(means)/2-1] + means[len(means)/2]) / 2
	}
	typical, dullest = ws[0], ws[0]
	for _, w := range ws[1:] {
		// Means that differ by less than rounding are alike.
		const alike = 1e-9
		if abs(w.mean-median) < abs(typical.mean-median)-alike {
			typical = w
		}
		if w.mean < dullest.mean-alike {
			dullest = w
		}
	}
	return typical, dullest
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// checkRunDays checks the -days of a run.
func checkRunDays(days int) error {
	if days < 1 || days > _maxRunDays {
		return fmt.Errorf("-days %d: want a number from 1 to %d", days, _maxRunDays)
	}
	return nil
}

// checkMonth checks a -month.
func checkMonth(month string) error {
	if n, err := strconv.Atoi(month); month != "" && (err != nil || len(month) != 2 || n < 1 || n > 12) {
		return fmt.Errorf("-month %q: want a month from 01 to 12", month)
	}
	return nil
}

// listDays prints one line per whole day of a recording.
func listDays(out io.Writer, r *dataset, month string) error {
	w := bufio.NewWriter(out)
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
	p("%s: %d whole days, clock %s, one row every %d seconds; peak %.6g MW\n", r.place, len(r.days), r.clock, r.stepSeconds, r.peakMW)
	p("%-10s  %-10s  %s\n", "date", "full_hours", "notes")
	for _, d := range r.days {
		if month != "" && d.date[5:7] != month {
			continue
		}
		var notes []string
		for _, n := range []string{d.unfit, d.said()} {
			if n != "" {
				notes = append(notes, n)
			}
		}
		p("%-10s  %10.2f  %s\n", d.date, d.fullHours, strings.Join(notes, "; "))
	}
	return w.Flush()
}

// listWindows prints every run of days+1 whole days, and names the typical
// and the dullest.
func listWindows(out io.Writer, r *dataset, days int, month string) error {
	ws := r.windows(days, month)
	if len(ws) == 0 {
		return fmt.Errorf("the recording has no %d whole days in a row that are fit for a run of %d days", days+1, days)
	}
	w := bufio.NewWriter(out)
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
	p("runs of %d days: %d whole days in a row, each fit for a run\n", days, days+1)
	p("%-10s  %-15s  %s\n", "start", "mean_full_hours", "lowest_day")
	for _, win := range ws {
		p("%-10s  %15.2f  %10.2f\n", r.days[win.first].date, win.mean, win.lowest)
	}
	typical, dullest := picks(ws)
	p("typical: %s (mean %.2f full hours, lowest day %.2f), the mean nearest the median of the %d runs\n",
		r.days[typical.first].date, typical.mean, typical.lowest, len(ws))
	p("dullest: %s (mean %.2f full hours, lowest day %.2f), the lowest mean\n",
		r.days[dullest.first].date, dullest.mean, dullest.lowest)
	return w.Flush()
}

// convertRun writes the trace file of a run of days days from date: days+1
// whole days of rows. name is the file's "# name" line.
func convertRun(out io.Writer, r *dataset, date string, days int, name, dir string) error {
	first := -1
	for i, d := range r.days {
		if d.date == date {
			first = i
		}
	}
	if first < 0 {
		return fmt.Errorf("the recording has no whole day %s; it runs from %s to %s", date, r.days[0].date, r.days[len(r.days)-1].date)
	}
	if first+days >= len(r.days) {
		return fmt.Errorf("the recording ends on %s: no %d whole days from %s", r.days[len(r.days)-1].date, days+1, date)
	}
	for j := first; j <= first+days; j++ {
		switch d := r.days[j]; {
		case d.unfit != "":
			return fmt.Errorf("%s is not fit for a run: %s", d.date, d.unfit)
		case j < first+days && !d.joined:
			return fmt.Errorf("the recording does not go on from %s to %s without a break", d.date, r.days[j+1].date)
		}
	}
	if name == "" {
		name = fmt.Sprintf("%d days from %s", days, date)
	}

	var b bytes.Buffer
	source := r.source
	if c := r.days[first].caveat; c != "" {
		source += ". " + c
	}
	fmt.Fprintf(&b, "# source: %s\n", source)
	if r.sourceURL != "" {
		fmt.Fprintf(&b, "# source_url: %s\n", r.sourceURL)
	}
	fmt.Fprintf(&b, "# caption: %s\n# licence: %s\n", r.caption, r.licence)
	fmt.Fprintf(&b, "# name: %s\n# region: %s\n# place: %s\n# kind: %s\n# days: %d\n", name, r.region, r.place, r.kind, days)
	if note := runNote(r.days[first : first+days+1]); note != "" {
		fmt.Fprintf(&b, "# note: %s\n", note)
	}
	for _, line := range r.lines {
		fmt.Fprintf(&b, "# %s\n", line)
	}
	fmt.Fprintf(&b, "# date: %s\n# clock: %s\n# step_seconds: %d\n# peak_mw: %s\nt_seconds,pv_fraction\n",
		date, r.clock, r.stepSeconds, peakText(r.peakMW))
	row := 0
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format, args...) }
	for _, d := range r.days[first : first+days+1] {
		for _, v := range d.fractions {
			fmt.Fprintf(&b, "%d,%.4f\n", row*r.stepSeconds, v)
			row++
		}
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%s-%d-days-%s.csv", r.file, date, days, r.kind))
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		return err
	}
	p("wrote %s: a run of %d days, %d days of rows\n", path, days, days+1)
	for _, d := range r.days[first : first+days+1] {
		note := ""
		if d.note != "" {
			note = "  " + d.said()
		}
		p("  %s  %5.2f full hours%s\n", d.date, d.fullHours, note)
	}
	return nil
}

// said is the day's note as list and convert print it: with its detail.
func (d wholeDay) said() string {
	if d.note == "" || d.detail == "" {
		return d.note
	}
	return d.note + " (" + d.detail + ")"
}

// runNote is the "# note" line of a trace file with these days: what the
// days' notes say and of which days, such as "snow on the modules on
// every day" or "snow on the modules on 7 and 9 December". Days with the
// same note are named together, and notes are separated by "; ". Empty
// when no day has a note.
func runNote(days []wholeDay) string {
	var notes []string
	dates := make(map[string][]string)
	for _, d := range days {
		if d.note == "" {
			continue
		}
		if _, ok := dates[d.note]; !ok {
			notes = append(notes, d.note)
		}
		dates[d.note] = append(dates[d.note], d.date)
	}
	var parts []string
	for _, note := range notes {
		when := "every day"
		if len(dates[note]) < len(days) || len(days) == 1 {
			when = datesText(dates[note])
		}
		parts = append(parts, note+" on "+when)
	}
	return strings.Join(parts, "; ")
}

// datesText writes dates given as YYYY-MM-DD the way a sentence names
// them: "7 December", "7 and 9 December", or "30 November and 1 December"
// when they are not of one month.
func datesText(dates []string) string {
	var days, full []string
	oneMonth := true
	for _, raw := range dates {
		t, err := time.Parse("2006-01-02", raw)
		if err != nil {
			return strings.Join(dates, ", ")
		}
		days = append(days, t.Format("2"))
		full = append(full, t.Format("2 January"))
		oneMonth = oneMonth && raw[:7] == dates[0][:7]
	}
	if !oneMonth {
		return andList(full)
	}
	return andList(days) + strings.TrimPrefix(full[0], days[0])
}

// andList joins words as a sentence lists them: "a", "a and b", "a, b
// and c".
func andList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// peakText writes a peak in megawatts: three decimals for a plant's, and
// six significant figures for a small system's, which three would round
// away.
func peakText(mw float64) string {
	if mw >= 1 {
		return fmt.Sprintf("%.3f", mw)
	}
	return strconv.FormatFloat(mw, 'g', 6, 64)
}

// nextDate reports whether b is the day after a, both as YYYY-MM-DD.
func nextDate(a, b string) bool {
	ta, errA := time.Parse("2006-01-02", a)
	tb, errB := time.Parse("2006-01-02", b)
	return errA == nil && errB == nil && ta.AddDate(0, 0, 1).Equal(tb)
}
