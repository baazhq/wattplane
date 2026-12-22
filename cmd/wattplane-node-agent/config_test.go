// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/bmc/redfish"
)

// _token is the site token every test's environment has, unless it sets
// one of its own.
const _token = "wp_test-token"

func env(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		if !ok && name == _siteTokenEnv {
			return _token, true
		}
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

const _fullFile = `
inventory: inventory.wattplane:9090
cluster: prod-east
limit_mode: autonomous
rediscover_interval: 1m
register_retry: 3s
register_retry_max: 2m
power_profiles: /etc/wattplane/profiles.yaml
simulate_power: true
kube_api: http://127.0.0.1:8001
dcgm:
  url: http://127.0.0.1:9400/metrics
  namespace: nvidia
  selector: app=dcgm
  port: 9500
nvml:
  enabled: true
  library: /usr/lib/libnvidia-ml.so.1
  by_index: true
base_power:
  source: redfish
  static_watts: 180.5
  redfish:
    address: ${NODE_NAME}-bmc.${BMC_DOMAIN}
    username: monitor
    password: s3cret
`

func TestEveryInputComesFromTheFile(t *testing.T) {
	path := writeFile(t, "agent.yaml", _fullFile)
	cfg, err := loadConfig([]string{"-config", path}, env(map[string]string{
		"NODE_NAME": "gpu-07", "BMC_DOMAIN": "mgmt.example",
	}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	want := config{
		Inventory:          "inventory.wattplane:9090",
		Cluster:            "prod-east",
		NodeName:           "gpu-07",
		KubeAPI:            "http://127.0.0.1:8001",
		LimitMode:          "autonomous",
		RediscoverInterval: time.Minute,
		RegisterRetry:      3 * time.Second,
		RegisterRetryMax:   2 * time.Minute,
		PowerProfiles:      "/etc/wattplane/profiles.yaml",
		SimulatePower:      true,
		DCGM:               dcgmConfig{URL: "http://127.0.0.1:9400/metrics", Namespace: "nvidia", Selector: "app=dcgm", Port: 9500},
		NVML:               nvmlConfig{Enabled: true, Library: "/usr/lib/libnvidia-ml.so.1", ByIndex: true},
		BasePower: basePower{
			Source:      "redfish",
			StaticWatts: 180.5,
			Redfish:     redfishConfig{Address: "gpu-07-bmc.mgmt.example", Username: "monitor", Password: "s3cret"},
		},
		siteToken: _token,
	}
	if cfg != want {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}
}

func TestDefaultsWithNoFile(t *testing.T) {
	cfg, err := loadConfig(nil, env(map[string]string{"NODE_NAME": "n1", "WATTPLANE_CLUSTER": "c1"}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := defaults()
	want.Cluster, want.NodeName, want.siteToken = "c1", "n1", _token
	if cfg != want {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}
	if cfg.BasePower.Source != "static" {
		t.Errorf("defaults: base power %+v", cfg.BasePower)
	}
}

func TestAFlagThatIsGivenWinsOverTheFile(t *testing.T) {
	path := writeFile(t, "agent.yaml", _fullFile)
	cfg, err := loadConfig([]string{
		"-config", path, "-cluster=staging", "-limit-mode=recommend", "-simulate-power=false",
		"-node-name=gpu-09", "-base-power-mw=200000", "-dcgm-port=9400",
	}, env(map[string]string{"NODE_NAME": "gpu-07", "BMC_DOMAIN": "mgmt.example"}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Cluster != "staging" || cfg.LimitMode != "recommend" || cfg.SimulatePower || cfg.NodeName != "gpu-09" ||
		cfg.BasePower.StaticWatts != 200 || cfg.DCGM.Port != 9400 {
		t.Errorf("flags did not win: %+v", cfg)
	}
	// What no flag named stays as the file has it, and the endpoint is
	// filled in with the node name in force.
	if cfg.Inventory != "inventory.wattplane:9090" || cfg.RediscoverInterval != time.Minute || !cfg.NVML.Enabled ||
		cfg.BasePower.Redfish.Address != "gpu-09-bmc.mgmt.example" {
		t.Errorf("the file's values were lost: %+v", cfg)
	}
}

func TestBadConfigIsTurnedDown(t *testing.T) {
	base := map[string]string{"NODE_NAME": "n1", "WATTPLANE_CLUSTER": "c1"}
	tests := []struct {
		name, file, wantErr string
		env                 map[string]string
	}{
		{"unknown key", "clustre: c1\n", "clustre", base},
		{"not YAML", "cluster: [\n", "config file", base},
		{"no cluster", "node_name: n1\n", "no cluster name", map[string]string{}},
		{"no node name", "cluster: c1\n", "no node name", map[string]string{}},
		{"no site token", "", "no site token", map[string]string{"NODE_NAME": "n1", "WATTPLANE_CLUSTER": "c1", _siteTokenEnv: " "}},
		{"bad duration", "rediscover_interval: soon\n", "into time.Duration", base},
		{"zero interval", "rediscover_interval: 0s\n", "must be positive", base},
		{"zero retry", "register_retry: 0s\n", "must be positive", base},
		{"retry over its longest", "register_retry: 1m\n", "must not be less than register_retry", base},
		{"negative watts", "base_power: {static_watts: -1}\n", "must not be negative", base},
		{"half a daemonset", "daemonset: {name: agents}\n", "both name and namespace", base},
		{"unknown source", "base_power: {source: ipmi}\n", `"ipmi"`, base},
		{"redfish without address", "base_power: {source: redfish}\n", "address: required", base},
		{"unset variable", "base_power: {source: redfish, redfish: {address: '${BMC_HOST}'}}\n", "$BMC_HOST is not set", base},
		{"a key that is gone", "base_power: {source: redfish, redfish: {address: b, chassis: '1'}}\n", "chassis", base},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFile(t, "agent.yaml", tt.file)
			_, err := loadConfig([]string{"-config", path}, env(tt.env))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got error %v, want one that says %q", err, tt.wantErr)
			}
		})
	}

	if _, err := loadConfig([]string{"-config", "/does/not/exist.yaml"}, env(base)); err == nil {
		t.Error("a missing config file: want an error")
	}
}

func TestBMCCredentialsComeFromTheFileOrTheEnvironment(t *testing.T) {
	vars := env(map[string]string{
		"NODE_NAME": "n1", "WATTPLANE_CLUSTER": "c1",
		"WATTPLANE_REDFISH_USERNAME": "env-user", "WATTPLANE_REDFISH_PASSWORD": "env-pass",
	})

	// Left out of the file: from the environment, as a Secret hands them over.
	path := writeFile(t, "agent.yaml", "base_power: {source: redfish, redfish: {address: 10.0.0.5}}\n")
	cfg, err := loadConfig([]string{"-config", path}, vars)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	opts := cfg.redfishOptions()
	if opts.Endpoint != "https://10.0.0.5" || opts.Username != "env-user" || opts.Password != "env-pass" || !opts.InsecureSkipVerify {
		t.Errorf("from the environment: %+v", opts)
	}

	// In the file: the file wins. An address with a scheme is kept.
	path = writeFile(t, "agent.yaml", "base_power: {source: redfish, redfish: {address: 'http://127.0.0.1:8000', username: u, password: p}}\n")
	cfg, err = loadConfig([]string{"-config", path}, vars)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	opts = cfg.redfishOptions()
	if opts.Endpoint != "http://127.0.0.1:8000" || opts.Username != "u" || opts.Password != "p" {
		t.Errorf("from the file: %+v", opts)
	}
	if _, err := redfish.New(opts); err != nil {
		t.Errorf("the options are not accepted: %v", err)
	}
}

func TestRestoreLimitsNeedsNothingButNVML(t *testing.T) {
	// No cluster, node name or token: it asks only NVML.
	path := writeFile(t, "agent.yaml", "nvml: {enabled: true, library: /opt/lib/libnvidia-ml.so.1}\n")
	cfg, err := loadConfig([]string{"-config", path, "-restore-limits"}, env(map[string]string{}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.restoreLimits || cfg.NVML.Library != "/opt/lib/libnvidia-ml.so.1" {
		t.Errorf("got %+v, want restore-limits with the file's library", cfg)
	}
}

func TestRemoveDaemonSetNeedsItsName(t *testing.T) {
	none := env(map[string]string{})
	if _, err := loadConfig([]string{"-remove-daemonset"}, none); err == nil || !strings.Contains(err.Error(), "name and namespace") {
		t.Errorf("with no name: got %v, want an error that asks for it", err)
	}
	cfg, err := loadConfig([]string{"-remove-daemonset", "-daemonset-namespace=wattplane", "-daemonset-name=agents", "-remove-timeout=90s"}, none)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if want := (daemonSet{Namespace: "wattplane", Name: "agents"}); !cfg.removeDaemonSet || cfg.DaemonSet != want || cfg.removeTimeout != 90*time.Second {
		t.Errorf("got %+v, want remove-daemonset of %+v within 90s", cfg, want)
	}
	if _, err := loadConfig([]string{"-remove-daemonset", "-restore-limits"}, none); err == nil {
		t.Error("both jobs at once: want an error")
	}
}
