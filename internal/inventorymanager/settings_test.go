// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// update stores values for settings, given as key, value pairs.
func (h *harness) update(t *testing.T, pairs ...string) []*inventoryv1.Setting {
	t.Helper()
	resp, err := h.sets.UpdateSettings(context.Background(), changes(pairs...))
	if err != nil {
		t.Fatalf("update settings %v: %v", pairs, err)
	}
	return resp.GetSettings()
}

func changes(pairs ...string) *inventoryv1.UpdateSettingsRequest {
	req := &inventoryv1.UpdateSettingsRequest{}
	for i := 0; i < len(pairs); i += 2 {
		req.Changes = append(req.Changes, &inventoryv1.SettingChange{Key: pairs[i], Value: pairs[i+1]})
	}
	return req
}

func byKey(settings []*inventoryv1.Setting) map[string]*inventoryv1.Setting {
	out := make(map[string]*inventoryv1.Setting, len(settings))
	for _, s := range settings {
		out[s.GetKey()] = s
	}
	return out
}

func TestSettingsListEverySettingWithItsDefault(t *testing.T) {
	h := newHarness(t)

	resp, err := h.sets.ListSettings(context.Background(), &inventoryv1.ListSettingsRequest{})
	if err != nil {
		t.Fatalf("list settings: %v", err)
	}
	want := map[string]string{
		"agent.base_power_poll_interval":     "10s",
		"agent.call_timeout":                 "5s",
		"agent.limit_mode":                   "recommend",
		"agent.rediscover_interval":          "30s",
		"agent.report_interval":              "2s",
		"controller.battery_until":           "",
		"controller.hold_limit":              "",
		"controller.idle_after":              "5m0s",
		"controller.idle_below":              "5",
		"controller.idle_release":            "off",
		"controller.inverter_timeout":        "3s",
		"controller.margin":                  "0",
		"controller.min_raise":               "5",
		"controller.night_allowance":         "0",
		"controller.outside_budget_required": "off",
		"controller.poll_interval":           "2s",
		"controller.raise_cooldown":          "2s",
		"controller.ready_by":                "",
		"controller.reserve_margin":          "0",
		"controller.supply_stale_after":      "15s",
		"gpu.safe_limit":                     "0",
		"inventory.limits_valid_for":         "15s",
		"inventory.node_stale_after":         "5s",
		"site.battery_capacity":              "",
		"site.battery_max_discharge":         "",
		"site.battery_reserve":               "",
		"site.breaker_amps":                  "",
		"site.breaker_share":                 "80",
		"site.connection_limit":              "",
		"site.evcc_url":                      "",
		"site.kind":                          "",
		"site.name":                          "",
		"site.other_load_peak":               "0",
		"site.place":                         "",
		"site.pv_peak":                       "",
		"site.rated_ac":                      "",
		"site.source":                        "",
		"site.supply":                        "",
		"site.time_zone":                     "",
		"site.voltage":                       "",
	}
	if len(resp.GetSettings()) != len(want) {
		t.Fatalf("got %d settings, want %d", len(resp.GetSettings()), len(want))
	}
	prev := ""
	for _, s := range resp.GetSettings() {
		if s.GetKey() <= prev {
			t.Errorf("settings are not ordered by key: %s after %s", s.GetKey(), prev)
		}
		prev = s.GetKey()
		if s.GetDefaultValue() != want[s.GetKey()] {
			t.Errorf("%s: default %q, want %q", s.GetKey(), s.GetDefaultValue(), want[s.GetKey()])
		}
		if s.GetValue() != "" || s.GetUpdatedAt() != nil {
			t.Errorf("%s: has a stored value %q before any was stored", s.GetKey(), s.GetValue())
		}
		if s.GetDescription() == "" || s.GetKind() == inventoryv1.SettingKind_SETTING_KIND_UNSPECIFIED {
			t.Errorf("%s: no description or kind", s.GetKey())
		}
		// The inventory manager applies its own three and the safe limit,
		// and battery_until, ready_by, hold_limit and the site's have no flag; agents and the controller keep
		// their flags for the rest.
		own := strings.HasPrefix(s.GetKey(), "inventory.") || strings.HasPrefix(s.GetKey(), "site.") || s.GetKey() == "agent.report_interval" || s.GetKey() == "gpu.safe_limit" ||
			s.GetKey() == "controller.battery_until" || s.GetKey() == "controller.hold_limit" || s.GetKey() == "controller.ready_by"
		if s.GetDefaultFromFlag() == own {
			t.Errorf("%s: default_from_flag = %v", s.GetKey(), s.GetDefaultFromFlag())
		}
	}
}

