// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/mock"
)

// flatDay is a day at zero until 06:00, at level until 18:00 and at zero
// after.
func flatDay(level float64) []float64 {
	f := make([]float64, _perDay)
	for i := 6 * 900; i < 18*900; i++ {
		f[i] = level
	}
	return f
}

// set puts level on the steps from one clock time to another.
func set(f []float64, from, to string, level float64) {
	step := func(clock string) int {
		at, err := time.Parse("15:04", clock)
		if err != nil {
			panic(err)
		}
		return (at.Hour()*3600 + at.Minute()*60) / _stepSeconds
	}
	for i := step(from); i < step(to); i++ {
		f[i] = level
	}
}

func TestMeasureADay(t *testing.T) {
	tests := []struct {
		name     string
		change   func(f []float64)
		dips     int
		flatZero bool
		hours    float64
	}{
		{name: "a clear day", change: func([]float64) {}, hours: 9.6},
		// Down by half the peak for ten minutes, twice.
		{name: "two dips", dips: 2, hours: 9.6 - 2*0.5/6, change: func(f []float64) {
			set(f, "10:00", "10:10", 0.3)
			set(f, "13:00", "13:10", 0.3)
		}},
		// A fall of 20% of the peak is not a dip.
		{name: "a shallow fall", hours: 9.6 - 0.2/6, change: func(f []float64) { set(f, "10:00", "10:10", 0.6) }},
		// Down for an hour: not back within 30 minutes.
		{name: "a fall that stays", hours: 9.6 - 0.5, change: func(f []float64) { set(f, "10:00", "11:00", 0.3) }},
		// Nine minutes at zero is a dip. Ten is a flat zero stretch too.
		{name: "nine minutes at zero", dips: 1, hours: 9.6 - 0.8*9/60, change: func(f []float64) { set(f, "10:00", "10:09", 0) }},
		{name: "ten minutes at zero", dips: 1, flatZero: true, hours: 9.6 - 0.8/6, change: func(f []float64) { set(f, "10:00", "10:10", 0) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := day{fractions: flatDay(0.8), fullAt: -1, fullUntil: -1}
			tt.change(d.fractions)
			d.measure()
			if d.dips != tt.dips || d.flatZero != tt.flatZero {
				t.Errorf("got %d dips, flat zero %v; want %d, %v", d.dips, d.flatZero, tt.dips, tt.flatZero)
			}
			if diff := d.fullHours - tt.hours; diff > 0.001 || diff < -0.001 {
				t.Errorf("got %.3f full hours, want %.3f", d.fullHours, tt.hours)
			}
			if got := clockTime(d.fullAt); got != "06:00:00" {
				t.Errorf("passes 33%% of the peak at %s, want 06:00:00", got)
			}
		})
	}
}

func TestReadyByIsTwoHoursBeforeTheSunStopsCarryingTheFleet(t *testing.T) {
	for clock, want := range map[string]string{"16:44:20": "14:30", "16:45:00": "14:45", "17:00:04": "15:00", "16:59:56": "14:45", "02:00:00": "00:00"} {
		at, err := time.Parse("15:04:05", clock)
		if err != nil {
			t.Fatal(err)
		}
		step := (at.Hour()*3600 + at.Minute()*60 + at.Second()) / _stepSeconds
		if got, ok := readyBy(step); !ok || got != want {
			t.Errorf("last at full draw at %s: ready_by %s, %v; want %s", clock, got, ok, want)
		}
	}
	if got, ok := readyBy(1799); ok {
		t.Errorf("last at full draw before 02:00: ready_by %s, want none", got)
	}

	// The last step at or above 33% of the peak, not the first step below.
	d := day{fractions: flatDay(0.8), fullAt: -1, fullUntil: -1}
	d.measure()
	last := -1
	for i, v := range d.fractions {
		if v >= _fullShare {
			last = i
		}
	}
	if d.fullUntil != last || last < 0 {
		t.Errorf("fullUntil = %d, want %d", d.fullUntil, last)
	}
}

func TestBatteryUntilIsRoundedUpToAQuarterHour(t *testing.T) {
	for clock, want := range map[string]string{"06:53:12": "07:00", "07:00:00": "07:00", "07:00:04": "07:15", "06:44:56": "06:45"} {
		at, err := time.Parse("15:04:05", clock)
		if err != nil {
			t.Fatal(err)
		}
		step := (at.Hour()*3600 + at.Minute()*60 + at.Second()) / _stepSeconds
		if got := batteryUntil(step); got != want {
			t.Errorf("%s: got %s, want %s", clock, got, want)
		}
	}
}

