// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

var (
	_zone = time.FixedZone("", 10*3600)
	// _real0 is the real start of the hand-worked run, and _site0 the time
	// at the site then: 18:00.
	_real0 = time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	_site0 = time.Date(2000, 3, 20, 18, 0, 0, 0, _zone)
)

func ptr[T any](v T) *T { return &v }

// handWorked is a run small enough to work out by hand.
//
// Six good readings, 20 real seconds and one site hour apart, from 18:00 to
// 23:00, and one failed read in between. The third and the fourth are dark.
//
//	reading  site   charge  load   state        budget
//	1        18:00  30%     1000 W discharging  1200 W
//	2        19:00  20%     1000 W discharging   800 W
//	(failed)
//	3        20:00  10%        0 W empty         500 W   dark
//	4        21:00  10%        0 W empty         600 W   dark
//	5        22:00  12%      600 W charging      none
//	6        23:00  15%      600 W charging      none
//
// Three GPUs on one node, each sampled 0.1 s after each reading, except
// GPU-C, whose agent stops after the second.
//
//	GPU    class        draw at readings 1 to 6
//	GPU-A  firm         300 300 300 300 100 100 W
//	GPU-B  flexible     200 100 100 100  50  50 W
//	GPU-C  unspecified   10  10   -   -   -   -
func handWorked() *Run {
	real := func(s float64) time.Time { return _real0.Add(time.Duration(s * float64(time.Second))) }
	reading := func(id int64, n int, charge float64, loadW int64, state string, budgetW int64) Reading {
		r := Reading{
			ID: id, ReadAt: real(float64(20 * n)).Add(-5 * time.Millisecond), RecordedAt: real(float64(20 * n)),
			SiteTime: _site0.Add(time.Duration(n) * time.Hour), LoadMW: loadW * 1000, BatteryMW: loadW * 1000,
			RatedACMW: 5_000_000, MaxDischargeMW: 5_000_000, MinSoCPct: charge, MaxReservePct: 10,
			BatteryStates: []string{state},
		}
		if budgetW > 0 {
			r.BudgetMW, r.BatteryShareMW, r.UsableWh = ptr(budgetW*1000), ptr(budgetW*1000), ptr(1000.0)
			r.BudgetRule = "battery_paced"
		}
		return r
	}
	run := &Run{
		Meta: Meta{
			Label: "hand-worked", From: real(-10), To: real(110),
			Sim: json.RawMessage(`{"site_time": "2000-03-20T23:00:00+10:00", "speed": 180}`),
		},
		Readings: []Reading{
			reading(1, 0, 30, 1000, "discharging", 1200),
			reading(2, 1, 20, 1000, "discharging", 800),
			{ID: 3, ReadAt: real(30), RecordedAt: real(30), Error: "modbus: timeout"},
			reading(4, 2, 10, 0, "empty", 500),
			reading(5, 3, 10, 0, "empty", 600),
			reading(6, 4, 12, 600, "charging", 0),
			reading(7, 5, 15, 600, "charging", 0),
		},
		Decisions: []Decision{
			{ID: 1, GPU: "GPU-A", OldLimitMW: 350_000, NewLimitMW: 300_000, Reason: "battery_paced", ReadingID: 1, Class: "firm"},
			{ID: 2, GPU: "GPU-B", OldLimitMW: 350_000, NewLimitMW: 200_000, Reason: "battery_paced", ReadingID: 1, Class: "flexible"},
			{ID: 3, GPU: "GPU-B", OldLimitMW: 200_000, NewLimitMW: 100_000, Reason: "battery_paced", ReadingID: 2, Class: "flexible"},
			{ID: 4, GPU: "GPU-A", OldLimitMW: 300_000, NewLimitMW: 100_000, Reason: "battery_paced", ReadingID: 4, Class: "firm"},
			{ID: 5, GPU: "GPU-B", OldLimitMW: 100_000, NewLimitMW: 50_000, Reason: "supply_follow", ReadingID: 6, Class: "flexible"},
		},
		NodePower: []NodePower{
			{ID: 1, Cluster: "c1", Node: "n1", ReadAt: real(-2), RecordedAt: real(-1), BasePowerMW: 250_000, TotalPowerMW: 250_000, Source: "bmc"},
			// Between the two dark readings the server draws more.
			{ID: 2, Cluster: "c1", Node: "n1", ReadAt: real(49), RecordedAt: real(50), BasePowerMW: 300_000, TotalPowerMW: 300_000, Source: "bmc"},
		},
		Settings: []Setting{
			{Key: "controller.battery_until", Value: "07:30", UpdatedAt: real(-10)},
			{Key: "controller.margin", Default: "0"},
		},
	}
	draws := map[string][]int64{
		"GPU-A": {300, 300, 300, 300, 100, 100},
		"GPU-B": {200, 100, 100, 100, 50, 50},
		"GPU-C": {10, 10},
	}
	classes := map[string]string{"GPU-A": "firm", "GPU-B": "flexible", "GPU-C": ""}
	var id int64
	for _, gpu := range []string{"GPU-A", "GPU-B", "GPU-C"} {
		for n, w := range draws[gpu] {
			id++
			run.Samples = append(run.Samples, Sample{
				ID: id, Cluster: "c1", Node: "n1", GPU: gpu, SampledAt: real(float64(20*n) + 0.05),
				RecordedAt: real(float64(20*n) + 0.1), PowerDrawMW: w * 1000, EnforcedLimitMW: 100_000,
				UtilizationPct: 100, EnergyMJ: math.MaxUint64, Class: classes[gpu],
			})
		}
	}
	return run
}