func TestSettingsAreStoredAndReachAgentsAndTheController(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.register(t, "c1", "node-a", "GPU-1")

	// Nothing stored: the agent is told the report interval and nothing
	// else, and the controller nothing.
	report, err := h.agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-a"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	as := report.GetSettings()
	if as.GetReportInterval().AsDuration() != 2*time.Second || as.GetRediscoverInterval() != nil || as.GetCallTimeout() != nil ||
		as.GetLimitMode() != inventoryv1.LimitMode_LIMIT_MODE_UNSPECIFIED || as.GetSafeLimitMw() != 0 {
		t.Errorf("agent settings with nothing stored: %v", as)
	}
	snap, err := h.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	cs := snap.GetSettings()
	if cs.GetPollInterval() != nil || cs.GetSupplyStaleAfter() != nil || cs.GetInverterTimeout() != nil ||
		cs.GetRaiseCooldown() != nil || cs.MarginMw != nil || cs.MinRaiseMw != nil || cs.GetSafeLimitMw() != 0 ||
		cs.IdleRelease != nil || cs.IdleBelowPct != nil || cs.GetIdleAfter() != nil {
		t.Errorf("controller settings with nothing stored: %v", cs)
	}

	h.clock.Advance(time.Minute)
	after := byKey(h.update(t,
		"agent.report_interval", "1000ms",
		"agent.rediscover_interval", "1m",
		"agent.call_timeout", "3s",
		"agent.limit_mode", "autonomous",
		"gpu.safe_limit", "150.5",
		"controller.poll_interval", "1s",
		"controller.supply_stale_after", "20s",
		"controller.inverter_timeout", "2s",
		"controller.raise_cooldown", "0s",
		"controller.margin", "250",
		"controller.min_raise", "10",
	))
	// Values are stored in one form, whatever form they were written in.
	if got := after["agent.report_interval"]; got.GetValue() != "1s" || !got.GetUpdatedAt().AsTime().Equal(_t0.Add(time.Minute)) {
		t.Errorf("stored report interval: %v", got)
	}
	if got := after["inventory.node_stale_after"]; got.GetValue() != "" {
		t.Errorf("a setting that was not changed has a stored value: %v", got)
	}

	// The next answers carry the new values: no restart, no new call.
	register, err := h.agent.RegisterNode(ctx, &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{Cluster: "c1", Name: "node-a"},
		Gpus: []*inventoryv1.GpuInfo{gpuInfo("GPU-1", 0)},
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	report, err = h.agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-a"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if register.GetReportInterval().AsDuration() != time.Second {
		t.Errorf("report interval at registration: %s, want 1s", register.GetReportInterval().AsDuration())
	}
	for name, as := range map[string]*inventoryv1.AgentSettings{"register": register.GetSettings(), "report": report.GetSettings()} {
		if as.GetReportInterval().AsDuration() != time.Second || as.GetRediscoverInterval().AsDuration() != time.Minute ||
			as.GetCallTimeout().AsDuration() != 3*time.Second ||
			as.GetLimitMode() != inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS || as.GetSafeLimitMw() != 150_500 {
			t.Errorf("agent settings in the answer to %s: %v", name, as)
		}
	}
	// The third mode reaches the agents as the other two do.
	h.update(t, "agent.limit_mode", "restore")
	report, err = h.agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-a"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if got := report.GetSettings().GetLimitMode(); got != inventoryv1.LimitMode_LIMIT_MODE_RESTORE {
		t.Errorf("limit mode in the answer with restore stored: got %v", got)
	}
	snap, err = h.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	cs = snap.GetSettings()
	if cs.GetPollInterval().AsDuration() != time.Second || cs.GetSupplyStaleAfter().AsDuration() != 20*time.Second ||
		cs.GetInverterTimeout().AsDuration() != 2*time.Second ||
		cs.GetRaiseCooldown() == nil || cs.GetRaiseCooldown().AsDuration() != 0 ||
		cs.GetMarginMw() != 250_000 || cs.GetMinRaiseMw() != 10_000 || cs.GetSafeLimitMw() != 150_500 {
		t.Errorf("controller settings: %v", cs)
	}

	// An empty value removes the stored one: the default is back.
	after = byKey(h.update(t, "agent.report_interval", "", "controller.margin", ""))
	if got := after["agent.report_interval"]; got.GetValue() != "" || got.GetUpdatedAt() != nil {
		t.Errorf("report interval after its value was removed: %v", got)
	}
	report, err = h.agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-a"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if got := report.GetSettings().GetReportInterval().AsDuration(); got != 2*time.Second {
		t.Errorf("report interval after its value was removed: %s, want 2s", got)
	}
	snap, err = h.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if snap.GetSettings().MarginMw != nil {
		t.Errorf("margin after its value was removed: %d", snap.GetSettings().GetMarginMw())
	}
}