func TestPickTakesTheMostEnergyAmongDaysWithTwoDips(t *testing.T) {
	days := []day{
		{date: "2019-09-01", fullHours: 9, dips: 0},
		{date: "2019-09-02", fullHours: 8, dips: 2},
		{date: "2019-09-03", fullHours: 7, dips: 5},
		{date: "2019-09-04", fullHours: 8.5, dips: 3, flatZero: true},
		{date: "2019-10-01", fullHours: 9.5, dips: 4},
	}
	if d, ok := pick(days); !ok || d.date != "2019-09-02" {
		t.Errorf("picked %s, want 2019-09-02", d.date)
	}
	// With no day of two dips, the most energy wins.
	days[1].dips, days[2].dips = 1, 0
	if d, ok := pick(days); !ok || d.date != "2019-09-01" {
		t.Errorf("picked %s, want 2019-09-01", d.date)
	}
}

// recording writes a .tsf file of sunny days, 06:00 to 18:00 by the clock of
// its first reading, with the readings from one step to another left out.
func recording(days, holeFrom, holeTo int) string {
	var b strings.Builder
	b.WriteString("# A test.\n@relation Solar_Power\n@attribute series_name string\n@attribute start_timestamp date\n" +
		"@frequency 4_seconds\n@missing false\n@equallength true\n@data\nT1:2019-08-01 00-00-03:")
	first := true
	for i := 0; i < days*_perDay; i++ {
		if i >= holeFrom && i < holeTo {
			continue
		}
		v := 0
		if at := i % _perDay; at >= 6*900 && at < 18*900 {
			v = 100
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		fmt.Fprintf(&b, "%d", v)
	}
	b.WriteByte('\n')
	return b.String()
}

func TestDaysArePlacedByTheSunAfterAHole(t *testing.T) {
	// Five hours of the second night are missing. Counted from the start,
	// the third day's sun would rise at 01:00.
	hole := 5 * 900
	s, err := parseTSF(strings.NewReader(recording(8, _perDay+20*900, _perDay+20*900+hole)))
	if err != nil {
		t.Fatal(err)
	}
	if s.peakMW != 100 || !s.start.Equal(time.Date(2019, 8, 1, 0, 0, 3, 0, time.FixedZone("", 10*3600))) {
		t.Fatalf("peak %v MW, start %s", s.peakMW, s.start)
	}
	days := s.days()
	if len(days) < 5 {
		t.Fatalf("got %d days, want at least 5", len(days))
	}
	for i, d := range days[:5] {
		want := time.Date(2019, 8, 1+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
		// Solar noon moves about half a minute from one of these dates to
		// the next, so the sun passes 33% of the peak within a few minutes of
		// 06:00.
		at := d.fullAt * _stepSeconds
		if d.date != want || d.flatZero || at < 6*3600-300 || at > 6*3600+300 {
			t.Errorf("day %d: %s, sun up at %s, flat zero %v; want %s near 06:00:00", i, d.date, clockTime(d.fullAt), d.flatZero, want)
		}
		if on := d.holes == 0; on != (i < 2) {
			t.Errorf("day %d: %d holes before it", i, d.holes)
		}
	}
}

func TestParseTSFRefusesWhatItDoesNotExpect(t *testing.T) {
	good := recording(1, 0, 0)
	for name, text := range map[string]string{
		"another frequency": strings.Replace(good, "4_seconds", "half_hourly", 1),
		"missing values":    strings.Replace(good, "@missing false", "@missing true", 1),
		"two series":        good + "T2:2019-08-01 00-00-03:1,2,3\n",
		"no data":           strings.SplitAfter(good, "@data\n")[0],
		"a bad start time":  strings.Replace(good, "2019-08-01 00-00-03", "yesterday", 1),
		"a bad value":       strings.Replace(good, ":0,0,", ":0,x,", 1),
	} {
		if _, err := parseTSF(strings.NewReader(text)); err == nil {
			t.Errorf("%s: got no error", name)
		}
	}
}

// levels writes a .tsf file of whole days with no hole, each at its level
// from 06:00 to 18:00. A level below zero is a day at 100 with ten minutes
// at zero from 12:00.
func levels(days ...int) string {
	var b strings.Builder
	b.WriteString("# A test.\n@relation Solar_Power\n@attribute series_name string\n@attribute start_timestamp date\n" +
		"@frequency 4_seconds\n@missing false\n@equallength true\n@data\nT1:2019-08-01 00-00-03:")
	for d, level := range days {
		for at := 0; at < _perDay; at++ {
			v := 0
			if at >= 6*900 && at < 18*900 {
				v = level
				if level < 0 {
					v = 100
					if at >= 12*900 && at < 12*900+150 {
						v = 0
					}
				}
			}
			if d > 0 || at > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "%d", v)
		}
	}
	// A last night, so that the last day's output ends.
	b.WriteString(strings.Repeat(",0", _night+1) + "\n")
	return b.String()
}

func TestWindowsNamesTheTypicalAndTheDullestRun(t *testing.T) {
	// Days 1 to 9 of August. Day 6 has a flat zero stretch in daylight, so
	// no run holds it. Full hours: a level of 100 for twelve hours is 12.
	s, err := parseTSF(strings.NewReader(levels(100, 50, 100, 25, 50, -1, 100, 75, 100)))
	if err != nil {
		t.Fatal(err)
	}
	r := s.dataset()
	if len(r.days) != 9 || r.days[5].unfit == "" || r.days[4].unfit != "" || !r.days[0].joined {
		t.Fatalf("days: %+v", r.days)
	}
	var out strings.Builder
	if err := listWindows(&out, r, 2, ""); err != nil {
		t.Fatal(err)
	}
	// Runs of 2 days are 3 days of rows: from 1 August (mean 10), 2 August
	// (7), 3 August (7) and 7 August (11). The median of the means is 8.5.
	for _, want := range []string{
		"2019-08-01            10.00        6.00\n",
		"2019-08-02             7.00        3.00\n",
		"2019-08-03             7.00        3.00\n",
		"2019-08-07            11.00        9.00\n",
		"typical: 2019-08-01 (mean 10.00 full hours, lowest day 6.00), the mean nearest the median of the 4 runs",
		"dullest: 2019-08-02 (mean 7.00 full hours, lowest day 3.00), the lowest mean",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("windows -days 2 does not say %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "2019-08-04 ") || strings.Contains(out.String(), "2019-08-06 ") {
		t.Errorf("a run holds the day with a flat zero stretch:\n%s", out.String())
	}
	if err := listWindows(&out, r, 5, ""); err == nil {
		t.Error("windows -days 5: got no error, though no six fit days follow one another")
	}
}

func TestConvertARunOfSeveralDays(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "recording.tsf")
	if err := os.WriteFile(path, []byte(levels(100, 50, 100, 25, 50, -1, 100, 75, 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := parseTSF(strings.NewReader(levels(100, 50, 100, 25, 50, -1, 100, 75, 100)))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := convertRun(&out, s.dataset(), "2019-08-02", 2, "Two test days", dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "aemo-solar-2019-08-02-2-days-recorded.csv"))
	if err != nil {
		t.Fatal(err)
	}
	head, rows, _ := strings.Cut(string(raw), "t_seconds,pv_fraction\n")
	wantHead := "# source: " + _source + "\n# source_url: https://doi.org/10.5281/zenodo.4656027\n# caption: Solar generation, Australia (AEMO)\n# licence: CC BY 4.0\n# name: Two test days\n# region: Australia\n# place: Australia\n" +
		"# kind: recorded\n# days: 2\n# date: 2019-08-02\n# clock: +10:00\n# step_seconds: 60\n# peak_mw: 100.000\n"
	if head != wantHead {
		t.Errorf("the file's \"#\" lines:\n%s\nwant\n%s", head, wantHead)
	}
	lines := strings.Split(strings.TrimSpace(rows), "\n")
	if len(lines) != 3*1440 {
		t.Fatalf("%d rows, want three days of one a minute", len(lines))
	}
	// Noon of each day: 2, 3 and 4 August at 50, 100 and 25 of 100.
	for day, want := range []string{"0.5000", "1.0000", "0.2500"} {
		at := day*1440 + 12*60
		if got := lines[at]; got != fmt.Sprintf("%d,%s", at*60, want) {
			t.Errorf("row %d is %q, want %d,%s", at, got, at*60, want)
		}
	}
	// The simulator reads the file as a recording of a run of two days.
	trace, err := mock.LoadTrace(filepath.Join(dir, "aemo-solar-2019-08-02-2-days-recorded.csv"))
	if err != nil || trace.Days() != 3 {
		t.Fatalf("the simulator reads the file as %v, %v", trace, err)
	}

	// A run cannot hold the day with a flat zero stretch, or run past the
	// end of the recording.
	for _, tc := range []struct {
		date string
		days int
		want string
	}{{"2019-08-05", 2, "flat zero"}, {"2019-08-08", 2, "ends on"}, {"2019-09-01", 2, "no whole day"}} {
		if err := convertRun(&out, s.dataset(), tc.date, tc.days, "", dir); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("convert -date %s -days %d: got %v, want an error that says %q", tc.date, tc.days, err, tc.want)
		}
	}
}

// A minute's row is the mean of its fifteen readings.
func TestARunsRowIsTheMeanOfItsMinute(t *testing.T) {
	text := levels(100, 100)
	// The first reading of 06:00 on day 1 is 40, not 100.
	i := strings.Index(text, ",100")
	text = text[:i] + ",40" + text[i+4:]
	s, err := parseTSF(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.dataset().days[0].fractions[6*60], (14*1.0+0.4)/15; math.Abs(got-want) > 1e-12 {
		t.Errorf("06:00 is %v, want %v", got, want)
	}
}