func TestSummarizeAHandWorkedRun(t *testing.T) {
	// Written out and read back, so the numbers are those of the files.
	dir := t.TempDir()
	if err := Write(dir, handWorked()); err != nil {
		t.Fatalf("write: %v", err)
	}
	run, err := Load(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	got := Summarize(run)

	near := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-9 {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	if got.Label != "hand-worked" || got.Readings != 6 {
		t.Errorf("label %q with %d good readings, want hand-worked with 6", got.Label, got.Readings)
	}
	// 18:00 to 23:00.
	near("site hours", got.SiteHours, 5)
	// The readings of 20:00 and 21:00 are dark, and each stands for an hour.
	near("dark hours", got.DarkHours, 2)
	// Nothing counts from 20:00 to 22:00, and the reading of 23:00 is the
	// last, so three hours count: from 18:00, 19:00 and 22:00.
	//   GPU-A: 300 + 300 + 100 Wh = 0.70 kWh
	//   GPU-B: 200 + 100 +  50 Wh = 0.35 kWh
	//   GPU-C:  10 +  10 Wh, and at 22:00 its last sample is 60 s old = 0.02 kWh
	near("GPU energy", got.GPUEnergyKWh, 1.07)
	near("firm energy", got.EnergyByClassKWh["firm"], 0.70)
	near("flexible energy", got.EnergyByClassKWh["flexible"], 0.35)
	near("unspecified energy", got.EnergyByClassKWh["unspecified"], 0.02)
	if len(got.EnergyByClassKWh) != 3 {
		t.Errorf("classes %v, want three", got.EnergyByClassKWh)
	}
	// 10% is first reached at 20:00.
	near("lowest charge", got.LowestChargePct, 10)
	if want := _site0.Add(2 * time.Hour); !got.LowestChargeAt.Equal(want) {
		t.Errorf("lowest charge at %s, want %s", got.LowestChargeAt, want)
	}
	if got.LimitChanges != 5 {
		t.Errorf("%d limit changes, want 5", got.LimitChanges)
	}
	// Base power plus the limits wanted, against the budget. GPU-C has no
	// decision: its limit is its first sample's, 100 W.
	//   18:00  250 + 300 + 200 + 100 = 850 W, budget 1200 W
	//   19:00  250 + 300 + 100 + 100 = 750 W, budget  800 W
	//   20:00  250 + 100 + 100 + 100 = 550 W, budget  500 W: over
	//   21:00  300 + 100 + 100 + 100 = 600 W, budget  600 W: not above
	if got.BudgetReadings != 4 || got.OverBudget != 1 {
		t.Errorf("%d of %d readings over budget, want 1 of 4", got.OverBudget, got.BudgetReadings)
	}

	if zone := run.Meta.Zone(); !time.Unix(0, 0).In(zone).Equal(time.Unix(0, 0)) || time.Unix(0, 0).In(zone).Format("-07:00") != "+10:00" {
		t.Errorf("zone %s, want +10:00 from the simulator's site time", zone)
	}
	var out bytes.Buffer
	if err := WriteText(&out, got, run.Meta.Zone()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"run                        hand-worked",
		"site hours covered         5.00  2000-03-20 18:00 to 2000-03-20 23:00",
		"dark time, site hours      2.00",
		"GPU energy delivered, kWh  1.07",
		"  firm                     0.70",
		"  flexible                 0.35",
		"  unspecified              0.02",
		"lowest charge              10.0%  at 2000-03-20 20:00",
		"limit changes              5",
		"readings over budget       1  of 4 with a budget",
	} {
		if !strings.Contains(out.String(), want+"\n") {
			t.Errorf("the report has no line %q:\n%s", want, out.String())
		}
	}
}

func TestSummarizeARunWithNoReadings(t *testing.T) {
	got := Summarize(&Run{Meta: Meta{Label: "empty"}})
	if got.Readings != 0 || got.SiteHours != 0 || got.GPUEnergyKWh != 0 || got.OverBudget != 0 {
		t.Errorf("summary of an empty run: %+v", got)
	}
	var out bytes.Buffer
	if err := WriteText(&out, got, time.UTC); err != nil || !strings.Contains(out.String(), "none") {
		t.Errorf("report of an empty run: %q, %v", out.String(), err)
	}
}

func TestAReadingWithNoSiteTimeCountsOnRealTime(t *testing.T) {
	// The scenarios' inverter has no clock: two readings an hour of real
	// time apart cover an hour.
	run := &Run{Readings: []Reading{
		{ID: 1, ReadAt: _real0, RecordedAt: _real0, MinSoCPct: 50, BatteryStates: []string{"full"}},
		{ID: 2, ReadAt: _real0.Add(time.Hour), RecordedAt: _real0.Add(time.Hour), MinSoCPct: 40, BatteryStates: []string{"full"}},
	}}
	if got := Summarize(run); got.SiteHours != 1 || got.DarkHours != 0 || got.LowestChargePct != 40 {
		t.Errorf("summary: %+v", got)
	}
}

func TestWriteHTMLIsOnePageThatLoadsNothing(t *testing.T) {
	second := handWorked()
	second.Meta.Label = "second <run>"
	var out bytes.Buffer
	if err := WriteHTML(&out, []*Run{handWorked(), second}); err != nil {
		t.Fatalf("write: %v", err)
	}
	page := out.String()

	// Nothing on the page points at the network or at another file.
	for _, bad := range []string{"http://", "https://", "//cdn", "src=", "<link", "@import", "url(", "fetch("} {
		if strings.Contains(page, bad) {
			t.Errorf("the page contains %q", bad)
		}
	}
	for _, want := range []string{
		"<!DOCTYPE html>",
		// The numbers of both runs.
		"<td>hand-worked</td>", "<td>second &lt;run&gt;</td>", "<td>5.00</td>", "<td>2.00</td>", "<td>1.07</td>",
		"firm 0.70, flexible 0.35, unspecified 0.02", "10.0% at 20:00", "<td>1 of 4</td>",
		// The first run's charts, and the other run's.
		"Power over the site&#39;s day, in watts", "Battery charge, in percent", "GPU power over the site&#39;s day, in watts",
		"GPU power, firm", "GPU power, flexible", "Budget", "PV", "Site dark",
		`<rect class="dark"`, `class="line s-budget"`, `class="line s-charge"`,
		// The site's clock on the x axis, and the table behind the charts.
		">20:00</text>", "<td>18:00</td>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
	if n := strings.Count(page, "<svg"); n != 3 {
		t.Errorf("%d charts, want 3: two for the first run and one for the second", n)
	}
}