func TestSettingsChangeTheStaleWindowAndTheLifetimeOfLimits(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.register(t, "c1", "node-a", "GPU-1")
	if _, err := h.control.RecordSupplyReading(ctx, &inventoryv1.RecordSupplyReadingRequest{
		Reading: &inventoryv1.SupplyReading{ReadAt: timestamppb.New(h.clock.Now()), Error: "no inverter in this test"},
	}); err != nil {
		t.Fatalf("record supply reading: %v", err)
	}

	// 10 s on, the node is stale by the default of 5 s, and 5 s of the
	// default 15 s of the limits are left.
	h.clock.Advance(10 * time.Second)
	nodes, err := h.query.ListNodes(ctx, &inventoryv1.ListNodesRequest{})
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if got := nodes.GetNodes()[0].GetStatus(); got != inventoryv1.NodeStatus_NODE_STATUS_STALE {
		t.Errorf("node status by the default window: %s, want stale", got)
	}

	h.update(t, "inventory.node_stale_after", "30s", "inventory.limits_valid_for", "1m")
	nodes, err = h.query.ListNodes(ctx, &inventoryv1.ListNodesRequest{})
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if got := nodes.GetNodes()[0].GetStatus(); got != inventoryv1.NodeStatus_NODE_STATUS_LIVE {
		t.Errorf("node status by a window of 30 s: %s, want live", got)
	}
	report, err := h.agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-a"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if got := report.GetLimitsValidFor().AsDuration(); got != 50*time.Second {
		t.Errorf("limits valid for %s, want 50s of the 1m", got)
	}

	h.update(t, "inventory.limits_valid_for", "8s")
	report, err = h.agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-a"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if got := report.GetLimitsValidFor().AsDuration(); got != 0 {
		t.Errorf("limits valid for %s, want 0: 10 s have passed of 8 s", got)
	}
}

func TestSettingsThatAreNotAcceptedChangeNothing(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	for name, tc := range map[string]struct {
		pairs []string
		want  string
	}{
		"no change":          {nil, "at least one"},
		"unknown key":        {[]string{"agent.colour", "blue"}, "no such setting"},
		"same key twice":     {[]string{"gpu.safe_limit", "100", "gpu.safe_limit", "120"}, "changed twice"},
		"not a duration":     {[]string{"agent.report_interval", "fast"}, "not a duration"},
		"number, no unit":    {[]string{"agent.report_interval", "2"}, "not a duration"},
		"too short":          {[]string{"agent.report_interval", "1ms"}, "below the lowest"},
		"too long":           {[]string{"agent.report_interval", "2h"}, "above the highest"},
		"not a power":        {[]string{"gpu.safe_limit", "a lot"}, "not a power"},
		"negative power":     {[]string{"gpu.safe_limit", "-5"}, "below the lowest"},
		"not a mode":         {[]string{"agent.limit_mode", "manual"}, "not one of"},
		"stale under report": {[]string{"inventory.node_stale_after", "1s"}, "must be longer than agent.report_interval"},
		"limits under report": {
			[]string{"agent.report_interval", "20s", "inventory.node_stale_after", "1m"},
			"inventory.limits_valid_for (15s) must be longer than agent.report_interval (20s)",
		},
		"limits under poll": {[]string{"controller.poll_interval", "30s"}, "must be longer than controller.poll_interval"},
		// The first change is fine; the second fails the whole call.
		"one good, one bad": {[]string{"gpu.safe_limit", "100", "agent.call_timeout", "0s"}, "below the lowest"},
	} {
		_, err := h.sets.UpdateSettings(ctx, changes(tc.pairs...))
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), tc.want) {
			t.Errorf("%s: got %v, want InvalidArgument with %q", name, err, tc.want)
		}
	}

	resp, err := h.sets.ListSettings(ctx, &inventoryv1.ListSettingsRequest{})
	if err != nil {
		t.Fatalf("list settings: %v", err)
	}
	for _, s := range resp.GetSettings() {
		if s.GetValue() != "" {
			t.Errorf("%s: stored %q by a call that failed", s.GetKey(), s.GetValue())
		}
	}

	// Values that fit together only as a pair go through in one call.
	h.update(t, "agent.report_interval", "20s", "inventory.node_stale_after", "1m", "inventory.limits_valid_for", "2m")
}

