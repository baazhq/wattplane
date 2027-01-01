// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

func TestParseWatts(t *testing.T) {
	for in, want := range map[string]int64{
		"2000W": 2_000_000, "2000": 2_000_000, "2000w": 2_000_000, "2.5kW": 2_500_000, "0": 0, "0.5W": 500, "1500 W": 1_500_000,
	} {
		if got, err := parseWatts(in); err != nil || got != want {
			t.Errorf("parseWatts(%q) = %d, %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "W", "two", "NaN", "1e30kW", "10m"} {
		if got, err := parseWatts(in); err == nil {
			t.Errorf("parseWatts(%q) = %d, want an error", in, got)
		}
	}
}

func TestWatts(t *testing.T) {
	for mw, want := range map[int64]string{2_000_000: "2,000 W", 500: "0.5 W", 0: "0 W", 1_234_567_000: "1,234,567 W", 999_000: "999 W"} {
		if got := watts(mw); got != want {
			t.Errorf("watts(%d) = %q, want %q", mw, got, want)
		}
	}
}

func TestPrintBudgetStatus(t *testing.T) {
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	resp := &inventoryv1.GetBudgetStatusResponse{
		CapturedAt: timestamppb.New(at),
		Budget: &inventoryv1.OutsideBudget{
			Id: 3, BudgetMw: 2_000_000, Source: "demo", ReceivedAt: timestamppb.New(at.Add(-time.Minute)),
			ValidUntil: timestamppb.New(at.Add(9 * time.Minute)), FirstMetAt: timestamppb.New(at.Add(-56 * time.Second)),
		},
		DrawMw: 1_900_000, LimitMw: 1_990_000, LowestMw: 1_300_000, Met: true, TimeToMeet: durationpb.New(4200 * time.Millisecond),
	}
	var out strings.Builder
	if err := printBudgetStatus(&out, resp); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`2,000 W`, `budget 3 (from "demo"), until 2026-05-01T12:09:00Z (9m0s left)`, "1,900 W", "1,990 W", "1,300 W",
		"yes", "first met 4.2s after it was received",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "below the lowest") {
		t.Errorf("status says the budget is below the lowest:\n%s", out.String())
	}

	// Below the lowest and not met.
	resp.Budget.BudgetMw, resp.Budget.FirstMetAt, resp.Met, resp.TimeToMeet, resp.BelowLowest = 500_000, nil, false, nil, true
	out.Reset()
	if err := printBudgetStatus(&out, resp); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"500 W", "not met yet", "below the lowest", "nothing is switched off"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}

	// None in force.
	out.Reset()
	if err := printBudgetStatus(&out, &inventoryv1.GetBudgetStatusResponse{CapturedAt: timestamppb.New(at), DrawMw: 3_300_000}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "none in force") || strings.Contains(out.String(), "met") {
		t.Errorf("status with no budget:\n%s", out.String())
	}
}
