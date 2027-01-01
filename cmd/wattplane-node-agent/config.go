// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/baazhq/wattplane/internal/bmc/redfish"
	"github.com/baazhq/wattplane/internal/configfile"
	"github.com/baazhq/wattplane/internal/gpu/dcgm"
	"github.com/baazhq/wattplane/internal/nodeagent"
)

// The environment the agent reads.
const (
	_clusterEnv  = "WATTPLANE_CLUSTER"
	_nodeNameEnv = "NODE_NAME"
	// The BMC's credentials, for a Secret handed to the pod as environment
	// variables. The config file's username and password win over them.
	_redfishUserEnv     = "WATTPLANE_REDFISH_USERNAME"
	_redfishPasswordEnv = "WATTPLANE_REDFISH_PASSWORD" //nolint:gosec // the name of a variable, not a password
	// The site's token, which the inventory manager asks of every call.
	// It comes from a Secret, so the config file has no key for it.
	_siteTokenEnv = "WATTPLANE_SITE_TOKEN" //nolint:gosec // the name of a variable, not a token
)

// The words of base_power.source.
const (
	_sourceStatic  = "static"
	_sourceRedfish = "redfish"
)

// config is everything the agent is told at start-up: the file named by
// -config, with any flag given on the command line put over it. The YAML
// names are the file's keys; docs/configuration.md describes each.
type config struct {
	Inventory          string        `yaml:"inventory"`
	Cluster            string        `yaml:"cluster"`
	NodeName           string        `yaml:"node_name"`
	KubeAPI            string        `yaml:"kube_api"`
	LimitMode          string        `yaml:"limit_mode"`
	RediscoverInterval time.Duration `yaml:"rediscover_interval"`
	RegisterRetry      time.Duration `yaml:"register_retry"`
	RegisterRetryMax   time.Duration `yaml:"register_retry_max"`
	PowerProfiles      string        `yaml:"power_profiles"`
	SimulatePower      bool          `yaml:"simulate_power"`
	// TestReportRealPower makes the agent say its GPU power is real while
	// SimulatePower makes it up. Test only: it is how the pages and checks
	// for real GPUs are reached on a cluster with fake ones.
	TestReportRealPower bool       `yaml:"test_report_real_power"`
	DCGM                dcgmConfig `yaml:"dcgm"`
	NVML                nvmlConfig `yaml:"nvml"`
	BasePower           basePower  `yaml:"base_power"`
	DaemonSet           daemonSet  `yaml:"daemonset"`

	// siteToken is $WATTPLANE_SITE_TOKEN.
	siteToken string
	// restoreLimits is -restore-limits: set this server's GPUs to their
	// default limits and exit.
	restoreLimits bool
	// removeDaemonSet is -remove-daemonset: delete the DaemonSet named by
	// DaemonSet, wait until it is gone and exit.
	removeDaemonSet bool
	// removeTimeout is how long -remove-daemonset waits.
	removeTimeout time.Duration
}

// daemonSet names the DaemonSet the agent's pod belongs to. When the agent
// is told to stop and that DaemonSet is gone or being deleted, the agent is
// being uninstalled, and it puts every GPU back to its default limit. With
// no name the agent never does that.
type daemonSet struct {
	Namespace string `yaml:"namespace"`
	Name      string `yaml:"name"`
}

type dcgmConfig struct {
	URL       string `yaml:"url"`
	Namespace string `yaml:"namespace"`
	Selector  string `yaml:"selector"`
	Port      int    `yaml:"port"`
}

type nvmlConfig struct {
	Enabled bool   `yaml:"enabled"`
	Library string `yaml:"library"`
	ByIndex bool   `yaml:"by_index"`
}

type basePower struct {
	// Source is "static" or "redfish".
	Source string `yaml:"source"`
	// StaticWatts is the base power when the source is static, and what
	// is reported until the BMC's first reading when it is redfish.
	StaticWatts float64       `yaml:"static_watts"`
	Redfish     redfishConfig `yaml:"redfish"`
}

