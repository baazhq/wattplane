// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"
)

// gridRun is a run on a grid connection small enough to work out by hand.
//
// Six good readings of a meter, one site hour apart from 18:00 to 23:00,
// on a connection limit of 3,000 W. One node with a base power of 250 W
// and two GPUs.
//
//	reading  other load  GPU-A  GPU-B  enforced total  with base and other
//	1          500 W     350 W  350 W   700 W          1,450 W
//	2        2,000 W     350 W  350 W   700 W          2,950 W
//	3        2,400 W     350 W  350 W   700 W          3,350 W  over by 350 W
//	4        2,400 W     350 W  100 W   450 W          3,100 W  over by 100 W
//	5        2,400 W     250 W  100 W   350 W          3,000 W
//	6        2,800 W     250 W  100 W   350 W          3,400 W  over by 400 W
//
// Each GPU draws its limit.
func gridRun() *Run {
	real := func(s float64) time.Time { return _real0.Add(time.Duration(s * float64(time.Second))) }
	run := &Run{
		Meta: Meta{Label: "grid", From: real(-10), To: real(110)},
		NodePower: []NodePower{
			{ID: 1, Cluster: "c1", Node: "n1", ReadAt: real(-2), RecordedAt: real(-1), BasePowerMW: 250_000, Source: "bmc"},
		},
		GPUs: []GPU{
			{Cluster: "c1", Node: "n1", UUID: "GPU-A", MinLimitMW: 100_000, MaxLimitMW: 350_000},
			{Cluster: "c1", Node: "n1", UUID: "GPU-B", MinLimitMW: 100_000, MaxLimitMW: 350_000},
		},
	}
	other := []int64{500, 2000, 2400, 2400, 2400, 2800}
	a := []int64{350, 350, 350, 350, 250, 250}
	b := []int64{350, 350, 350, 100, 100, 100}
	for n := range other {
		at := real(float64(20 * n))
		left := max(3000-other[n], 0) * 1000
		run.Readings = append(run.Readings, Reading{
			ID: int64(n + 1), ReadAt: at, RecordedAt: at, SiteTime: _site0.Add(time.Duration(n) * time.Hour),
			AvailableNowMW: left, BudgetMW: ptr(left), BudgetRule: "supply",
			OtherLoadMW: ptr(other[n] * 1000), ConnectionLimitMW: ptr(int64(3_000_000)),
		})
		for i, w := range []int64{a[n], b[n]} {
			run.Samples = append(run.Samples, Sample{
				ID: int64(2*n + i + 1), Cluster: "c1", Node: "n1", GPU: []string{"GPU-A", "GPU-B"}[i],
				SampledAt: at, RecordedAt: at.Add(100 * time.Millisecond),
				PowerDrawMW: w * 1000, EnforcedLimitMW: w * 1000, DesiredLimitMW: w * 1000,
				Class: []string{"firm", "flexible"}[i], UtilizationPct: 90,
			})
		}
	}
	return run
}

