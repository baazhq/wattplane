// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// describedSettings is settings as a real inventory manager lists them,
// one of each kind and of each place a value comes from. "future.knob" is
// one the console has never heard of.
func describedSettings() []*inventoryv1.Setting {
	duration, watts := inventoryv1.SettingKind_SETTING_KIND_DURATION, inventoryv1.SettingKind_SETTING_KIND_WATTS
	percent, choice := inventoryv1.SettingKind_SETTING_KIND_PERCENT, inventoryv1.SettingKind_SETTING_KIND_CHOICE
	clock := inventoryv1.SettingKind_SETTING_KIND_TIME_OF_DAY
	reported := timestamppb.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC))
	return []*inventoryv1.Setting{
		// The agents' own: nobody has reported them.
		{Key: "agent.call_timeout", Kind: duration, Description: "How long a node agent waits for one call.", DefaultValue: "5s", DefaultFromFlag: true, MinValue: "100ms", MaxValue: "1m0s"},
		{Key: "agent.limit_mode", Kind: choice, Description: "What node agents do with limits.", DefaultValue: "recommend", DefaultFromFlag: true, Choices: []string{"autonomous", "recommend"}},
		// Applied by the inventory manager: its default, and its config file.
		{Key: "agent.report_interval", Kind: duration, Description: "How often each node agent reports.", DefaultValue: "2s", RunningValue: "2s", MinValue: "100ms", MaxValue: "1m0s"},
		{Key: "inventory.node_stale_after", Kind: duration, Description: "How long after its last report a node counts as stale.", DefaultValue: "8s", RunningValue: "8s", DefaultFromConfig: true, MinValue: "100ms", MaxValue: "10m0s"},
		{Key: "gpu.safe_limit", Kind: watts, Description: "The limit every GPU falls to.", DefaultValue: "0", RunningValue: "0", MinValue: "0"},
		// The controller's own, as it reported them: a default, and its config file.
		{Key: "controller.poll_interval", Kind: duration, Description: "How often the site controller decides limits.", DefaultValue: "2s", DefaultFromFlag: true, RunningValue: "2s", RunningReportedAt: reported, MinValue: "100ms", MaxValue: "1m0s"},
		{Key: "controller.reserve_margin", Kind: percent, Description: "Points of charge left above the reserve.", DefaultValue: "0", DefaultFromFlag: true, RunningValue: "10", RunningReportedAt: reported, MinValue: "0", MaxValue: "30"},
		{Key: "controller.idle_after", Kind: duration, Description: "How long a GPU must stay idle.", DefaultValue: "5m0s", DefaultFromFlag: true, RunningValue: "1m30s", RunningReportedAt: reported, MinValue: "0s", MaxValue: "24h0m0s"},
		{Key: "controller.idle_release", Kind: choice, Description: "Whether idle GPUs give up their power.", DefaultValue: "off", DefaultFromFlag: true, RunningValue: "off", RunningReportedAt: reported, Choices: []string{"off", "on"}},
		{Key: "controller.margin", Kind: watts, Description: "Power held back from what the site can supply.", DefaultValue: "0", DefaultFromFlag: true, RunningValue: "150", RunningReportedAt: reported, MinValue: "0"},
		// No default.
		{Key: "controller.battery_until", Kind: clock, Description: "The time from which the sun alone carries the fleet."},
		{Key: "controller.hold_limit", Kind: watts, Description: "One limit held on every GPU.", MinValue: "1"},
		{Key: "controller.ready_by", Kind: clock, Description: "The time by which the batteries should be ready."},
		{Key: "site.name", Kind: inventoryv1.SettingKind_SETTING_KIND_TEXT, Description: "The site's name.", MaxValue: "60"},
		{Key: "site.pv_peak", Kind: watts, Description: "The most the solar panels make in full sun.", MinValue: "0", MinExclusive: true},
		{Key: "site.battery_capacity", Kind: inventoryv1.SettingKind_SETTING_KIND_WATT_HOURS, Description: "How much energy the battery holds.", MinValue: "0", MinExclusive: true},
		{Key: "site.battery_reserve", Kind: percent, Description: "The share of the battery kept back.", MinValue: "0", MaxValue: "50"},
		{Key: "future.knob", Kind: percent, Description: "A setting of a later version.", DefaultValue: "3", RunningValue: "3"},
	}
}

