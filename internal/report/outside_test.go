// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// withBudgets is the hand-worked run with two budgets from outside.
//
// Budget 9, of 700 W from "demo", is received 15 real seconds in, between
// the first reading and the second, and met 4.2 s later. Budget 10, of
// 400 W, takes its place at 85 s, between the fifth good reading and the
// last, and is never met. Every GPU takes 350 W at most.
//
//	reading  site   base + limits  budget from outside
//	1        18:00  850 W          none
//	2        19:00  750 W          9: over
//	3        20:00  550 W          9          dark
//	4        21:00  600 W          9          dark
//	5        22:00  550 W          9
//	6        23:00  550 W          10: over
func withBudgets() *Run {
	real := func(s float64) time.Time { return _real0.Add(time.Duration(s * float64(time.Second))) }
	run := handWorked()
	run.Budgets = []OutsideBudget{
		{ID: 9, BudgetMW: 700_000, Source: "demo", ReceivedAt: real(15), ValidUntil: real(1000), ReplacedAt: real(85), FirstMetAt: real(19.2)},
		{ID: 10, BudgetMW: 400_000, ReceivedAt: real(85), ValidUntil: real(1000)},
	}
	for i := range run.Readings {
		r := &run.Readings[i]
		switch r.ID {
		case 2, 4, 5, 6:
			r.OutsideBudgetID, r.OutsideBudgetMW = ptr(int64(9)), ptr(int64(700_000))
		case 7:
			r.OutsideBudgetID, r.OutsideBudgetMW = ptr(int64(10)), ptr(int64(400_000))
		}
	}
	for _, uuid := range []string{"GPU-A", "GPU-B", "GPU-C"} {
		run.GPUs = append(run.GPUs, GPU{Cluster: "c1", Node: "n1", UUID: uuid, Model: "Test GPU", MinLimitMW: 100_000, MaxLimitMW: 350_000})
	}
	return run
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestSummarizeListsEachBudgetFromOutside(t *testing.T) {
	// Written out and read back, so the numbers are those of the files.
	dir := t.TempDir()
	if err := Write(dir, withBudgets()); err != nil {
		t.Fatal(err)
	}
	run, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := Summarize(run)
	if len(s.Budgets) != 2 {
		t.Fatalf("%d budgets, want 2: %+v", len(s.Budgets), s.Budgets)
	}

	b := s.Budgets[0]
	if b.ID != 9 || b.BudgetMW != 700_000 || b.Source != "demo" || b.Name() != "9 (demo)" {
		t.Errorf("first budget: %+v", b)
	}
	// Received nearest the reading of 19:00, replaced nearest that of
	// 22:00.
	if !b.ReceivedSite.Equal(_site0.Add(time.Hour)) || !b.EndedSite.Equal(_site0.Add(4*time.Hour)) || b.Running {
		t.Errorf("first budget: received %s, ended %s, running %v", b.ReceivedSite, b.EndedSite, b.Running)
	}
	if !b.Met || b.TimeToMeet != 4200*time.Millisecond || b.MetText() != "4.2 s" {
		t.Errorf("first budget: met %v after %s (%s), want after 4.2 s", b.Met, b.TimeToMeet, b.MetText())
	}
	if b.Readings != 4 || b.Over != 1 {
		t.Errorf("first budget: %d over of %d readings, want 1 of 4", b.Over, b.Readings)
	}
	// 19:00 to 20:00: firm 300 W; flexible 100 W and the GPU with no
	// class, 10 W. 22:00 to 23:00: firm 100 W, flexible 50 W; the GPU
	// with no class reports no more. Nothing while dark.
	if !near(b.FirmKWh, 0.4) || !near(b.FlexibleKWh, 0.16) {
		t.Errorf("first budget: firm %v kWh, flexible %v kWh, want 0.4 and 0.16", b.FirmKWh, b.FlexibleKWh)
	}
	// At 350 W each: one firm GPU for two hours, two others for one hour
	// and one for another.
	if !b.FullKnown || !near(b.FirmFullKWh, 0.7) || !near(b.FlexibleFullKWh, 1.05) {
		t.Errorf("first budget: at full power firm %v kWh, flexible %v kWh, want 0.7 and 1.05", b.FirmFullKWh, b.FlexibleFullKWh)
	}
	if pct, ok := b.FirmSharePct(); !ok || !near(pct, 0.4/0.7*100) {
		t.Errorf("first budget: firm share %v, %v", pct, ok)
	}
	if pct, ok := b.FlexibleSharePct(); !ok || !near(pct, 0.16/1.05*100) {
		t.Errorf("first budget: flexible share %v, %v", pct, ok)
	}

	b = s.Budgets[1]
	if b.ID != 10 || b.Name() != "10" || !b.Running || !b.ReceivedSite.Equal(_site0.Add(4*time.Hour)) || !b.EndedSite.Equal(_site0.Add(5*time.Hour)) {
		t.Errorf("second budget: %+v", b)
	}
	if b.Met || b.MetText() != "never met" || b.Readings != 1 || b.Over != 1 {
		t.Errorf("second budget: met %v, %d over of %d, want never met and 1 of 1", b.Met, b.Over, b.Readings)
	}
	// Its one reading is the run's last: no time, no energy, no share.
	if _, ok := b.FirmSharePct(); ok || b.FirmKWh != 0 {
		t.Errorf("second budget: firm %v kWh with a share", b.FirmKWh)
	}

	// The run's own numbers are what they were without the budgets.
	plain := Summarize(handWorked())
	if s.GPUEnergyKWh != plain.GPUEnergyKWh || s.OverBudget != plain.OverBudget || s.BudgetReadings != plain.BudgetReadings ||
		s.LimitChanges != plain.LimitChanges || len(plain.Budgets) != 0 {
		t.Errorf("the budgets changed the run's own numbers: %+v, without them %+v", s, plain)
	}
}

func TestBudgetSharesNeedTheGPUsHighestLimits(t *testing.T) {
	run := withBudgets()
	run.GPUs = run.GPUs[:1]
	b := Summarize(run).Budgets[0]
	if b.FullKnown {
		t.Fatal("the shares are known with the highest limit of one GPU of three")
	}
	if _, ok := b.FirmSharePct(); ok {
		t.Error("a firm share was worked out")
	}
	if !near(b.FirmKWh, 0.4) {
		t.Errorf("firm %v kWh, want 0.4 whatever the limits", b.FirmKWh)
	}
}

func TestABudgetNoReadingWasTakenUnderIsLeftOut(t *testing.T) {
	run := withBudgets()
	run.Budgets = append(run.Budgets, OutsideBudget{ID: 11, BudgetMW: 1, ReceivedAt: _real0.Add(time.Hour), ValidUntil: _real0.Add(2 * time.Hour)})
	if got := Summarize(run).Budgets; len(got) != 2 {
		t.Errorf("%d budgets, want the 2 that readings were taken under", len(got))
	}
}

func TestReportsShowBudgetsFromOutsideOnlyWhenThereAreSome(t *testing.T) {
	var text, plainText, page, plainPage bytes.Buffer
	run := withBudgets()
	if err := WriteText(&text, Summarize(run), run.Meta.Zone()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"budget from outside", "9 (demo)", "2000-03-20 19:00", "2000-03-20 22:00", "700", "4.2 s", "1 of 4", "0.40", "57.1%", "0.16", "15.2%",
		"in force at the end", "never met", "1 of 1",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("the text report lacks %q:\n%s", want, text.String())
		}
	}
	if err := WriteHTML(&page, []*Run{run}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<h3>Budgets from outside</h3>", "<td>9 (demo)</td>", "<td>4.2 s</td>", "<td>1 of 4</td>", "<td>57.1%</td>", "<td>in force at the end</td>"} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("the HTML report lacks %q", want)
		}
	}

	// A run with no budget from outside shows nothing new.
	plain := handWorked()
	if err := WriteText(&plainText, Summarize(plain), plain.Meta.Zone()); err != nil {
		t.Fatal(err)
	}
	if err := WriteHTML(&plainPage, []*Run{plain}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plainText.String(), "outside") || strings.Contains(plainPage.String(), "from outside") {
		t.Errorf("a run with no budget from outside mentions one:\n%s", plainText.String())
	}
}

