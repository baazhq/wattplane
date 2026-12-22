// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package configfile_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/configfile"
)

type sample struct {
	Name     string        `yaml:"name"`
	Interval time.Duration `yaml:"interval"`
	Nested   struct {
		Port int `yaml:"port"`
	} `yaml:"nested"`
}

func write(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadPutsTheFileOverTheDefaults(t *testing.T) {
	cfg := sample{Name: "default", Interval: time.Second}
	cfg.Nested.Port = 9090
	if err := configfile.Read(write(t, "interval: 1m30s\n"), &cfg); err != nil {
		t.Fatalf("read: %v", err)
	}
	if cfg.Name != "default" || cfg.Interval != 90*time.Second || cfg.Nested.Port != 9090 {
		t.Errorf("got %+v", cfg)
	}
}

func TestReadWithNoPathOrAnEmptyFileChangesNothing(t *testing.T) {
	cfg := sample{Name: "default"}
	if err := configfile.Read("", &cfg); err != nil {
		t.Errorf("no path: %v", err)
	}
	if err := configfile.Read(write(t, "# nothing set\n"), &cfg); err != nil {
		t.Errorf("empty file: %v", err)
	}
	if cfg.Name != "default" {
		t.Errorf("got %+v", cfg)
	}
}

func TestReadTurnsDownWhatItDoesNotKnow(t *testing.T) {
	for name, tt := range map[string]struct{ file, want string }{
		"unknown key":        {"label: x\n", "label"},
		"unknown nested key": {"nested: {prot: 1}\n", "prot"},
		"bad duration":       {"interval: soon\n", "time.Duration"},
		"not YAML":           {"name: [\n", "config file"},
	} {
		var cfg sample
		err := configfile.Read(write(t, tt.file), &cfg)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tt.want)
		}
	}
	var cfg sample
	if err := configfile.Read("/does/not/exist.yaml", &cfg); err == nil {
		t.Error("a missing file: want an error")
	}
}

func TestReadSecretDropsTheTrailingNewline(t *testing.T) {
	got, err := configfile.ReadSecret(write(t, "s3cret pass\n"))
	if err != nil || got != "s3cret pass" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := configfile.ReadSecret("/does/not/exist"); err == nil {
		t.Error("a missing file: want an error")
	}
}
