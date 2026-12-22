// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// A bcrypt hash of "a password for the tests", at the lowest cost.
func testHash(t *testing.T) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("a password for the tests"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(hash)
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "console.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// _tokenKey is the token key every test's environment has, unless it
// sets one of its own.
var _tokenKey = strings.Repeat("t", 32)

func env(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := values[name]
		if !ok && name == _tokenKeyEnv {
			return _tokenKey, true
		}
		return v, ok
	}
}

const _fullFile = `
listen: ":9191"
inventory: inventory.wattplane:9090
simulator_url: http://sim.wattplane:8020
controller_url: http://controller.wattplane:8080
docs_url: https://docs.example/console/
source_url: https://code.example/wattplane
seed_demo_sites: true
agent_chart: oci://registry.example/team/wattplane-node-agent
agent_inventory: inventory.example.com:9090
timeout: 5s
`

func TestEveryInputComesFromTheFile(t *testing.T) {
	hash := testHash(t)
	path := writeFile(t, _fullFile)
	key := strings.Repeat("s", 40)
	cfg, err := loadConfig([]string{"-config", path}, env(map[string]string{
		_emailEnv: " operator@example.com\n", _passwordHashEnv: hash + "\n", _sessionKeyEnv: key,
		_budgetTokenEnv: " budget-token\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := config{
		Listen: ":9191", Inventory: "inventory.wattplane:9090",
		SimulatorURL: "http://sim.wattplane:8020", ControllerURL: "http://controller.wattplane:8080",
		DocsURL: "https://docs.example/console/", SourceURL: "https://code.example/wattplane", SeedDemoSites: true, Timeout: 5 * time.Second,
		AgentChart: "oci://registry.example/team/wattplane-node-agent", AgentInventory: "inventory.example.com:9090",
		SignIn: signInConfig{Email: "operator@example.com", PasswordHash: hash},
	}
	if string(cfg.sessionKey) != key {
		t.Errorf("session key %q, want the environment's", cfg.sessionKey)
	}
	if string(cfg.tokenKey) != _tokenKey {
		t.Errorf("token key %q, want the environment's", cfg.tokenKey)
	}
	if cfg.budgetToken != "budget-token" {
		t.Errorf("budget token %q, want the environment's", cfg.budgetToken)
	}
	cfg.sessionKey, cfg.tokenKey, cfg.budgetToken = nil, nil, ""
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("config:\n%+v\nwant:\n%+v", cfg, want)
	}
}

func TestDefaultsFlagsAndTheSignInKeys(t *testing.T) {
	hash := testHash(t)
	// No file: the defaults, and the account from the environment.
	cfg, err := loadConfig(nil, env(map[string]string{_emailEnv: "operator@example.com", _passwordHashEnv: hash}))
	if err != nil {
		t.Fatal(err)
	}
	def := defaults()
	def.SignIn = signInConfig{Email: "operator@example.com", PasswordHash: hash}
	// The agents reach the inventory manager where the console does.
	def.AgentInventory = def.Inventory
	if cfg.sessionKey != nil {
		t.Errorf("session key %q with none in the environment", cfg.sessionKey)
	}
	cfg.tokenKey = nil
	if !reflect.DeepEqual(cfg, def) {
		t.Errorf("config:\n%+v\nwant the defaults:\n%+v", cfg, def)
	}

	// A flag wins over the file, and the file's sign_in keys over the
	// environment.
	path := writeFile(t, _fullFile+"sign_in:\n  email: file@example.com\n  password_hash: "+hash+"\n")
	cfg, err = loadConfig([]string{
		"-config", path, "-listen", ":7070", "-inventory", "other:9090", "-simulator-url", "http://other:1",
		"-controller-url", "http://other:2", "-docs-url", "https://other.example/", "-source-url", "https://code.other.example/fork", "-timeout", "1s",
		"-agent-chart", "./deploy/charts/wattplane-node-agent", "-agent-inventory", "10.0.0.9:9090",
	}, env(map[string]string{_emailEnv: "env@example.com", _passwordHashEnv: "not used"}))
	if err != nil {
		t.Fatal(err)
	}
	cfg.tokenKey = nil
	want := config{
		Listen: ":7070", Inventory: "other:9090", SimulatorURL: "http://other:1", ControllerURL: "http://other:2",
		DocsURL: "https://other.example/", SourceURL: "https://code.other.example/fork", SeedDemoSites: true, Timeout: time.Second,
		AgentChart: "./deploy/charts/wattplane-node-agent", AgentInventory: "10.0.0.9:9090",
		SignIn: signInConfig{Email: "file@example.com", PasswordHash: hash},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("config:\n%+v\nwant:\n%+v", cfg, want)
	}
}

func TestBadInputIsRefused(t *testing.T) {
	hash := testHash(t)
	account := map[string]string{_emailEnv: "operator@example.com", _passwordHashEnv: hash}
	with := func(name, value string) map[string]string {
		out := map[string]string{name: value}
		for k, v := range account {
			if k != name {
				out[k] = v
			}
		}
		return out
	}
	for name, tc := range map[string]struct {
		file string
		args []string
		env  map[string]string
		want string
	}{
		"an unknown key":                     {file: "listn: ':1'\n", env: account, want: "listn"},
		"no email":                           {env: map[string]string{_passwordHashEnv: hash}, want: "sign_in.email"},
		"an email with no @":                 {env: with(_emailEnv, "operator"), want: "sign_in.email"},
		"no password hash":                   {env: map[string]string{_emailEnv: "operator@example.com"}, want: "sign_in.password_hash"},
		"a password, not a hash":             {env: with(_passwordHashEnv, "a password for the tests"), want: "not a bcrypt hash"},
		"a short session key":                {env: with(_sessionKeyEnv, "short"), want: _sessionKeyEnv},
		"no token key":                       {env: with(_tokenKeyEnv, ""), want: _tokenKeyEnv},
		"a short token key":                  {env: with(_tokenKeyEnv, "short"), want: _tokenKeyEnv},
		"a chart with a space":               {file: "agent_chart: 'oci://x/y; rm'\n", env: account, want: "agent_chart"},
		"no timeout":                         {file: "timeout: 0s\n", env: account, want: "timeout"},
		"no listen address":                  {file: "listen: ''\n", env: account, want: "listen"},
		"a simulator address with no scheme": {file: "simulator_url: sim.wattplane:8020\n", env: account, want: "simulator_url"},
		"a controller address with no host":  {file: "controller_url: 'http://'\n", env: account, want: "controller_url"},
		"a docs address of another kind":     {file: "docs_url: ftp://docs.example/\n", env: account, want: "docs_url"},
		"an argument":                        {args: []string{"serve"}, env: account, want: "unexpected argument"},
	} {
		args := tc.args
		if tc.file != "" {
			args = append([]string{"-config", writeFile(t, tc.file)}, args...)
		}
		_, err := loadConfig(args, env(tc.env))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one that names %q", name, err, tc.want)
		}
	}
}

func TestHashPassword(t *testing.T) {
	var out bytes.Buffer
	if err := hashPassword(strings.NewReader("a password for the tests\r\n"), &out); err != nil {
		t.Fatal(err)
	}
	hash := strings.TrimSuffix(out.String(), "\n")
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("a password for the tests")); err != nil {
		t.Errorf("the hash %q does not fit the password: %v", hash, err)
	}
	// What it prints is what the config takes.
	if _, err := loadConfig(nil, env(map[string]string{_emailEnv: "operator@example.com", _passwordHashEnv: hash})); err != nil {
		t.Errorf("the printed hash as the password hash: %v", err)
	}
	if err := hashPassword(strings.NewReader("short\n"), &out); err == nil {
		t.Error("a password of 5 characters was taken")
	}
}

// The kind cluster's Secret holds the hash of the password its docs name.
func TestKindSecretFitsItsPassword(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/kind/wattplane.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var hash string
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "password-hash:"); ok {
			hash = strings.TrimSpace(rest)
		}
	}
	if hash == "" {
		t.Fatal("no password-hash in deploy/kind/wattplane.yaml")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("wattplane-dev")); err != nil {
		t.Errorf("the kind Secret's hash does not fit \"wattplane-dev\": %v", err)
	}
}
