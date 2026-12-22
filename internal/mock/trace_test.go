// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock_test

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/mock"
)

// The sample day is what its description says: a half sine wave from 06:10
// to 18:20 that peaks at 0.95, with two dips to half the curve.
func TestSampleDayTrace(t *testing.T) {
	trace, err := mock.LoadTrace(_sampleDay)
	if err != nil {
		t.Fatal(err)
	}
	if trace.Source != "made up" || trace.Date != "2000-03-20" || trace.Clock != "+10:00" || trace.StepSeconds != 4 || trace.PeakMW != 1 {
		t.Errorf("fields = %+v", trace)
	}
	if got, want := trace.Midnight().UTC(), time.Date(2000, 3, 19, 14, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("midnight = %s, want %s", got, want)
	}

	const rise, set = 6*3600 + 10*60, 18*3600 + 20*60
	curve := func(sec int) float64 {
		return 0.95 * math.Sin(math.Pi*float64(sec-rise)/float64(set-rise))
	}
	inDip := func(sec int) bool {
		return (sec >= 13*3600+10*60 && sec < 13*3600+25*60) || (sec >= 14*3600+40*60 && sec < 14*3600+50*60)
	}
	peak := 0.0
	for sec := 0; sec < 86400; sec += 4 {
		got := trace.MeanFraction(float64(sec), float64(sec+4))
		want := 0.0
		if sec > rise && sec < set {
			want = curve(sec)
			if inDip(sec) {
				want /= 2
			}
		}
		if math.Abs(got-want) > 0.00006 { // four decimals in the file
			t.Fatalf("at %d s: %v, want %v", sec, got, want)
		}
		peak = math.Max(peak, got)
	}
	if peak != 0.95 {
		t.Errorf("peak = %v, want 0.95", peak)
	}
}

