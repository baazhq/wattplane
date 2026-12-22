// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEveryInputComesFromTheFile(t *testing.T) {
	secret := writeFile(t, "url", "postgres://u:p@db/wattplane\n")
	path := writeFile(t, "im.yaml", `
listen: ":9191"
database:
  url_file: `+secret+`
  migrate: false
report_interval: 1s
node_stale_after: 4s
limits_valid_for: 20s
`)
	// The file's Secret wins over the environment.
	cfg, err := loadConfig([]string{"-config", path}, env(map[string]string{_databaseURLEnv: "postgres://env"}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := config{
		Listen:         ":9191",
		Database:       databaseConfig{URLFile: secret, Migrate: false, url: "postgres://u:p@db/wattplane"},
		ReportInterval: time.Second,
		NodeStaleAfter: 4 * time.Second,
		LimitsValidFor: 20 * time.Second,
	}
	if cfg != want {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}

	// A flag that is given wins over the file.
	cfg, err = loadConfig([]string{"-config", path, "-listen=:9292", "-migrate", "-stale-after=6s", "-database-url=postgres://flag"}, env(nil))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Listen != ":9292" || !cfg.Database.Migrate || cfg.NodeStaleAfter != 6*time.Second ||
		cfg.Database.url != "postgres://flag" || cfg.ReportInterval != time.Second {
		t.Errorf("with flags: %+v", cfg)
	}
}

func TestDefaultsWithNoFile(t *testing.T) {
	cfg, err := loadConfig(nil, env(map[string]string{_databaseURLEnv: "postgres://env"}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := defaults()
	want.Database.url = "postgres://env"
	if cfg != want {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}
}

func TestAgentTokenComesFromTheEnvironment(t *testing.T) {
	cfg, err := loadConfig(nil, env(map[string]string{_databaseURLEnv: "postgres://env", _agentTokenEnv: " wp_dev \n"}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.agentToken != "wp_dev" {
		t.Errorf("agent token %q, want wp_dev", cfg.agentToken)
	}
}

func TestBudgetTokenComesFromTheEnvironment(t *testing.T) {
	cfg, err := loadConfig(nil, env(map[string]string{_databaseURLEnv: "postgres://env", _budgetTokenEnv: " budget-dev \n"}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.budgetToken != "budget-dev" || cfg.agentToken != "" {
		t.Errorf("budget token %q, agent token %q, want budget-dev and none", cfg.budgetToken, cfg.agentToken)
	}
}

func TestBadConfigIsTurnedDown(t *testing.T) {
	db := map[string]string{_databaseURLEnv: "postgres://env"}
	for name, tt := range map[string]struct {
		file, want string
		env        map[string]string
	}{
		"no database":         {"listen: ':1'\n", "no database", nil},
		"missing secret file": {"database: {url_file: /does/not/exist}\n", "database.url_file", db},
		"the URL in the file": {"database: {url: postgres://x}\n", "url", db},
		"zero interval":       {"report_interval: 0s\n", "report_interval", db},
		"unknown key":         {"stale_after: 5s\n", "stale_after", db},
	} {
		_, err := loadConfig([]string{"-config", writeFile(t, "im.yaml", tt.file)}, env(tt.env))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tt.want)
		}
	}
}