// redfishConfig says which BMC to read. Everything else about reading it is
// fixed: the agent finds the chassis and the power reading by itself, and
// how often it reads is the agent.base_power_poll_interval setting.
type redfishConfig struct {
	// Address is the BMC's IP address or host name, such as "10.0.0.5".
	// It is read over HTTPS unless it starts with "http://". ${NODE_NAME}
	// and any other environment variable in it are filled in, so one file
	// serves every node.
	Address string `yaml:"address"`
	// Username and Password are the BMC account. Left out, they are
	// $WATTPLANE_REDFISH_USERNAME and $WATTPLANE_REDFISH_PASSWORD, which
	// is how a Kubernetes Secret hands them over.
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// defaults returns the configuration of an agent told nothing.
func defaults() config {
	return config{
		Inventory:          "localhost:9090",
		LimitMode:          string(nodeagent.ModeRecommend),
		RediscoverInterval: nodeagent.DefaultRediscoverInterval,
		RegisterRetry:      nodeagent.DefaultRetryInterval,
		RegisterRetryMax:   nodeagent.DefaultRetryMax,
		DCGM: dcgmConfig{
			Namespace: dcgm.DefaultNamespace,
			Selector:  dcgm.DefaultPodSelector,
			Port:      dcgm.DefaultPort,
		},
		BasePower: basePower{Source: _sourceStatic},
	}
}

// loadConfig works out the configuration from the command line: the
// defaults, then the file named by -config, then every flag that was
// given, then the environment for what is still empty. getenv is
// os.LookupEnv outside tests.
func loadConfig(args []string, getenv func(string) (string, bool)) (config, error) {
	cfg := defaults()
	def := defaults()

	fs := flag.NewFlagSet("wattplane-node-agent", flag.ContinueOnError)
	var (
		path        = fs.String("config", "", "YAML file with the agent's configuration; a flag given on the command line wins over the file")
		basePowerMW = fs.Int64("base-power-mw", 0, "power of everything on the node that is not a GPU, in milliwatts (thousandths of a watt); the file's base_power.static_watts")
		f           config
	)
	fs.StringVar(&f.Inventory, "inventory", def.Inventory, "address of the inventory manager's gRPC API")
	fs.StringVar(&f.Cluster, "cluster", "", "name of the Kubernetes cluster this node is in (default: $"+_clusterEnv+")")
	fs.StringVar(&f.NodeName, "node-name", "", "Kubernetes node name (default: $"+_nodeNameEnv+")")
	fs.StringVar(&f.KubeAPI, "kube-api", "", "address of the Kubernetes API, such as that of \"kubectl proxy\" (default: the cluster the pod runs in)")
	fs.StringVar(&f.DCGM.URL, "dcgm-url", "", "URL of the node's DCGM exporter metrics (default: found through the Kubernetes API)")
	fs.StringVar(&f.DCGM.Namespace, "dcgm-namespace", def.DCGM.Namespace, "namespace of the DCGM exporter pods")
	fs.StringVar(&f.DCGM.Selector, "dcgm-selector", def.DCGM.Selector, "label selector of the DCGM exporter pods")
	fs.IntVar(&f.DCGM.Port, "dcgm-port", def.DCGM.Port, "metrics port of the DCGM exporter pods")
	fs.StringVar(&f.PowerProfiles, "power-profiles", "", "YAML file with the power limits of each GPU product (default: built in)")
	fs.BoolVar(&f.SimulatePower, "simulate-power", false, "simulate each GPU's power draw, enforced limit and energy; for fake GPUs, whose DCGM exporter reports no power")
	fs.BoolVar(&f.TestReportRealPower, "test-report-real-power", false, "test only: with -simulate-power, report the GPU power as real, so that what is built for real GPUs can be checked on fake ones")
	fs.StringVar(&f.LimitMode, "limit-mode", def.LimitMode, "what to do with the limit wanted for a GPU: \"recommend\" logs it for a person to apply, \"autonomous\" sets it, \"restore\" sets each GPU to its default limit once and then acts as \"recommend\"")
	fs.StringVar(&f.DaemonSet.Namespace, "daemonset-namespace", "", "namespace of the DaemonSet this agent's pod belongs to")
	fs.StringVar(&f.DaemonSet.Name, "daemonset-name", "", "name of the DaemonSet this agent's pod belongs to; when the agent stops because that DaemonSet is being deleted, it sets every GPU to its default limit")
	fs.BoolVar(&f.restoreLimits, "restore-limits", false, "set every GPU of this server to its default limit through NVML, and exit; needs root")
	fs.BoolVar(&f.removeDaemonSet, "remove-daemonset", false, "delete the agent's DaemonSet, wait until its pods have put every limit back and stopped, and exit; what the chart runs before an uninstall")
	fs.DurationVar(&f.removeTimeout, "remove-timeout", 2*time.Minute, "how long -remove-daemonset waits for the DaemonSet to be gone")
	fs.BoolVar(&f.NVML.Enabled, "nvml", false, "read each GPU's limits from NVML and set limits through it; needs libnvidia-ml.so.1, and root to set a limit")
	fs.StringVar(&f.NVML.Library, "nvml-library", "", "path of libnvidia-ml.so.1 (default: the dynamic loader's search path)")
	fs.BoolVar(&f.NVML.ByIndex, "nvml-by-index", false, "address a GPU by index when NVML does not know its UUID; only for a development cluster whose mock NVML and fake DCGM exporter disagree on UUIDs")
	fs.DurationVar(&f.RediscoverInterval, "rediscover-interval", def.RediscoverInterval, "how often to look for a change in the node and its GPUs")
	fs.DurationVar(&f.RegisterRetry, "register-retry", def.RegisterRetry, "wait before the first retry of a registration that did not go through; it doubles each time")
	fs.DurationVar(&f.RegisterRetryMax, "register-retry-max", def.RegisterRetryMax, "longest wait between retries of a registration")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	if err := configfile.Read(*path, &cfg); err != nil {
		return config{}, err
	}

	// Only a flag that was given wins over the file; a flag's default does
	// not.
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "inventory":
			cfg.Inventory = f.Inventory
		case "cluster":
			cfg.Cluster = f.Cluster
		case "node-name":
			cfg.NodeName = f.NodeName
		case "kube-api":
			cfg.KubeAPI = f.KubeAPI
		case "dcgm-url":
			cfg.DCGM.URL = f.DCGM.URL
		case "dcgm-namespace":
			cfg.DCGM.Namespace = f.DCGM.Namespace
		case "dcgm-selector":
			cfg.DCGM.Selector = f.DCGM.Selector
		case "dcgm-port":
			cfg.DCGM.Port = f.DCGM.Port
		case "power-profiles":
			cfg.PowerProfiles = f.PowerProfiles
		case "simulate-power":
			cfg.SimulatePower = f.SimulatePower
		case "test-report-real-power":
			cfg.TestReportRealPower = f.TestReportRealPower
		case "limit-mode":
			cfg.LimitMode = f.LimitMode
		case "daemonset-namespace":
			cfg.DaemonSet.Namespace = f.DaemonSet.Namespace
		case "daemonset-name":
			cfg.DaemonSet.Name = f.DaemonSet.Name
		case "nvml":
			cfg.NVML.Enabled = f.NVML.Enabled
		case "nvml-library":
			cfg.NVML.Library = f.NVML.Library
		case "nvml-by-index":
			cfg.NVML.ByIndex = f.NVML.ByIndex
		case "rediscover-interval":
			cfg.RediscoverInterval = f.RediscoverInterval
		case "register-retry":
			cfg.RegisterRetry = f.RegisterRetry
		case "register-retry-max":
			cfg.RegisterRetryMax = f.RegisterRetryMax
		case "base-power-mw":
			cfg.BasePower.StaticWatts = float64(*basePowerMW) / 1000
		}
	})

	if cfg.Cluster == "" {
		cfg.Cluster, _ = getenv(_clusterEnv)
	}
	if cfg.NodeName == "" {
		cfg.NodeName, _ = getenv(_nodeNameEnv)
	}
	token, _ := getenv(_siteTokenEnv)
	cfg.siteToken = strings.TrimSpace(token)
	cfg.restoreLimits, cfg.removeDaemonSet = f.restoreLimits, f.removeDaemonSet
	switch {
	case cfg.restoreLimits && cfg.removeDaemonSet:
		return config{}, errors.New("-restore-limits and -remove-daemonset: give one")
	case cfg.restoreLimits:
		// It asks only NVML, so nothing else has to be right.
		return cfg, nil
	case cfg.removeDaemonSet:
		if cfg.DaemonSet.Name == "" || cfg.DaemonSet.Namespace == "" {
			return config{}, errors.New("-remove-daemonset: needs the DaemonSet's name and namespace (daemonset in the config file, or -daemonset-name and -daemonset-namespace)")
		}
		cfg.removeTimeout = f.removeTimeout
		if cfg.removeTimeout <= 0 {
			return config{}, fmt.Errorf("-remove-timeout %s: must be positive", cfg.removeTimeout)
		}
		return cfg, nil
	}
	if err := cfg.check(); err != nil {
		return config{}, err
	}

	if cfg.BasePower.Source == _sourceRedfish {
		rf := &cfg.BasePower.Redfish
		var err error
		if rf.Address, err = expand(rf.Address, cfg.NodeName, getenv); err != nil {
			return config{}, fmt.Errorf("base_power.redfish.address: %w", err)
		}
		if rf.Username == "" {
			rf.Username, _ = getenv(_redfishUserEnv)
		}
		if rf.Password == "" {
			rf.Password, _ = getenv(_redfishPasswordEnv)
		}
	}
	return cfg, nil
}