func TestSummarizeAGridRun(t *testing.T) {
	s := Summarize(gridRun())
	g := s.Grid
	if g == nil {
		t.Fatal("no grid summary for a run of meter readings")
	}
	if g.Readings != 6 || g.NoLimit != 0 || g.Over != 3 || g.ConnectionLimitMW != 3_000_000 {
		t.Errorf("readings %d, no limit %d, over %d, limit %d; want 6, 0, 3, 3000000", g.Readings, g.NoLimit, g.Over, g.ConnectionLimitMW)
	}
	if len(g.Spells) != 2 {
		t.Fatalf("spells = %+v, want two", g.Spells)
	}
	first, second := g.Spells[0], g.Spells[1]
	if !first.Start.Equal(_site0.Add(2*time.Hour)) || first.Duration() != 2*time.Hour || first.Readings != 2 || first.PeakOverMW != 350_000 {
		t.Errorf("first spell = %+v, want two hours from 20:00, two readings, 350 W over", first)
	}
	// The run ends over the limit: the spell lasts to its last reading.
	if !second.Start.Equal(_site0.Add(5*time.Hour)) || second.Duration() != 0 || second.Readings != 1 || second.PeakOverMW != 400_000 {
		t.Errorf("second spell = %+v, want the last reading alone, 400 W over", second)
	}
	if g.LongestSpell() != 2*time.Hour {
		t.Errorf("longest spell = %v, want 2h", g.LongestSpell())
	}
	// On the wall clock the readings are 20 s apart, whatever the site's
	// time says: the first spell took 40 s, and the two together 40 s.
	if first.Wall() != 40*time.Second || second.Wall() != 0 || g.LongestWall() != 40*time.Second || g.TotalWall() != 40*time.Second {
		t.Errorf("on the wall clock: first %v, second %v, longest %v, in all %v; want 40s, 0s, 40s, 40s",
			first.Wall(), second.Wall(), g.LongestWall(), g.TotalWall())
	}
	// The other load before each spell and the most during it.
	if first.OtherBeforeMW != 2_000_000 || first.OtherMW != 2_400_000 || second.OtherBeforeMW != 2_400_000 || second.OtherMW != 2_800_000 {
		t.Errorf("other load: first %d to %d, second %d to %d", first.OtherBeforeMW, first.OtherMW, second.OtherBeforeMW, second.OtherMW)
	}
	// The first five readings each stand for an hour.
	near := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-9 {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	near("other load, kWh", g.OtherKWh, 0.5+2+2.4+2.4+2.4)
	near("spare energy, kWh", g.SpareKWh, 2.5+1+0.6+0.6+0.6)
	near("compute, kWh", g.ComputeKWh, 5*0.25+0.7+0.7+0.7+0.45+0.35)
	pct, ok := g.SharePct()
	near("share", pct, (5*0.25+2.9)/5.3*100)
	if !ok {
		t.Error("no share for a run with spare energy")
	}
	if s.DarkHours != 0 || s.LowestChargePct != 0 {
		t.Errorf("dark hours %v, lowest charge %v; a grid run has neither", s.DarkHours, s.LowestChargePct)
	}
}

func TestGridSummaryLeavesOutReadingsWithNoLimit(t *testing.T) {
	run := gridRun()
	for i := range run.Readings {
		run.Readings[i].ConnectionLimitMW = nil
	}
	g := Summarize(run).Grid
	if g.NoLimit != 6 || g.Over != 0 || len(g.Spells) != 0 || g.SpareKWh != 0 || g.ComputeKWh != 0 {
		t.Errorf("summary = %+v, want six readings with no limit and nothing else", g)
	}
	if _, ok := g.SharePct(); ok {
		t.Error("a share of no spare energy")
	}
}

func TestSolarRunHasNoGridSummary(t *testing.T) {
	if g := Summarize(handWorked()).Grid; g != nil {
		t.Errorf("grid summary of a solar run = %+v", g)
	}
}

func TestGridRunInTextAndHTML(t *testing.T) {
	run := gridRun()
	var text bytes.Buffer
	if err := WriteText(&text, Summarize(run), time.UTC); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"connection limit", "3,000 W", "readings over the connection limit  3", "120.0 min", "spare energy, kWh",
		"78.3% of the spare energy",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text has no %q:\n%s", want, text.String())
		}
	}
	for _, not := range []string{"dark time", "lowest charge"} {
		if strings.Contains(text.String(), not) {
			t.Errorf("text of a grid run has %q:\n%s", not, text.String())
		}
	}

	var page bytes.Buffer
	if err := WriteHTML(&page, []*Run{run}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"The connection", "Readings over the connection limit", "3 of 6", "Connection limit", "Other load"} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("page has no %q", want)
		}
	}
	for _, not := range []string{"Dark time", "Lowest charge", "Battery charge"} {
		if strings.Contains(page.String(), not) {
			t.Errorf("page of a grid run has %q", not)
		}
	}
}

func TestGridColumnsSurviveExport(t *testing.T) {
	dir := t.TempDir()
	run := gridRun()
	if err := Write(dir, run); err != nil {
		t.Fatal(err)
	}
	back, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := back.Readings[2]
	if r.OtherLoadMW == nil || *r.OtherLoadMW != 2_400_000 || r.ConnectionLimitMW == nil || *r.ConnectionLimitMW != 3_000_000 {
		t.Errorf("reading read back = %+v", r)
	}
}
