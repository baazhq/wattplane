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

// twoPods is a run small enough to work out by hand.
//
// Five good readings, 20 real seconds and one site hour apart, from 10:00 to
// 14:00. The reading of 12:00 is dark, so three hours count: those from
// 10:00, 11:00 and 13:00.
//
// Three GPUs, each sampled 0.1 s after each reading. The two pods change
// places after the second reading, and GPU-C never has a pod.
//
//	reading   GPU-A                  GPU-B                  GPU-C
//	10:00     demo/train 300 W 100%  demo/held 30 W 0%      30 W 0%
//	11:00     demo/train 300 W 100%  demo/held 30 W 0%      30 W 0%
//	12:00     demo/held   30 W 0%    demo/train 200 W 100%  30 W 0%   dark
//	13:00     demo/held   30 W 4%    demo/train 200 W 100%  30 W 0%
//	14:00     demo/held   30 W 0%    demo/train 200 W 100%  30 W 0%   the last
func twoPods() *Run {
	real := func(n int, plus time.Duration) time.Time { return _real0.Add(time.Duration(n)*20*time.Second + plus) }
	run := &Run{Meta: Meta{Label: "two pods", From: real(0, -time.Second), To: real(5, 0)}}
	for n := range 5 {
		r := Reading{
			ID: int64(n + 1), ReadAt: real(n, 0), RecordedAt: real(n, 0), SiteTime: _site0.Add(time.Duration(n-8) * time.Hour),
			LoadMW: 1_000_000, MinSoCPct: 50, BatteryStates: []string{"discharging"},
		}
		if n == 2 {
			r.LoadMW, r.BatteryStates = 0, []string{BatteryEmpty}
		}
		run.Readings = append(run.Readings, r)
	}
	var id int64
	add := func(n int, gpu, pod, class string, drawW int64, use float64) {
		id++
		s := Sample{
			ID: id, Cluster: "c1", Node: "n1", GPU: gpu, SampledAt: real(n, 50*time.Millisecond),
			RecordedAt: real(n, 100*time.Millisecond), PowerDrawMW: drawW * 1000, EnforcedLimitMW: 350_000,
			UtilizationPct: use, Class: class,
		}
		if pod != "" {
			s.PodNamespace, s.PodName = "demo", pod
		}
		run.Samples = append(run.Samples, s)
	}
	for n := range 5 {
		heldUse := 0.0
		if n == 3 {
			heldUse = 4
		}
		if n < 2 {
			add(n, "GPU-A", "train", "flexible", 300, 100)
			add(n, "GPU-B", "held", "firm", 30, heldUse)
		} else {
			add(n, "GPU-A", "held", "firm", 30, heldUse)
			add(n, "GPU-B", "train", "flexible", 200, 100)
		}
		add(n, "GPU-C", "", "flexible", 30, 0)
	}
	return run
}

func TestSummarizeGivesEnergyAndIdleTimeByWorkload(t *testing.T) {
	// Written out and read back, so the numbers are those of the files.
	dir := t.TempDir()
	if err := Write(dir, twoPods()); err != nil {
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
	near("dark hours", got.DarkHours, 1)
	// train 300 + 300 + 200 Wh, held 3 x 30 Wh, no pod 3 x 30 Wh.
	near("GPU energy", got.GPUEnergyKWh, 0.98)
	near("idle below", got.IdleBelowPct, 5)

	// A pod that moved from one GPU to the other is one workload: two
	// pods and the GPU with none, the largest energy first. The two of
	// 0.09 kWh are in the order of their names.
	if len(got.Workloads) != 3 {
		t.Fatalf("%d workloads, want 3: %+v", len(got.Workloads), got.Workloads)
	}
	train, held, none := got.Workloads[0], got.Workloads[1], got.Workloads[2]
	if train.Name() != "demo/train" || held.Name() != "demo/held" || none.Name() != NoWorkload {
		t.Fatalf("workloads %q, %q, %q, want demo/train, demo/held and %q", train.Name(), held.Name(), none.Name(), NoWorkload)
	}
	if train.Class != "flexible" || held.Class != "firm" {
		t.Errorf("classes %q and %q, want flexible and firm", train.Class, held.Class)
	}
	near("train energy", train.EnergyKWh, 0.80)
	near("train share", train.SharePct, 0.80/0.98*100)
	near("train held hours", train.HeldHours, 3)
	near("train idle hours", train.IdleHours, 0)
	near("held energy", held.EnergyKWh, 0.09)
	near("held held hours", held.HeldHours, 3)
	// Idle at 10:00 and 11:00 at 0%, and at 13:00 at 4%, below 5%. The
	// dark hour from 12:00 counts as nothing.
	near("held idle hours", held.IdleHours, 3)
	near("held idle energy", held.IdleEnergyKWh, 0.09)
	near("no workload energy", none.EnergyKWh, 0.09)
	near("no workload hours", none.HeldHours, 3)
	near("no workload idle hours", none.IdleHours, 3)
	// The total counts the GPU with no pod too.
	near("idle GPU-hours", got.IdleGPUHours, 6)
	near("idle energy", got.IdleEnergyKWh, 0.18)

	var out bytes.Buffer
	if err := WriteText(&out, got, time.UTC); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"energy by workload  class     kWh   share  held, hours  idle, hours",
		"  demo/train        flexible  0.80  81.6%  3.00         0.00",
		"  demo/held         firm      0.09  9.2%   3.00         3.00",
		"  no workload       flexible  0.09  9.2%   3.00         3.00",
		"idle GPU-hours  6.00  the GPUs drew 0.18 kWh while idle (use below 5%)",
	} {
		if !strings.Contains(out.String(), want+"\n") {
			t.Errorf("the report has no line %q:\n%s", want, out.String())
		}
	}
	// The list comes after the numbers, the largest energy first.
	text := out.String()
	if a, b := strings.Index(text, "readings over budget"), strings.Index(text, "energy by workload"); a < 0 || b < a {
		t.Errorf("the workload list is not after the numbers:\n%s", text)
	}

	var page bytes.Buffer
	if err := WriteHTML(&page, []*Run{run}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Where the energy went",
		"<td>demo/train</td><td>flexible</td><td>0.80</td><td>81.6%</td><td>3.00</td><td>0.00</td>",
		"<td>demo/held</td><td>firm</td><td>0.09</td><td>9.2%</td><td>3.00</td><td>3.00</td>",
		"<td>no workload</td>",
		"Idle GPU-hours: 6.00. The GPUs drew 0.18 kWh while idle. A GPU is idle while its use is below 5%.",
	} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
	if a, b := strings.Index(page.String(), "demo/train"), strings.Index(page.String(), "demo/held"); a < 0 || b < a {
		t.Error("the page does not list the largest energy first")
	}
}

