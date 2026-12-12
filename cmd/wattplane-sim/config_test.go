package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sim.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEveryInputComesFromTheFile(t *testing.T) {
	path := writeFile(t, `
data: /etc/wattplane/sunspec-mock.yaml
scenario: midday_surplus
listen: ":5021"
unit: 7
cycle: 30s
http_listen: ""
`)
	cfg, err := loadConfig([]string{"-config", path})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := config{Data: "/etc/wattplane/sunspec-mock.yaml", Scenario: "midday_surplus", Listen: ":5021", Unit: 7, Cycle: 30 * time.Second}
	if cfg != want {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}

	// A flag that is given wins over the file.
	cfg, err = loadConfig([]string{"-config", path, "-scenario=at_reserve", "-http=:8020", "-cycle=0s"})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Scenario != "at_reserve" || cfg.HTTPListen != ":8020" || cfg.Cycle != 0 || cfg.Unit != 7 {
		t.Errorf("with flags: %+v", cfg)
	}
}

func TestDefaultsAndBadConfig(t *testing.T) {
	cfg, err := loadConfig(nil)
	if err != nil || cfg != defaults() {
		t.Errorf("got %+v, %v, want the defaults", cfg, err)
	}
	for name, tt := range map[string]struct{ file, want string }{
		"unit":        {"unit: 300\n", "unit"},
		"cycle":       {"cycle: -1s\n", "cycle"},
		"unknown key": {"addr: ':1'\n", "addr"},
	} {
		_, err := loadConfig([]string{"-config", writeFile(t, tt.file)})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tt.want)
		}
	}
}