var (
	_tagRE   = regexp.MustCompile(`<[^>]*>`)
	_spaceRE = regexp.MustCompile(`\s+`)
)

// settingRows returns the text of each row of "All settings" by the
// setting's key, its cells joined by " | ".
func settingRows(t *testing.T, body string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<tr data-setting="([^"]+)".*?</tr>`).FindAllStringSubmatch(body, -1) {
		row := strings.NewReplacer("</th>", " | ", "</td>", " | ", "<div", " <div").Replace(m[0])
		row = _spaceRE.ReplaceAllString(html.UnescapeString(_tagRE.ReplaceAllString(row, "")), " ")
		out[m[1]] = strings.TrimSuffix(strings.TrimSpace(row), " |")
	}
	return out
}

// readOnlyPart is the page from "All settings" on.
func readOnlyPart(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `id="all-settings"`)
	if i < 0 {
		t.Fatalf("no All settings section in:\n%s", body)
	}
	return body[i:]
}

func TestSettingsListsEverySetting(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.inv.described = describedSettings()
	tc.inv.stored["site.name"] = "Yard"
	tc.inv.stored["site.pv_peak"] = "8000"
	tc.inv.stored["site.battery_capacity"] = "32000"
	tc.inv.stored["controller.battery_until"] = "07:30"

	page := b.get("/settings")
	if page.status != http.StatusOK {
		t.Fatalf("GET /settings = %d", page.status)
	}
	// The site's own numbers are on the Site page.
	saysNot(t, page.body, `<form method="post" action="/settings"`, "Add more GPU servers")
	part := readOnlyPart(t, page.body)
	says(t, part, ">All settings</h2>", ">GPU power limits</h2>")

	// Every key the inventory manager listed has a row, and no other.
	listed, err := tc.inv.ListSettings(t.Context(), &inventoryv1.ListSettingsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	rows := settingRows(t, part)
	for _, st := range listed.GetSettings() {
		if _, ok := rows[st.GetKey()]; !ok {
			t.Errorf("no row for %s", st.GetKey())
		}
	}
	if len(rows) != len(listed.GetSettings()) || len(rows) < len(describedSettings()) {
		t.Errorf("%d rows for %d settings", len(rows), len(listed.GetSettings()))
	}

	stored := tc.inv.now().UTC().Format("2 Jan 2006, 15:04 UTC")
	for key, want := range map[string]string{
		// Stored, with when.
		"site.name":                "The site's name. site.name | Yard | Stored, changed " + stored + " | Up to 60 characters",
		"site.pv_peak":             "The most the solar panels make in full sun. site.pv_peak | 8000 W | Stored, changed " + stored + " | Above 0 W",
		"site.battery_capacity":    "How much energy the battery holds. site.battery_capacity | 32 kWh | Stored, changed " + stored + " | Above 0 Wh",
		"controller.battery_until": "The time from which the sun alone carries the fleet. controller.battery_until | 07:30 | Stored, changed " + stored + " | 00:00 to 23:59",
		// Nothing stored and no default.
		"site.battery_reserve":  "The share of the battery kept back. site.battery_reserve | None | Nothing stored | 0% to 50%",
		"controller.hold_limit": "One limit held on every GPU. controller.hold_limit | None | Nothing stored | 1 W or more",
		// The controller reported what it runs with.
		"controller.poll_interval":  "How often the site controller decides limits. controller.poll_interval | 2 s | Default | 100 ms to 1 min",
		"controller.idle_release":   "Whether idle GPUs give up their power. controller.idle_release | off | Default | off or on",
		"controller.reserve_margin": "Points of charge left above the reserve. controller.reserve_margin | 10% | From the site controller's config file | 0% to 30%",
		"controller.idle_after":     "How long a GPU must stay idle. controller.idle_after | 1 min 30 s | From the site controller's config file | 0 s to 24 h",
		"controller.margin":         "Power held back from what the site can supply. controller.margin | 150 W | From the site controller's config file | 0 W or more",
		// No agent reports: the key's default, marked as that.
		"agent.call_timeout": "How long a node agent waits for one call. agent.call_timeout | Not known here | Set in each agent's config file 5 s is the default | 100 ms to 1 min",
		"agent.limit_mode":   "What node agents do with limits. agent.limit_mode | Not known here | Set in each agent's config file recommend is the default | autonomous or recommend",
		// The inventory manager's own.
		"agent.report_interval":      "How often each node agent reports. agent.report_interval | 2 s | Default | 100 ms to 1 min",
		"gpu.safe_limit":             "The limit every GPU falls to. gpu.safe_limit | 0 W | Default | 0 W or more",
		"inventory.node_stale_after": "How long after its last report a node counts as stale. inventory.node_stale_after | 8 s | From the inventory manager's config file | 100 ms to 10 min",
		"future.knob":                "A setting of a later version. future.knob | 3% | Default | Any",
	} {
		if rows[key] != want {
			t.Errorf("%s:\n got %q\nwant %q", key, rows[key], want)
		}
	}

	// The groups, in order, by the first part of the key. A part the
	// console does not know gets a group of its own.
	var titles []string
	for _, m := range regexp.MustCompile(`<h3[^>]*>([^<]+)</h3>`).FindAllStringSubmatch(part, -1) {
		titles = append(titles, m[1])
	}
	if got := strings.Join(titles, ", "); got != "Site, Controller, GPU agents, Inventory, Future" {
		t.Errorf("groups %q", got)
	}
	if i, j := strings.Index(part, ">GPU agents</h3>"), strings.Index(part, `data-setting="gpu.safe_limit"`); j < i || j > strings.Index(part, ">Inventory</h3>") {
		t.Error("gpu.safe_limit is not under GPU agents")
	}

	// One row per GPU model: four GPUs of 120 to 400 W, safe at the
	// lowest with no safe limit of their own.
	says(t, part, `>Test GPU</th>`)
	limits := _spaceRE.ReplaceAllString(_tagRE.ReplaceAllString(part[strings.Index(part, `id="gpu-limits"`):], " "), " ")
	if !strings.Contains(limits, "Test GPU 4 120 W 400 W 120 W") {
		t.Errorf("GPU power limits: %q", limits)
	}

	// Nothing to change, and nothing secret. The servers' token is made
	// by the page that shows the install command.
	b.get("/gpus/add")
	saysNot(t, part, "<input", "<button", "<form", "<select", "<textarea", `method="post"`,
		tc.siteToken(), _testTokenKey, _testPassword, strings.Repeat("k", 32), b.token(page), "postgres://", "database")
}

func TestSettingsMarkWhatARunningReplaySet(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.inv.described = describedSettings()
	tc.inv.stored["controller.hold_limit"] = "300"
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303", got.status)
	}

	const mark = "Set by the replay that is running"
	rows := settingRows(t, readOnlyPart(t, b.get("/settings").body))
	for _, key := range _runSettings {
		if !strings.Contains(rows[key], "| "+mark+" |") {
			t.Errorf("%s during the run: %q", key, rows[key])
		}
	}
	// The run took the held limit away, and set its own idle time.
	if got := rows["controller.hold_limit"]; !strings.Contains(got, "| None | "+mark) {
		t.Errorf("hold_limit during the run: %q", got)
	}
	if got := rows["controller.idle_after"]; !strings.Contains(got, "| 12.5 s | "+mark) {
		t.Errorf("idle_after during the run: %q", got)
	}
	if got := rows["controller.poll_interval"]; strings.Contains(got, mark) {
		t.Errorf("poll_interval is not the run's: %q", got)
	}

	page := b.get("/replay/run")
	if got := b.post("/replay/stop", url.Values{"token": {b.token(page)}}); got.status != http.StatusSeeOther {
		t.Fatalf("Stop = %d, want 303", got.status)
	}
	rows = settingRows(t, readOnlyPart(t, b.get("/settings").body))
	for _, key := range _runSettings {
		if strings.Contains(rows[key], mark) {
			t.Errorf("%s after the run: %q", key, rows[key])
		}
	}
	if got := rows["controller.hold_limit"]; !strings.Contains(got, "| 300 W | Stored, changed ") {
		t.Errorf("hold_limit after the run: %q", got)
	}
}