func TestARunExportedBeforeBudgetsWereKeptLoads(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, withBudgets()); err != nil {
		t.Fatal(err)
	}
	// Such an export has neither file, and no columns for the budget or
	// for the meter that came after it.
	for _, file := range []string{FileGPUs, FileOutsideBudgets} {
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, FileSupplyReadings)
	rows := readCSV(t, path)
	var old bytes.Buffer
	for _, row := range rows {
		old.WriteString(strings.Join(row[:len(row)-4], ",") + "\n")
	}
	if err := os.WriteFile(path, old.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	run, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Budgets) != 0 || len(run.GPUs) != 0 || run.Readings[1].OutsideBudgetID != nil {
		t.Errorf("loaded %d budgets, %d GPUs, reading %+v", len(run.Budgets), len(run.GPUs), run.Readings[1])
	}
	if got := Summarize(run).Budgets; len(got) != 0 {
		t.Errorf("%d budgets in the summary of an old export", len(got))
	}
}

func TestFetchReadsBudgetsAndGPUs(t *testing.T) {
	src := stored(3)
	at := func(s int) *timestamppb.Timestamp { return timestamppb.New(_real0.Add(time.Duration(s) * time.Second)) }
	src.readings[1].OutsideBudgetId, src.readings[1].OutsideBudgetMw = ptr(int64(4)), ptr(int64(2_000_000))
	src.budgets = []*inventoryv1.OutsideBudget{
		{Id: 4, BudgetMw: 2_000_000, Source: "demo", ReceivedAt: at(5), ValidUntil: at(500), ClearedAt: at(15), FirstMetAt: at(9)},
	}
	src.nodes = []*inventoryv1.Node{{
		Info: &inventoryv1.NodeInfo{Cluster: "c1", Name: "n1"},
		Gpus: []*inventoryv1.Gpu{{Info: &inventoryv1.GpuInfo{Uuid: "GPU-A", Model: "Test GPU", MinLimitMw: 100_000, MaxLimitMw: 350_000}}},
	}}
	run, err := Fetch(t.Context(), src, _real0.Add(-time.Minute), _real0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Budgets) != 1 || len(run.GPUs) != 1 {
		t.Fatalf("fetched %d budgets and %d GPUs, want one of each", len(run.Budgets), len(run.GPUs))
	}
	b := run.Budgets[0]
	if b.ID != 4 || b.BudgetMW != 2_000_000 || b.Source != "demo" || !b.ClearedAt.Equal(at(15).AsTime()) || !b.ReplacedAt.IsZero() ||
		!b.FirstMetAt.Equal(at(9).AsTime()) || !b.EndedAt().Equal(at(15).AsTime()) {
		t.Errorf("budget %+v", b)
	}
	if g := run.GPUs[0]; g.UUID != "GPU-A" || g.Node != "n1" || g.MaxLimitMW != 350_000 || g.MinLimitMW != 100_000 {
		t.Errorf("GPU %+v", g)
	}
	if r := run.Readings[1]; r.OutsideBudgetID == nil || *r.OutsideBudgetID != 4 || *r.OutsideBudgetMW != 2_000_000 {
		t.Errorf("reading %+v", r)
	}

	// A later read of the same budget, met and replaced since, stands.
	later := &Run{Budgets: []OutsideBudget{{ID: 4, BudgetMW: 2_000_000, ReplacedAt: at(12).AsTime()}, {ID: 5, BudgetMW: 1}}}
	run.Merge(later)
	if len(run.Budgets) != 2 || run.Budgets[0].ID != 4 || !run.Budgets[0].ReplacedAt.Equal(at(12).AsTime()) || run.Budgets[1].ID != 5 {
		t.Errorf("merged budgets %+v", run.Budgets)
	}
	if len(run.GPUs) != 1 {
		t.Errorf("a later read with no GPUs took the run's away: %d", len(run.GPUs))
	}
}
