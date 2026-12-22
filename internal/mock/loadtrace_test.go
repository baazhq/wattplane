// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/mock"
)

// hourlyLoad is the content of a trace of other load with one row an hour:
// the given fractions, which must cover whole days. extra is more "#"
// lines.
func hourlyLoad(fractions []float64, extra string) string {
	var b strings.Builder
	b.WriteString("# source: a test\n# use: apartment charging\n# date: 2019-03-05\n# clock: +01:00\n# step_seconds: 3600\n# peak_w: 21000\n" + extra + "t_seconds,load_fraction\n")
	for i, v := range fractions {
		fmt.Fprintf(&b, "%d,%.4f\n", i*3600, v)
	}
	return b.String()
}

// dayOfLoad is 24 hourly fractions: 0.1 all day but 0.5 from 08:00 and 1
// from 18:00 to 20:00.
func dayOfLoad() []float64 {
	out := make([]float64, 24)
	for h := range out {
		switch {
		case h >= 18 && h < 20:
			out[h] = 1
		case h >= 8 && h < 18:
			out[h] = 0.5
		default:
			out[h] = 0.1
		}
	}
	return out
}

func TestATraceOfOtherLoadKeepsItsSourcesStep(t *testing.T) {
	tr, err := mock.ParseTrace(strings.NewReader(hourlyLoad(dayOfLoad(), "")), "test")
	if err != nil {
		t.Fatalf("ParseTrace: %v", err)
	}
	if !tr.Load || tr.Use != "apartment charging" || tr.PeakW != 21000 || tr.StepSeconds != 3600 || tr.Rows() != 24 || tr.Days() != 1 {
		t.Errorf("trace: load %v, use %q, peak %v W, step %d s, %d rows, %d days; want a day of other load with 24 hourly rows",
			tr.Load, tr.Use, tr.PeakW, tr.StepSeconds, tr.Rows(), tr.Days())
	}
	// Each value holds until the next row: nothing is worked out between
	// two readings.
	for _, c := range []struct {
		from, to, want float64
	}{
		{7 * 3600, 7*3600 + 1800, 0.1},
		{7*3600 + 3599, 7*3600 + 3600, 0.1},
		{8 * 3600, 8*3600 + 1, 0.5},
		{17*3600 + 1800, 18*3600 + 1800, 0.75},
	} {
		if got := tr.MeanFraction(c.from, c.to); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("MeanFraction(%v, %v) = %v, want %v", c.from, c.to, got, c.want)
		}
	}
}

func TestATraceOfOtherLoadOverSeveralDays(t *testing.T) {
	week := make([]float64, 0, 7*24)
	for range 7 {
		week = append(week, dayOfLoad()...)
	}
	tr, err := mock.ParseTrace(strings.NewReader(hourlyLoad(week, "# days: 7\n")), "test")
	if err != nil {
		t.Fatalf("ParseTrace: %v", err)
	}
	if tr.Days() != 7 {
		t.Errorf("Days() = %d, want 7: a week of other load holds seven days of rows", tr.Days())
	}
	for _, c := range []struct {
		name, content, want string
	}{
		{"a week with no days line", hourlyLoad(week, ""), `"# days" must be 7`},
		{"a week that says eight days", hourlyLoad(week, "# days: 8\n"), `"# days" must be 7`},
		{"a day scaled", hourlyLoad(dayOfLoad(), "# day_scale_pct: 50\n"), "played as recorded"},
		{"no use", strings.Replace(hourlyLoad(dayOfLoad(), ""), "# use: apartment charging\n", "", 1), `no "# use:" line`},
		{"no peak", strings.Replace(hourlyLoad(dayOfLoad(), ""), "# peak_w: 21000\n", "", 1), `no "# peak_w:" line`},
		{"a fraction above 1", strings.Replace(hourlyLoad(dayOfLoad(), ""), "3600,0.1000", "3600,1.2000", 1), "load_fraction 1.2000 is not between 0 and 1"},
		{"half a day", hourlyLoad(dayOfLoad()[:12], ""), "want whole days"},
	} {
		if _, err := mock.ParseTrace(strings.NewReader(c.content), "test"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one with %q", c.name, err, c.want)
		}
	}
}

func TestAGridReplayPlaysARecordedDayOfOtherLoad(t *testing.T) {
	tr, err := mock.ParseTrace(strings.NewReader(hourlyLoad(dayOfLoad(), "")), "test")
	if err != nil {
		t.Fatal(err)
	}
	// A quarter of an hour of site time to a step, from 17:00.
	r, err := mock.NewReplay(mock.ReplayConfig{
		Kind: mock.KindGrid, Trace: tr, Speed: 3600, Start: 17 * time.Hour, Loop: true,
		Grid: mock.Grid{ConnectionLimitW: 6000, OtherLoadPeakW: 4000}, Unit: 1,
	})
	if err != nil {
		t.Fatalf("NewReplay: %v", err)
	}
	// The other load is the recorded fraction of the site's own peak, not
	// of the source's: 0.5 of 4,000 W until 18:00, then all of it.
	var got []float64
	for range 8 {
		r.Step()
		got = append(got, r.State().OtherLoadW)
	}
	want := []float64{2000, 2000, 2000, 2000, 4000, 4000, 4000, 4000}
	for i := range want {
		if math.Abs(got[i]-want[i]) > 1e-6 {
			t.Fatalf("other load by step: %v, want %v", got, want)
		}
	}

	// A solar replay refuses the day, and a grid replay a day of sun.
	if _, err := mock.NewReplay(mock.ReplayConfig{Trace: tr, Speed: 1, Site: testSite(50), Unit: 1}); err == nil || !strings.Contains(err.Error(), "day of other load") {
		t.Errorf("a solar replay of a day of other load: %v, want it refused", err)
	}
}