func TestGPUPowerLimitsByModel(t *testing.T) {
	gpuOf := func(model string, minW, maxW, safeW int64) gpu {
		return gpu{Model: model, MinMW: minW * 1000, MaxMW: maxW * 1000, SafeMW: safeW * 1000}
	}
	f := fleet{Servers: []server{
		{GPUs: []gpu{gpuOf("NVIDIA L40S", 100, 350, 150), gpuOf("NVIDIA L40S", 100, 350, 150), gpuOf("NVIDIA A100", 150, 400, 0)}},
		{GPUs: []gpu{gpuOf("NVIDIA L40S", 100, 350, 150), gpuOf("NVIDIA H100", 200, 700, 300)}},
	}}
	for name, tt := range map[string]struct {
		siteSafeMW int64
		want       []modelLimits
	}{
		"each model's own": {0, []modelLimits{
			{"NVIDIA A100", 1, "150 W", "400 W", "150 W"},
			{"NVIDIA H100", 1, "200 W", "700 W", "300 W"},
			{"NVIDIA L40S", 3, "100 W", "350 W", "150 W"},
		}},
		"the site's, fitted into each range": {180_000, []modelLimits{
			{"NVIDIA A100", 1, "150 W", "400 W", "180 W"},
			{"NVIDIA H100", 1, "200 W", "700 W", "200 W"},
			{"NVIDIA L40S", 3, "100 W", "350 W", "180 W"},
		}},
	} {
		got := newModelLimits(f, tt.siteSafeMW)
		if len(got) != len(tt.want) {
			t.Fatalf("%s: %d rows, want %d: %+v", name, len(got), len(tt.want), got)
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("%s: row %d = %+v, want %+v", name, i, got[i], tt.want[i])
			}
		}
	}
}

