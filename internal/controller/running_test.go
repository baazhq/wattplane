// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/decision"
)

// reportingStore is a fleetStore that is also told the settings the
// controller is running with.
type reportingStore struct {
	*fleetStore
	reports []map[string]string
	err     error
}

func (r *reportingStore) ReportRunningSettings(_ context.Context, values map[string]string) error {
	if r.err != nil {
		return r.err
	}
	r.reports = append(r.reports, maps.Clone(values))
	return nil
}

// The controller tells the inventory what it is running with on its first
// tick and when a value changes, and on no other tick.
func TestTheControllerReportsTheSettingsItRunsWith(t *testing.T) {
	s := newIdleSite(t, 3_000, Config{
		PollInterval: 3 * time.Second, StaleAfter: 20 * time.Second, InverterTimeout: 4 * time.Second,
		ReserveMarginPct: 10, NightAllowancePct: 2.5, IdleBelowPct: 5, IdleAfter: 90 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000, MarginMW: 150_500, RaiseCooldown: 2 * time.Second},
	})
	store := &reportingStore{fleetStore: s.store}
	s.srv.inv = store

	s.tick()
	if len(store.reports) != 1 {
		t.Fatalf("%d reports after the first tick, want 1", len(store.reports))
	}
	// What it was started with, written the way settings are stored. No
	// time of day and no held limit: none is in force.
	want := map[string]string{
		"controller.poll_interval":           "3s",
		"controller.supply_stale_after":      "20s",
		"controller.inverter_timeout":        "4s",
		"controller.raise_cooldown":          "2s",
		"controller.margin":                  "150.5",
		"controller.min_raise":               "5",
		"controller.reserve_margin":          "10",
		"controller.night_allowance":         "2.5",
		"controller.idle_release":            "off",
		"controller.idle_below":              "5",
		"controller.idle_after":              "1m30s",
		"controller.outside_budget_required": "off",
	}
	if got := store.reports[0]; !maps.Equal(got, want) {
		t.Errorf("first report:\n got %v\nwant %v", got, want)
	}

	// Nothing changed: nothing more is reported.
	s.tick()
	s.tick()
	if len(store.reports) != 1 {
		t.Fatalf("%d reports with nothing changed, want 1", len(store.reports))
	}

	// Stored settings are in force from the tick that reads them, and
	// reported on it.
	hold, on, timeout := int64(200_000), true, 6*time.Second
	s.store.settings.HoldLimitMW = &hold
	s.store.settings.BatteryUntil = "07:30"
	s.store.settings.IdleRelease = &on
	s.store.settings.InverterTimeout = timeout
	s.tick()
	if len(store.reports) != 2 {
		t.Fatalf("%d reports after a change, want 2", len(store.reports))
	}
	want["controller.hold_limit"], want["controller.battery_until"] = "200", "07:30"
	want["controller.idle_release"], want["controller.inverter_timeout"] = "on", "6s"
	if got := store.reports[1]; !maps.Equal(got, want) {
		t.Errorf("report after the change:\n got %v\nwant %v", got, want)
	}

	// A stored value taken away: the start-up value is back, and reported.
	s.store.settings.HoldLimitMW, s.store.settings.InverterTimeout = nil, 0
	s.tick()
	delete(want, "controller.hold_limit")
	want["controller.inverter_timeout"] = "4s"
	if len(store.reports) != 3 || !maps.Equal(store.reports[2], want) {
		t.Errorf("reports after the hold ended: %v, want a third of %v", store.reports, want)
	}
}

// A report the inventory does not take does not fail the tick, is logged
// once, and is made again until it is taken.
func TestAFailedReportOfRunningSettingsIsTriedAgain(t *testing.T) {
	s := newIdleSite(t, 3_000, Config{})
	store := &reportingStore{fleetStore: s.store, err: errors.New("unimplemented")}
	s.srv.inv = store

	s.tick()
	s.tick()
	if n := strings.Count(s.logs.String(), "did not take the values the controller is running with"); n != 1 {
		t.Errorf("the failing report was logged %d times, want once:\n%s", n, s.logs)
	}
	store.err = nil
	s.tick()
	s.tick()
	if len(store.reports) != 1 {
		t.Errorf("%d reports once the inventory takes them, want 1", len(store.reports))
	}
}