// check says what is wrong with the configuration, if anything.
func (c *config) check() error {
	switch {
	case c.Cluster == "":
		return errors.New("no cluster name: set cluster in the config file, -cluster or $" + _clusterEnv)
	case c.NodeName == "":
		return errors.New("no node name: set node_name in the config file, -node-name or $" + _nodeNameEnv)
	case c.siteToken == "":
		return errors.New("no site token: set $" + _siteTokenEnv + " to the token of the console's install command")
	case c.RediscoverInterval <= 0:
		return fmt.Errorf("rediscover_interval %s: must be positive", c.RediscoverInterval)
	case c.RegisterRetry <= 0:
		return fmt.Errorf("register_retry %s: must be positive", c.RegisterRetry)
	case c.RegisterRetryMax < c.RegisterRetry:
		return fmt.Errorf("register_retry_max %s: must not be less than register_retry %s", c.RegisterRetryMax, c.RegisterRetry)
	case c.BasePower.StaticWatts < 0:
		return fmt.Errorf("base_power.static_watts %v: must not be negative", c.BasePower.StaticWatts)
	case (c.DaemonSet.Name == "") != (c.DaemonSet.Namespace == ""):
		return errors.New("daemonset: give both name and namespace, or neither")
	}

	switch c.BasePower.Source {
	case _sourceStatic:
	case _sourceRedfish:
		if c.BasePower.Redfish.Address == "" {
			return errors.New("base_power.redfish.address: required when base_power.source is redfish")
		}
	default:
		return fmt.Errorf("base_power.source %q: must be %q or %q", c.BasePower.Source, _sourceStatic, _sourceRedfish)
	}
	return nil
}

// expand fills in ${NAME} in s: NODE_NAME is the node's name, anything else
// an environment variable. A variable that is not set is an error.
func expand(s, nodeName string, getenv func(string) (string, bool)) (string, error) {
	var missing []string
	out := os.Expand(s, func(name string) string {
		if name == _nodeNameEnv {
			return nodeName
		}
		v, ok := getenv(name)
		if !ok || v == "" {
			missing = append(missing, "$"+name)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("%q: %s is not set", s, strings.Join(missing, ", "))
	}
	return out, nil
}

// redfishOptions returns how to reach the BMC. A BMC's certificate is
// almost always self-signed and never names its IP address, so it is not
// checked; the BMC network is expected to be a private one.
func (c *config) redfishOptions() redfish.Options {
	rf := c.BasePower.Redfish
	endpoint := rf.Address
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		endpoint = "https://" + endpoint
	}
	return redfish.Options{
		Endpoint:           endpoint,
		Username:           rf.Username,
		Password:           rf.Password,
		InsecureSkipVerify: true,
	}
}