func TestSettingValuesByKind(t *testing.T) {
	duration := inventoryv1.SettingKind_SETTING_KIND_DURATION
	for _, tt := range []struct {
		kind      inventoryv1.SettingKind
		raw, want string
	}{
		{duration, "500ms", "500 ms"}, {duration, "2s", "2 s"}, {duration, "12.5s", "12.5 s"}, {duration, "1m30s", "1 min 30 s"},
		{duration, "24h0m0s", "24 h"}, {duration, "0s", "0 s"}, {duration, "soon", "soon"},
		{inventoryv1.SettingKind_SETTING_KIND_WATTS, "150", "150 W"}, {inventoryv1.SettingKind_SETTING_KIND_WATTS, "0.5", "0.5 W"},
		{inventoryv1.SettingKind_SETTING_KIND_WATTS, "12500", "12.5 kW"},
		{inventoryv1.SettingKind_SETTING_KIND_WATT_HOURS, "32000", "32 kWh"},
		{inventoryv1.SettingKind_SETTING_KIND_PERCENT, "2.5", "2.5%"},
		{inventoryv1.SettingKind_SETTING_KIND_TIME_OF_DAY, "07:30", "07:30"},
		{inventoryv1.SettingKind_SETTING_KIND_CHOICE, "autonomous", "autonomous"},
		{inventoryv1.SettingKind_SETTING_KIND_UNSPECIFIED, "anything", "anything"},
		{duration, "", "None"},
	} {
		if got := settingValue(tt.kind, tt.raw); got != tt.want {
			t.Errorf("settingValue(%s, %q) = %q, want %q", tt.kind, tt.raw, got, tt.want)
		}
	}
}