// The use below which a GPU is idle is the run's controller.idle_below: the
// stored value, or the default the run was exported with.
func TestIdleIsBelowTheRunsSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		settings []Setting
		// wantIdle is the idle hours of demo/held, whose use is 4% for
		// one of its three hours.
		wantBelow, wantIdle float64
	}{
		"no setting":   {nil, 5, 3},
		"stored":       {[]Setting{{Key: KeyIdleBelow, Value: "3", Default: "5"}}, 3, 2},
		"default only": {[]Setting{{Key: KeyIdleBelow, Default: "4.5"}}, 4.5, 3},
		"unreadable":   {[]Setting{{Key: KeyIdleBelow, Value: "soon"}}, 5, 3},
	} {
		run := twoPods()
		run.Settings = tc.settings
		got := Summarize(run)
		var held Workload
		for _, w := range got.Workloads {
			if w.Pod == "held" {
				held = w
			}
		}
		if got.IdleBelowPct != tc.wantBelow || math.Abs(held.IdleHours-tc.wantIdle) > 1e-9 {
			t.Errorf("%s: idle below %v%% with %v idle hours, want %v%% with %v", name, got.IdleBelowPct, held.IdleHours, tc.wantBelow, tc.wantIdle)
		}
	}
}

// A run in which the site is dark throughout has samples and no energy,
// no hours and no workload.
func TestSamplesWhileTheSiteIsDarkCountAsNothing(t *testing.T) {
	run := twoPods()
	for i := range run.Readings {
		run.Readings[i].LoadMW, run.Readings[i].BatteryStates = 0, []string{BatteryEmpty}
	}
	got := Summarize(run)
	if got.GPUEnergyKWh != 0 || got.IdleGPUHours != 0 || got.IdleEnergyKWh != 0 || len(got.Workloads) != 0 {
		t.Errorf("summary of a dark run: %+v", got)
	}
}

// A released GPU that goes back to work: the wake is counted from the
// reading at which it first works again to the one at which it enforces
// the limit it was raised to.
func TestSummaryTimesTheWakeOfAReleasedGPU(t *testing.T) {
	run := twoPods()
	// GPU-B's pod is idle at 10:00 and 11:00 and works from 12:00 on. It
	// is released at 10:00, raised to 200 W by the decision of 13:00, and
	// enforces that at 14:00.
	for i := range run.Samples {
		sm := &run.Samples[i]
		if sm.GPU != "GPU-B" {
			continue
		}
		sm.EnforcedLimitMW = 100_000
		if sm.RecordedAt.After(run.Readings[4].RecordedAt) {
			sm.EnforcedLimitMW = 200_000
		}
	}
	run.Decisions = []Decision{
		{ID: 1, GPU: "GPU-B", OldLimitMW: 350_000, NewLimitMW: 100_000, Reason: "idle_release", ReadingID: 1},
		{ID: 2, GPU: "GPU-B", OldLimitMW: 100_000, NewLimitMW: 200_000, Reason: "idle_wake", ReadingID: 4},
		// A raise of a GPU that was never released is no wake.
		{ID: 3, GPU: "GPU-A", OldLimitMW: 100_000, NewLimitMW: 200_000, Reason: "idle_wake", ReadingID: 4},
	}
	s := Summarize(run)
	if s.Wakes != 1 || s.LongestWakeMinutes != 120 || s.LongestWakeWorkload != "demo/train" {
		t.Errorf("wakes = %d, longest %.1f min of %s, want 1 of 120 min of demo/train", s.Wakes, s.LongestWakeMinutes, s.LongestWakeWorkload)
	}
	var out bytes.Buffer
	if err := WriteText(&out, s, time.UTC); err != nil {
		t.Fatal(err)
	}
	if want := "longest wake, site minutes  120.0  of 1, from a released GPU's first work to its raised limit (demo/train)\n"; !strings.HasSuffix(out.String(), want) {
		t.Errorf("the report ends with %q, want %q", out.String()[max(len(out.String())-140, 0):], want)
	}

	// A run with no wake says nothing of one.
	out.Reset()
	if err := WriteText(&out, Summarize(twoPods()), time.UTC); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "longest wake") {
		t.Errorf("a run with no wake:\n%s", out.String())
	}
}