func TestTraceMeanFraction(t *testing.T) {
	trace := hourlyTrace(t, map[int]float64{0: 0.4, 1: 0.8, 23: 0.2})
	for _, tc := range []struct {
		from, to, want float64
	}{
		{0, 3600, 0.4},          // one row
		{1800, 5400, 0.6},       // half of each of two rows
		{0, 3 * 3600, 0.4},      // 0.4, 0.8 and 0
		{3000, 3900, 1.6 / 3},   // 600 s of 0.4 and 300 s of 0.8
		{86400, 90000, 0.4},     // past midnight: the first row again
		{84600, 88200, 0.3},     // across midnight: 0.2 then 0.4
		{3600, 3600, 0.8},       // no stretch: the row at that moment
		{172800, 176400, 0.4},   // two days on
		{7 * 3600, 8 * 3600, 0}, // night
	} {
		if got := trace.MeanFraction(tc.from, tc.to); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("MeanFraction(%v, %v) = %v, want %v", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestLoadTraceTurnsDownABadFile(t *testing.T) {
	const head = "# source: a test\n# date: 2000-03-20\n# clock: +10:00\n# step_seconds: 43200\n# peak_mw: 1\n"
	for name, tc := range map[string]struct{ content, want string }{
		"no header line":    {head + "0,0\n43200,0\n", "header line"},
		"no rows":           {head + "t_seconds,pv_fraction\n", "whole days"},
		"half a day":        {head + "t_seconds,pv_fraction\n0,0.5\n", "whole days"},
		"a gap":             {head + "t_seconds,pv_fraction\n0,0.5\n50000,0.5\n", "rows must run from midnight"},
		"above 1":           {head + "t_seconds,pv_fraction\n0,1.5\n43200,0\n", "between 0 and 1"},
		"negative":          {head + "t_seconds,pv_fraction\n0,-0.1\n43200,0\n", "between 0 and 1"},
		"not a number":      {head + "t_seconds,pv_fraction\n0,sunny\n43200,0\n", "want a row"},
		"no source":         {strings.Replace(head, "# source: a test\n", "", 1) + "t_seconds,pv_fraction\n0,0\n43200,0\n", "source"},
		"bad clock":         {strings.Replace(head, "+10:00", "Brisbane", 1) + "t_seconds,pv_fraction\n0,0\n43200,0\n", "clock"},
		"bad step":          {strings.Replace(head, "43200", "7", 1) + "t_seconds,pv_fraction\n0,0\n", "step_seconds"},
		"peak of zero":      {strings.Replace(head, "peak_mw: 1", "peak_mw: 0", 1) + "t_seconds,pv_fraction\n0,0\n43200,0\n", "peak_mw"},
		"field with no key": {"# just a comment\n" + head + "t_seconds,pv_fraction\n0,0\n43200,0\n", "key: value"},
	} {
		path := filepath.Join(t.TempDir(), "trace.csv")
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := mock.LoadTrace(path)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tc.want)
		}
	}

	// The same file without its fault loads.
	path := filepath.Join(t.TempDir(), "trace.csv")
	if err := os.WriteFile(path, []byte(head+"t_seconds,pv_fraction\n0,0.5\n43200,0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mock.LoadTrace(path); err != nil {
		t.Errorf("good file: %v", err)
	}
}

// daysTrace writes a trace of whole and half days, one row every twelve
// hours: the two rows of day n are n/100 and 0. extra is more "#" lines.
func daysTrace(halfDays int, extra string) string {
	var b strings.Builder
	b.WriteString("# source: a test\n# date: 2000-03-20\n# clock: +10:00\n# step_seconds: 43200\n# peak_mw: 1\n" + extra + "t_seconds,pv_fraction\n")
	for i := range halfDays {
		v := 0.0
		if i%2 == 0 {
			v = float64(i/2+1) / 100
		}
		b.WriteString(strconv.Itoa(i*43200) + "," + strconv.FormatFloat(v, 'g', -1, 64) + "\n")
	}
	return b.String()
}

func TestTraceOfSeveralWholeDays(t *testing.T) {
	// Three whole days of rows are a run of two days.
	trace, err := mock.ParseTrace(strings.NewReader(daysTrace(6, "# days: 2\n")), "three days")
	if err != nil {
		t.Fatal(err)
	}
	if trace.Days() != 3 || trace.Rows() != 6 {
		t.Fatalf("days %d and rows %d, want 3 and 6", trace.Days(), trace.Rows())
	}
	for day := 1; day <= 3; day++ {
		f := trace.FactsOf(day)
		// One row of twelve hours at day/100.
		if want := float64(day) / 100 * 12; math.Abs(f.FullOutputHours-want) > 1e-9 || f.HighestFraction != float64(day)/100 ||
			!f.HasOutput || f.FirstOutput != 0 || f.LastOutput != 43200 {
			t.Errorf("day %d: %+v, want %v full hours from 0 to 43200 s", day, f, want)
		}
	}
	if got, want := trace.Facts(), trace.FactsOf(1); got != want {
		t.Errorf("Facts() = %+v, want day 1's %+v", got, want)
	}
	// Each day is read from its own rows; past the last, from the first.
	for day, want := range []float64{0.01, 0.02, 0.03, 0.01} {
		from := float64(day * 86400)
		if got := trace.MeanFraction(from, from+43200); got != want {
			t.Errorf("morning of day %d: %v, want %v", day+1, got, want)
		}
	}
	series, err := trace.Series(3)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []float64{0.005, 0.01, 0.015} {
		if math.Abs(series[i]-want) > 1e-12 {
			t.Errorf("Series(3)[%d] = %v, want %v: one part for each day", i, series[i], want)
		}
	}

	for name, tc := range map[string]struct{ content, want string }{
		"two and a half days":     {daysTrace(5, "# days: 2\n"), "whole days"},
		"several days and scaled": {daysTrace(6, "# days: 2\n# day_scale_pct: 100, 50, 100\n"), "a recording of several days cannot also be scaled"},
		"no days line":            {daysTrace(6, ""), "# days: 2"},
		"days is not rows less 1": {daysTrace(6, "# days: 3\n"), "N + 1 days of rows"},
		"more than 32 days":       {daysTrace(66, "# days: 32\n"), "from 1 to 32 days"},
	} {
		if _, err := mock.ParseTrace(strings.NewReader(tc.content), name); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tc.want)
		}
	}

	// 32 days of rows, a run of 31, is the most.
	if _, err := mock.ParseTrace(strings.NewReader(daysTrace(64, "# days: 31\n")), "32 days"); err != nil {
		t.Errorf("32 days: %v", err)
	}
	// A file of one day may still be scaled over a run of several days.
	one, err := mock.ParseTrace(strings.NewReader(daysTrace(2, "# days: 3\n# day_scale_pct: 100, 54, 45, 100\n")), "one day")
	if err != nil || one.Days() != 1 {
		t.Errorf("one day with day_scale_pct: %v", err)
	}
}
