// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "controller.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const _fullFile = `
inventory: inventory.wattplane:9090
listen: ":8181"
inverters:
  addresses: [10.0.0.9:502, 10.0.0.10:502]
  unit: 3
  timeout: 4s
site:
  time_zone: Australia/Brisbane
evcc:
  url: http://192.168.1.20:7070
  timeout: 5s
poll_interval: 1s
supply_stale_after: 20s
margin_watts: 250.5
min_raise_watts: 10
raise_cooldown: 0s
reserve_margin_pct: 7.5
night_allowance_pct: 12.5
idle_release: true
idle_below_pct: 2.5
idle_after: 90s
outside_budget_required: true
`

func TestEveryInputComesFromTheFile(t *testing.T) {
	path := writeFile(t, _fullFile)
	cfg, err := loadConfig([]string{"-config", path})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	brisbane, err := time.LoadLocation("Australia/Brisbane")
	if err != nil {
		t.Fatal(err)
	}
	want := config{
		Site:              siteConfig{TimeZone: "Australia/Brisbane", location: brisbane},
		Inventory:         "inventory.wattplane:9090",
		Listen:            ":8181",
		Inverters:         inverterConfig{Addresses: []string{"10.0.0.9:502", "10.0.0.10:502"}, Unit: 3, Timeout: 4 * time.Second},
		Evcc:              evccConfig{URL: "http://192.168.1.20:7070", Timeout: 5 * time.Second},
		PollInterval:      time.Second,
		SupplyStaleAfter:  20 * time.Second,
		MarginWatts:       250.5,
		MinRaiseWatts:     10,
		RaiseCooldown:     0,
		ReserveMarginPct:  7.5,
		NightAllowancePct: 12.5,
		IdleRelease:       true,
		IdleBelowPct:      2.5,
		IdleAfter:         90 * time.Second,

		OutsideBudgetRequired: true,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}

	// A flag that is given wins over the file.
	cfg, err = loadConfig([]string{
		"-config", path, "-addrs= a:1 , b:2,", "-margin-w=0", "-unit=1", "-reserve-margin-pct=12",
		"-idle-release=false", "-idle-below-pct=10", "-idle-after=1m", "-outside-budget-required=false",
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !reflect.DeepEqual(cfg.Inverters.Addresses, []string{"a:1", "b:2"}) || cfg.MarginWatts != 0 ||
		cfg.Inverters.Unit != 1 || cfg.PollInterval != time.Second || cfg.ReserveMarginPct != 12 ||
		cfg.IdleRelease || cfg.IdleBelowPct != 10 || cfg.IdleAfter != time.Minute || cfg.OutsideBudgetRequired {
		t.Errorf("with flags: %+v", cfg)
	}

	// With no file, idle GPUs keep their power, and the threshold and the
	// wait are the settings' defaults.
	cfg, err = loadConfig(nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.OutsideBudgetRequired {
		t.Error("defaults: a budget from outside is required, want not")
	}
	if cfg.IdleRelease || cfg.IdleBelowPct != 5 || cfg.IdleAfter != 5*time.Minute {
		t.Errorf("defaults: idle release %v, below %v%%, after %s, want off, 5%% and 5m", cfg.IdleRelease, cfg.IdleBelowPct, cfg.IdleAfter)
	}
}

func TestSiteTimeZone(t *testing.T) {
	// With no key the site's clock is UTC.
	cfg, err := loadConfig(nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Site.TimeZone != "UTC" || cfg.Site.location != time.UTC {
		t.Errorf("default: %+v, want UTC", cfg.Site)
	}

	// The file's zone is loaded: Brisbane is ten hours ahead of UTC in
	// summer and in winter.
	cfg, err = loadConfig([]string{"-config", writeFile(t, "site: {time_zone: Australia/Brisbane}\n")})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	for _, month := range []time.Month{time.January, time.July} {
		noon := time.Date(2024, month, 15, 2, 0, 0, 0, time.UTC).In(cfg.Site.location)
		if got := noon.Format("15:04 -07:00"); got != "12:00 +10:00" {
			t.Errorf("02:00 UTC in %s is %s at the site, want 12:00 +10:00", month, got)
		}
	}

	// The flag wins over the file.
	cfg, err = loadConfig([]string{"-config", writeFile(t, "site: {time_zone: Australia/Brisbane}\n"), "-site-time-zone=Europe/Berlin"})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Site.TimeZone != "Europe/Berlin" || cfg.Site.location.String() != "Europe/Berlin" {
		t.Errorf("with the flag: %+v", cfg.Site)
	}
}

func TestDefaultsWithNoFileOrAFileThatNamesNoInverter(t *testing.T) {
	cfg, err := loadConfig(nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !reflect.DeepEqual(cfg, defaults()) {
		t.Errorf("got  %+v\nwant %+v", cfg, defaults())
	}

	cfg, err = loadConfig([]string{"-config", writeFile(t, "listen: ':1'\n")})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !reflect.DeepEqual(cfg.Inverters.Addresses, []string{"localhost:5020"}) {
		t.Errorf("addresses %v, want the default", cfg.Inverters.Addresses)
	}
}

func TestBadConfigIsTurnedDown(t *testing.T) {
	for name, tt := range map[string]struct{ file, want string }{
		"no inverter":              {"inverters: {addresses: []}\n", "at least one inverter"},
		"unit":                     {"inverters: {unit: 300}\n", "inverters.unit"},
		"zero timeout":             {"inverters: {timeout: 0s}\n", "inverters.timeout"},
		"zero poll":                {"poll_interval: 0s\n", "poll_interval"},
		"negative margin":          {"margin_watts: -1\n", "margin_watts"},
		"unknown key":              {"margin_w: 5\n", "margin_w"},
		"negative reserve margin":  {"reserve_margin_pct: -1\n", "reserve_margin_pct"},
		"night allowance above 50": {"night_allowance_pct: 51\n", "night_allowance_pct"},
		"reserve margin above 30":  {"reserve_margin_pct: 31\n", "reserve_margin_pct"},
		"idle below above 100":     {"idle_below_pct: 101\n", "idle_below_pct"},
		"negative idle after":      {"idle_after: -1s\n", "idle_after"},
		"no such zone":             {"site: {time_zone: Brisbane}\n", "site.time_zone \"Brisbane\""},
		"an offset":                {"site: {time_zone: \"+10:00\"}\n", "site.time_zone"},
		"empty zone":               {"site: {time_zone: \"\"}\n", "site.time_zone"},
		"local zone":               {"site: {time_zone: Local}\n", "site.time_zone"},
		"site key":                 {"site: {timezone: UTC}\n", "timezone"},
	} {
		_, err := loadConfig([]string{"-config", writeFile(t, tt.file)})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tt.want)
		}
	}
}

func TestEvccKeys(t *testing.T) {
	// With none in the file no evcc is set, and one read may take 3 s.
	cfg, err := loadConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Evcc.URL != "" || cfg.Evcc.Timeout != 3*time.Second {
		t.Errorf("default evcc = %+v, want no url and 3s", cfg.Evcc)
	}
	cfg, err = loadConfig([]string{"-evcc-url", " http://evcc:7070 ", "-evcc-timeout", "1s"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Evcc.URL != "http://evcc:7070" || cfg.Evcc.Timeout != time.Second {
		t.Errorf("evcc from flags = %+v", cfg.Evcc)
	}
	for _, args := range [][]string{
		{"-evcc-url", "evcc:7070"},
		{"-evcc-url", "ftp://evcc"},
		{"-evcc-timeout", "0s"},
	} {
		if _, err := loadConfig(args); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
}
