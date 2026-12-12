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
poll_interval: 1s
supply_stale_after: 20s
margin_watts: 250.5
min_raise_watts: 10
raise_cooldown: 0s
`

func TestEveryInputComesFromTheFile(t *testing.T) {
	path := writeFile(t, _fullFile)
	cfg, err := loadConfig([]string{"-config", path})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := config{
		Inventory:        "inventory.wattplane:9090",
		Listen:           ":8181",
		Inverters:        inverterConfig{Addresses: []string{"10.0.0.9:502", "10.0.0.10:502"}, Unit: 3, Timeout: 4 * time.Second},
		PollInterval:     time.Second,
		SupplyStaleAfter: 20 * time.Second,
		MarginWatts:      250.5,
		MinRaiseWatts:    10,
		RaiseCooldown:    0,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}

	// A flag that is given wins over the file.
	cfg, err = loadConfig([]string{"-config", path, "-addrs= a:1 , b:2,", "-margin-w=0", "-unit=1"})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !reflect.DeepEqual(cfg.Inverters.Addresses, []string{"a:1", "b:2"}) || cfg.MarginWatts != 0 ||
		cfg.Inverters.Unit != 1 || cfg.PollInterval != time.Second {
		t.Errorf("with flags: %+v", cfg)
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
		"no inverter":     {"inverters: {addresses: []}\n", "at least one inverter"},
		"unit":            {"inverters: {unit: 300}\n", "inverters.unit"},
		"zero timeout":    {"inverters: {timeout: 0s}\n", "inverters.timeout"},
		"zero poll":       {"poll_interval: 0s\n", "poll_interval"},
		"negative margin": {"margin_watts: -1\n", "margin_watts"},
		"unknown key":     {"margin_w: 5\n", "margin_w"},
	} {
		_, err := loadConfig([]string{"-config", writeFile(t, tt.file)})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tt.want)
		}
	}
}