func TestBatteryUntilIsATimeOfDayTheControllerIsSent(t *testing.T) {
	h := newHarness(t)

	// Nothing stored: the controller is sent none.
	if got := h.snapshot(t).GetSettings().GetBatteryUntil(); got != "" {
		t.Errorf("battery_until with nothing stored: %q", got)
	}

	// A stored value is kept as HH:MM and sent with every snapshot.
	after := byKey(h.update(t, "controller.battery_until", "7:30"))
	if s := after["controller.battery_until"]; s.GetValue() != "07:30" ||
		s.GetKind() != inventoryv1.SettingKind_SETTING_KIND_TIME_OF_DAY || s.GetDefaultValue() != "" {
		t.Errorf("stored: %v", s)
	}
	if got := h.snapshot(t).GetSettings().GetBatteryUntil(); got != "07:30" {
		t.Errorf("battery_until sent to the controller: %q, want 07:30", got)
	}

	// What is not a time of day is turned down, and the stored value stays.
	for _, bad := range []string{"24:00", "07:60", "0730", "7.5", "07:30:00", "morning"} {
		_, err := h.sets.UpdateSettings(context.Background(), &inventoryv1.UpdateSettingsRequest{
			Changes: []*inventoryv1.SettingChange{{Key: "controller.battery_until", Value: bad}},
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("battery_until=%q: %v, want InvalidArgument", bad, err)
		}
	}
	if got := h.snapshot(t).GetSettings().GetBatteryUntil(); got != "07:30" {
		t.Errorf("battery_until after bad values: %q, want 07:30", got)
	}

	// Removed: none is sent again.
	h.update(t, "controller.battery_until", "")
	if got := h.snapshot(t).GetSettings().GetBatteryUntil(); got != "" {
		t.Errorf("battery_until after it was removed: %q", got)
	}
}

func TestHoldLimitIsSentToTheControllerOnlyWhenStored(t *testing.T) {
	h := newHarness(t)
	if got := h.snapshot(t).GetSettings(); got.HoldLimitMw != nil {
		t.Errorf("hold_limit with nothing stored: %d", got.GetHoldLimitMw())
	}
	after := byKey(h.update(t, "controller.hold_limit", "350"))
	if s := after["controller.hold_limit"]; s.GetValue() != "350" || s.GetDefaultValue() != "" || s.GetMinValue() != "1" {
		t.Errorf("stored: %v", s)
	}
	if got := h.snapshot(t).GetSettings(); got.HoldLimitMw == nil || got.GetHoldLimitMw() != 350_000 {
		t.Errorf("hold_limit sent to the controller: %v, want 350000 mW", got)
	}
	_, err := h.sets.UpdateSettings(context.Background(), &inventoryv1.UpdateSettingsRequest{
		Changes: []*inventoryv1.SettingChange{{Key: "controller.hold_limit", Value: "0"}},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("hold_limit=0: %v, want InvalidArgument", err)
	}
	h.update(t, "controller.hold_limit", "")
	if got := h.snapshot(t).GetSettings(); got.HoldLimitMw != nil {
		t.Errorf("hold_limit after it was removed: %d", got.GetHoldLimitMw())
	}
}

func TestReserveMarginIsPointsOfChargeTheControllerIsSent(t *testing.T) {
	h := newHarness(t)

	// Nothing stored: the controller is sent none, and keeps the value of
	// its config file.
	if got := h.snapshot(t).GetSettings().ReserveMarginPct; got != nil {
		t.Errorf("reserve_margin_pct with nothing stored: %v", *got)
	}

	after := byKey(h.update(t, "controller.reserve_margin", "10.0"))
	if s := after["controller.reserve_margin"]; s.GetValue() != "10" ||
		s.GetKind() != inventoryv1.SettingKind_SETTING_KIND_PERCENT || s.GetDefaultValue() != "0" || !s.GetDefaultFromFlag() ||
		s.GetMinValue() != "0" || s.GetMaxValue() != "30" {
		t.Errorf("stored: %v", s)
	}
	if got := h.snapshot(t).GetSettings().ReserveMarginPct; got == nil || *got != 10 {
		t.Errorf("reserve_margin_pct sent to the controller: %v, want 10", got)
	}

	// A stored zero is a value: it takes the place of the config file's.
	h.update(t, "controller.reserve_margin", "0")
	if got := h.snapshot(t).GetSettings().ReserveMarginPct; got == nil || *got != 0 {
		t.Errorf("reserve_margin_pct after 0 was stored: %v, want 0", got)
	}
	h.update(t, "controller.reserve_margin", "2.5")

	// Out of 0 to 30, or not a number: turned down, and the stored value
	// stays.
	for _, bad := range []string{"-1", "30.5", "100", "ten", "NaN", "10%"} {
		_, err := h.sets.UpdateSettings(context.Background(), &inventoryv1.UpdateSettingsRequest{
			Changes: []*inventoryv1.SettingChange{{Key: "controller.reserve_margin", Value: bad}},
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("reserve_margin=%q: %v, want InvalidArgument", bad, err)
		}
	}
	if got := h.snapshot(t).GetSettings().ReserveMarginPct; got == nil || *got != 2.5 {
		t.Errorf("reserve_margin_pct after bad values: %v, want 2.5", got)
	}

	h.update(t, "controller.reserve_margin", "")
	if got := h.snapshot(t).GetSettings().ReserveMarginPct; got != nil {
		t.Errorf("reserve_margin_pct after it was removed: %v", *got)
	}
}

func TestReadyByMustBeAnHourAfterBatteryUntilOnTheClock(t *testing.T) {
	h := newHarness(t)
	set := func(pairs ...string) error {
		req := &inventoryv1.UpdateSettingsRequest{}
		for i := 0; i < len(pairs); i += 2 {
			req.Changes = append(req.Changes, &inventoryv1.SettingChange{Key: pairs[i], Value: pairs[i+1]})
		}
		_, err := h.sets.UpdateSettings(context.Background(), req)
		return err
	}
	sent := func() (until, ready string) {
		s := h.snapshot(t).GetSettings()
		return s.GetBatteryUntil(), s.GetReadyBy()
	}

	// Without battery_until it does nothing, so any time of day is taken.
	if err := set("controller.ready_by", "3:00"); err != nil {
		t.Fatalf("ready_by alone: %v", err)
	}
	if _, ready := sent(); ready != "03:00" {
		t.Errorf("ready_by sent to the controller: %q, want 03:00", ready)
	}
	// With it, ready_by must be at least an hour later on the clock.
	if err := set("controller.battery_until", "07:30"); status.Code(err) != codes.InvalidArgument {
		t.Errorf("battery_until 07:30 with ready_by 03:00: %v, want InvalidArgument", err)
	}
	if err := set("controller.battery_until", "07:30", "controller.ready_by", "14:30"); err != nil {
		t.Fatalf("both, seven hours apart: %v", err)
	}
	for _, bad := range []string{"07:30", "08:29", "07:00", "00:00", "25:00", "noon"} {
		if err := set("controller.ready_by", bad); status.Code(err) != codes.InvalidArgument {
			t.Errorf("ready_by=%q with battery_until 07:30: %v, want InvalidArgument", bad, err)
		}
	}
	// A battery_until moved to within the hour is turned down too.
	if err := set("controller.battery_until", "13:45"); status.Code(err) != codes.InvalidArgument {
		t.Errorf("battery_until 13:45 with ready_by 14:30: %v, want InvalidArgument", err)
	}
	if until, ready := sent(); until != "07:30" || ready != "14:30" {
		t.Errorf("after bad values: battery_until %q, ready_by %q; want 07:30 and 14:30", until, ready)
	}
	// Exactly an hour is enough.
	if err := set("controller.ready_by", "08:30"); err != nil {
		t.Errorf("ready_by an hour after battery_until: %v", err)
	}

	// battery_until can be removed and ready_by left: it does nothing then.
	if err := set("controller.battery_until", ""); err != nil {
		t.Fatalf("remove battery_until: %v", err)
	}
	if err := set("controller.ready_by", ""); err != nil {
		t.Fatalf("remove ready_by: %v", err)
	}
	if until, ready := sent(); until != "" || ready != "" {
		t.Errorf("after both were removed: battery_until %q, ready_by %q", until, ready)
	}
}

func TestNightAllowanceIsAPercentageTheControllerIsSent(t *testing.T) {
	h := newHarness(t)
	if got := h.snapshot(t).GetSettings().NightAllowancePct; got != nil {
		t.Errorf("night_allowance_pct with nothing stored: %v", *got)
	}
	after := byKey(h.update(t, "controller.night_allowance", "10"))
	if s := after["controller.night_allowance"]; s.GetValue() != "10" || s.GetKind() != inventoryv1.SettingKind_SETTING_KIND_PERCENT ||
		!s.GetDefaultFromFlag() || s.GetMinValue() != "0" || s.GetMaxValue() != "50" {
		t.Errorf("stored: %v", s)
	}
	if got := h.snapshot(t).GetSettings().NightAllowancePct; got == nil || *got != 10 {
		t.Errorf("night_allowance_pct sent to the controller: %v, want 10", got)
	}
	for _, bad := range []string{"-1", "50.5", "much"} {
		_, err := h.sets.UpdateSettings(context.Background(), &inventoryv1.UpdateSettingsRequest{
			Changes: []*inventoryv1.SettingChange{{Key: "controller.night_allowance", Value: bad}},
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("night_allowance=%q: %v, want InvalidArgument", bad, err)
		}
	}
	h.update(t, "controller.night_allowance", "")
	if got := h.snapshot(t).GetSettings().NightAllowancePct; got != nil {
		t.Errorf("night_allowance_pct after it was removed: %v", *got)
	}
}

func TestSiteNameAndSizesAreStoredAsGiven(t *testing.T) {
	h := newHarness(t)
	after := byKey(h.update(t,
		"site.name", "North yard, rack 2", "site.pv_peak", "10000", "site.rated_ac", "5000",
		"site.battery_capacity", "32000.5", "site.battery_reserve", "0"))
	want := map[string]struct {
		value string
		kind  inventoryv1.SettingKind
	}{
		"site.name":             {"North yard, rack 2", inventoryv1.SettingKind_SETTING_KIND_TEXT},
		"site.pv_peak":          {"10000", inventoryv1.SettingKind_SETTING_KIND_WATTS},
		"site.rated_ac":         {"5000", inventoryv1.SettingKind_SETTING_KIND_WATTS},
		"site.battery_capacity": {"32000.5", inventoryv1.SettingKind_SETTING_KIND_WATT_HOURS},
		"site.battery_reserve":  {"0", inventoryv1.SettingKind_SETTING_KIND_PERCENT},
	}
	for key, w := range want {
		if s := after[key]; s.GetValue() != w.value || s.GetKind() != w.kind || s.GetDefaultFromFlag() {
			t.Errorf("%s: stored %v, want %q of kind %s", key, s, w.value, w.kind)
		}
	}
	if s := after["site.pv_peak"]; s.GetMinValue() != "0" || !s.GetMinExclusive() {
		t.Errorf("site.pv_peak: range %q exclusive %v, want above 0", s.GetMinValue(), s.GetMinExclusive())
	}
	if s := after["site.battery_reserve"]; s.GetMaxValue() != "50" || s.GetMinExclusive() {
		t.Errorf("site.battery_reserve: range %q to %q exclusive %v, want 0 to 50", s.GetMinValue(), s.GetMaxValue(), s.GetMinExclusive())
	}

	for name, tc := range map[string]struct{ key, value, want string }{
		"no sun":            {"site.pv_peak", "0", "not above 0 W"},
		"no inverter":       {"site.rated_ac", "-1", "not above 0 W"},
		"no battery":        {"site.battery_capacity", "0", "not above 0 Wh"},
		"battery in words":  {"site.battery_capacity", "big", "not an amount of energy"},
		"reserve too high":  {"site.battery_reserve", "50.5", "above the highest"},
		"reserve negative":  {"site.battery_reserve", "-1", "below the lowest"},
		"name with a space": {"site.name", " North", "starts or ends with a space"},
		"name on two lines": {"site.name", "North\nSouth", "control character"},
		"name too long":     {"site.name", strings.Repeat("é", 61), "longer than 60 characters"},
	} {
		_, err := h.sets.UpdateSettings(context.Background(), changes(tc.key, tc.value))
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), tc.want) {
			t.Errorf("%s: got %v, want InvalidArgument with %q", name, err, tc.want)
		}
	}
	// Sixty characters is the most, counted as characters, not bytes.
	h.update(t, "site.name", strings.Repeat("é", 60))
	if got := byKey(h.update(t, "site.name", ""))["site.name"].GetValue(); got != "" {
		t.Errorf("site.name after it was removed: %q", got)
	}
}

// The three idle settings are stored in one form, reach the controller with
// the next snapshot, and go back to the controller's own when removed.
func TestIdleSettingsAreStoredAndReachTheController(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	after := byKey(h.update(t,
		"controller.idle_release", "on",
		"controller.idle_below", "2.50",
		"controller.idle_after", "90s",
	))
	if after["controller.idle_release"].GetValue() != "on" || after["controller.idle_below"].GetValue() != "2.5" ||
		after["controller.idle_after"].GetValue() != "1m30s" {
		t.Errorf("stored: release %q, below %q, after %q", after["controller.idle_release"].GetValue(),
			after["controller.idle_below"].GetValue(), after["controller.idle_after"].GetValue())
	}
	if got := after["controller.idle_release"]; got.GetKind() != inventoryv1.SettingKind_SETTING_KIND_CHOICE ||
		len(got.GetChoices()) != 2 || got.GetChoices()[0] != "off" || got.GetChoices()[1] != "on" {
		t.Errorf("idle_release: kind %s with choices %v, want a choice of off and on", got.GetKind(), got.GetChoices())
	}
	snap, err := h.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	cs := snap.GetSettings()
	if !cs.GetIdleRelease() || cs.GetIdleBelowPct() != 2.5 || cs.GetIdleAfter().AsDuration() != 90*time.Second {
		t.Errorf("controller settings: %v, want idle release on, below 2.5%%, after 90s", cs)
	}

	// "off" stored is sent as off, not left out: it wins over a
	// controller started with idle release on.
	h.update(t, "controller.idle_release", "off", "controller.idle_below", "", "controller.idle_after", "")
	snap, err = h.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	cs = snap.GetSettings()
	if cs.IdleRelease == nil || cs.GetIdleRelease() || cs.IdleBelowPct != nil || cs.GetIdleAfter() != nil {
		t.Errorf("controller settings: %v, want idle release off and the other two unset", cs)
	}

	for value, key := range map[string]string{"yes": "controller.idle_release", "101": "controller.idle_below", "-1s": "controller.idle_after"} {
		_, err := h.sets.UpdateSettings(ctx, &inventoryv1.UpdateSettingsRequest{
			Changes: []*inventoryv1.SettingChange{{Key: key, Value: value}},
		})
		if err == nil {
			t.Errorf("%s = %q was stored, want it refused", key, value)
		}
	}
}

func running(pairs ...string) *inventoryv1.ReportRunningSettingsRequest {
	req := &inventoryv1.ReportRunningSettingsRequest{}
	for i := 0; i < len(pairs); i += 2 {
		req.Settings = append(req.Settings, &inventoryv1.RunningSetting{Key: pairs[i], Value: pairs[i+1]})
	}
	return req
}

// What the controller reports it is running with is listed with each
// setting, and a later report takes the place of the one before.
func TestListSettingsShowsWhatTheControllerRunsWith(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	list := func() map[string]*inventoryv1.Setting {
		t.Helper()
		resp, err := h.sets.ListSettings(ctx, &inventoryv1.ListSettingsRequest{})
		if err != nil {
			t.Fatalf("list settings: %v", err)
		}
		return byKey(resp.GetSettings())
	}

	// Before any report: the controller's values are not known, the
	// inventory manager's own are.
	before := list()
	if s := before["controller.reserve_margin"]; s.GetRunningValue() != "" || s.GetRunningReportedAt() != nil {
		t.Errorf("reserve_margin before a report: running %q at %v", s.GetRunningValue(), s.GetRunningReportedAt())
	}
	for key, want := range map[string]string{"agent.report_interval": "2s", "inventory.node_stale_after": "5s", "inventory.limits_valid_for": "15s", "gpu.safe_limit": "0"} {
		if s := before[key]; s.GetRunningValue() != want || s.GetRunningReportedAt() != nil || s.GetDefaultFromConfig() {
			t.Errorf("%s: running %q at %v, from config %v; want %q", key, s.GetRunningValue(), s.GetRunningReportedAt(), s.GetDefaultFromConfig(), want)
		}
	}
	// A setting with no default, and the agents' own, have none.
	for _, key := range []string{"site.name", "controller.hold_limit", "agent.call_timeout"} {
		if s := before[key]; s.GetRunningValue() != "" {
			t.Errorf("%s: running %q, want none", key, s.GetRunningValue())
		}
	}

	_, err := h.control.ReportRunningSettings(ctx, running(
		"controller.reserve_margin", "10.0", "controller.poll_interval", "2s", "controller.hold_limit", "200",
		// Below the lowest a person may store: still what it runs with.
		"controller.inverter_timeout", "50ms",
		// With no value in force, not the controller's, and unknown here.
		"controller.battery_until", "", "agent.call_timeout", "9s", "controller.of_a_later_version", "1",
	))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	first := h.clock.Now()
	after := list()
	for key, want := range map[string]string{
		"controller.reserve_margin": "10", "controller.poll_interval": "2s", "controller.hold_limit": "200", "controller.inverter_timeout": "50ms",
		"controller.battery_until": "", "agent.call_timeout": "", "controller.idle_after": "",
	} {
		s := after[key]
		if s.GetRunningValue() != want {
			t.Errorf("%s: running %q, want %q", key, s.GetRunningValue(), want)
		}
		if at := s.GetRunningReportedAt(); (want != "") != (at != nil) || (at != nil && !at.AsTime().Equal(first)) {
			t.Errorf("%s: reported at %v, want %v only with a value", key, at, first)
		}
		if s.GetValue() != "" || s.GetUpdatedAt() != nil {
			t.Errorf("%s: a report stored the value %q", key, s.GetValue())
		}
	}

	// The next report: one value changed, one the same, one gone.
	h.clock.Advance(time.Minute)
	if _, err := h.control.ReportRunningSettings(ctx, running("controller.reserve_margin", "12", "controller.poll_interval", "2s")); err != nil {
		t.Fatalf("second report: %v", err)
	}
	after = list()
	if s := after["controller.reserve_margin"]; s.GetRunningValue() != "12" || !s.GetRunningReportedAt().AsTime().Equal(h.clock.Now()) {
		t.Errorf("reserve_margin after the change: %q at %v", s.GetRunningValue(), s.GetRunningReportedAt().AsTime())
	}
	if s := after["controller.poll_interval"]; s.GetRunningValue() != "2s" || !s.GetRunningReportedAt().AsTime().Equal(first) {
		t.Errorf("poll_interval, not changed: %q at %v, want since %v", s.GetRunningValue(), s.GetRunningReportedAt().AsTime(), first)
	}
	if s := after["controller.hold_limit"]; s.GetRunningValue() != "" || s.GetRunningReportedAt() != nil {
		t.Errorf("hold_limit, left out: still running %q", s.GetRunningValue())
	}

	// The inventory manager's own follow a stored value at once.
	resp, err := h.sets.UpdateSettings(ctx, changes("inventory.node_stale_after", "9s"))
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if s := byKey(resp.GetSettings())["inventory.node_stale_after"]; s.GetRunningValue() != "9s" || s.GetDefaultValue() != "5s" {
		t.Errorf("node_stale_after stored: running %q, default %q", s.GetRunningValue(), s.GetDefaultValue())
	}
	if s := byKey(resp.GetSettings())["controller.reserve_margin"]; s.GetRunningValue() != "12" {
		t.Errorf("UpdateSettings lists reserve_margin running %q, want 12", s.GetRunningValue())
	}

	for name, req := range map[string]*inventoryv1.ReportRunningSettingsRequest{
		"a key twice":   running("controller.margin", "1", "controller.margin", "2"),
		"a long value":  running("controller.margin", strings.Repeat("9", 65)),
		"a second line": running("controller.margin", "1\n2"),
	} {
		if _, err := h.control.ReportRunningSettings(ctx, req); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v, want INVALID_ARGUMENT", name, err)
		}
	}
	if s := list()["controller.reserve_margin"]; s.GetRunningValue() != "12" {
		t.Errorf("a refused report changed reserve_margin to %q", s.GetRunningValue())
	}
}

func TestSiteKindAndConnectionLimitAreStoredAndTheLimitReachesTheController(t *testing.T) {
	h := newHarness(t)

	// Nothing stored: no kind, which is a solar and battery site, and no
	// limit for the controller.
	if cs := h.snapshot(t).GetSettings(); cs.ConnectionLimitMw != nil {
		t.Errorf("controller settings with nothing stored: connection limit %d", cs.GetConnectionLimitMw())
	}

	after := byKey(h.update(t, "site.kind", "grid", "site.connection_limit", "3000", "site.other_load_peak", "4000.5"))
	for key, want := range map[string]string{"site.kind": "grid", "site.connection_limit": "3000", "site.other_load_peak": "4000.5"} {
		if got := after[key].GetValue(); got != want {
			t.Errorf("%s: stored %q, want %q", key, got, want)
		}
	}
	if s := after["site.kind"]; s.GetKind() != inventoryv1.SettingKind_SETTING_KIND_CHOICE || !slices.Equal(s.GetChoices(), []string{"grid", "solar_battery"}) {
		t.Errorf("site.kind: kind %s, choices %q", s.GetKind(), s.GetChoices())
	}
	if s := after["site.connection_limit"]; s.GetMinValue() != "0" || !s.GetMinExclusive() {
		t.Errorf("site.connection_limit: range %q exclusive %v, want above 0", s.GetMinValue(), s.GetMinExclusive())
	}
	if cs := h.snapshot(t).GetSettings(); cs.ConnectionLimitMw == nil || cs.GetConnectionLimitMw() != 3_000_000 {
		t.Errorf("controller settings: connection limit %v, want 3,000,000 mW", cs.ConnectionLimitMw)
	}

	ctx := context.Background()
	for name, tc := range map[string]struct{ key, value, want string }{
		"no such kind":      {"site.kind", "wind", "is not one of"},
		"no connection":     {"site.connection_limit", "0", "not above 0 W"},
		"negative limit":    {"site.connection_limit", "-5", "not above 0 W"},
		"negative peak":     {"site.other_load_peak", "-1", "below the lowest value"},
		"peak not a number": {"site.other_load_peak", "lots", "not a power in watts"},
	} {
		_, err := h.sets.UpdateSettings(ctx, changes(tc.key, tc.value))
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), tc.want) {
			t.Errorf("%s: err = %v, want InvalidArgument naming %q", name, err, tc.want)
		}
	}

	// Back to a solar and battery site: the limit stays stored, and is
	// sent, since the controller goes by the device it reads.
	h.update(t, "site.kind", "solar_battery")
	if cs := h.snapshot(t).GetSettings(); cs.GetConnectionLimitMw() != 3_000_000 {
		t.Errorf("after the kind changed: connection limit %d, want it kept", cs.GetConnectionLimitMw())
	}
	// Taken away: the controller is sent none.
	h.update(t, "site.connection_limit", "", "site.other_load_peak", "0")
	if cs := h.snapshot(t).GetSettings(); cs.ConnectionLimitMw != nil {
		t.Errorf("after the limit was removed: connection limit %d, want none", cs.GetConnectionLimitMw())
	}
}

// The place of a site, and what a room's or a venue's limit is worked out
// from, are stored for the console. The controller is sent none of them.
func TestSitePlaceSettingsAreStoredAndChecked(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	before := h.snapshot(t).GetSettings()

	after := byKey(h.update(t, "site.place", "room", "site.breaker_amps", "16", "site.voltage", "230",
		"site.supply", "single_phase", "site.breaker_share", "80"))
	for key, want := range map[string]string{
		"site.place": "room", "site.breaker_amps": "16", "site.voltage": "230", "site.supply": "single_phase", "site.breaker_share": "80",
	} {
		if got := after[key].GetValue(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if s := after["site.place"]; !slices.Equal(s.GetChoices(), []string{"rack", "room", "shared", "solar_battery", "venue"}) {
		t.Errorf("site.place: choices %q", s.GetChoices())
	}
	if s := after["site.breaker_amps"]; s.GetKind() != inventoryv1.SettingKind_SETTING_KIND_NUMBER || s.GetMinValue() != "0" || !s.GetMinExclusive() {
		t.Errorf("site.breaker_amps: kind %s, range %q exclusive %v, want a number above 0", s.GetKind(), s.GetMinValue(), s.GetMinExclusive())
	}
	if !proto.Equal(h.snapshot(t).GetSettings(), before) {
		t.Errorf("the controller's settings changed with the place:\n got %v\nwant %v", h.snapshot(t).GetSettings(), before)
	}

	for name, tc := range map[string]struct{ key, value, want string }{
		"no such place":     {"site.place", "garage", "is not one of"},
		"no amps":           {"site.breaker_amps", "0", "not above 0"},
		"negative amps":     {"site.breaker_amps", "-16", "not above 0"},
		"amps not a number": {"site.breaker_amps", "sixteen", "is not a number"},
		"no volts":          {"site.voltage", "0", "not above 0"},
		"no such supply":    {"site.supply", "two_phase", "is not one of"},
		"no share":          {"site.breaker_share", "0", "below the lowest value"},
		"too large a share": {"site.breaker_share", "101", "above the highest value"},
	} {
		_, err := h.sets.UpdateSettings(ctx, changes(tc.key, tc.value))
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), tc.want) {
			t.Errorf("%s: err = %v, want InvalidArgument naming %q", name, err, tc.want)
		}
	}
}

// The console's Settings page shows each setting's description, so a
// description says nothing the console's pages no longer say.
func TestSettingDescriptionsKeepToTheConsolesWords(t *testing.T) {
	h := newHarness(t)

	resp, err := h.sets.ListSettings(context.Background(), &inventoryv1.ListSettingsRequest{})
	if err != nil {
		t.Fatalf("list settings: %v", err)
	}
	old := []string{
		"other load", "left for compute", "at that moment", "readings over", "spell", "budget from outside", "spare power",
		"without power", "dark for", "where are your gpus", "shared connection", "connection limit",
	}
	for _, s := range resp.GetSettings() {
		for _, word := range old {
			if strings.Contains(strings.ToLower(s.GetDescription()), word) {
				t.Errorf("the description of %s says %q: %s", s.GetKey(), word, s.GetDescription())
			}
		}
	}
}
