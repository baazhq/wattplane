// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/baazhq/wattplane/internal/configfile"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

const (
	// The one account and the key that signs the cookies come from these
	// environment variables, which a deployment fills from a Secret. The
	// config file's sign_in keys win over the first two.
	_emailEnv        = "WATTPLANE_CONSOLE_EMAIL"
	_passwordHashEnv = "WATTPLANE_CONSOLE_PASSWORD_HASH" //nolint:gosec // the name of a variable, not a password
	_sessionKeyEnv   = "WATTPLANE_CONSOLE_SESSION_KEY"
	// The key the site's token is made with. Agents that run with the
	// token need the console to keep it: a new key makes a token the
	// inventory manager does not know.
	_tokenKeyEnv = "WATTPLANE_CONSOLE_TOKEN_KEY"
	// The inventory manager's budget token: with it a replay can apply a
	// budget from outside. Without it that switch is off.
	_budgetTokenEnv = "WATTPLANE_BUDGET_TOKEN" //nolint:gosec // the name of a variable, not a token

	// The shortest session key taken.
	_minSessionKey = 32
)

// config is everything the console is told at start-up: the file named by
// -config, with any flag given on the command line put over it. The YAML
// names are the file's keys; docs/configuration.md describes each.
type config struct {
	// Listen is the HTTP listen address of the pages.
	Listen string `yaml:"listen"`
	// Inventory is the address of the inventory manager's gRPC API.
	Inventory string `yaml:"inventory"`
	// SimulatorURL and ControllerURL are the HTTP addresses of the
	// simulator and the site controller.
	SimulatorURL  string `yaml:"simulator_url"`
	ControllerURL string `yaml:"controller_url"`
	// DocsURL is where the "Docs" links lead.
	DocsURL string `yaml:"docs_url"`
	// EvccURL is the evcc address New site offers for a real Solar +
	// battery site, as the site controller reaches it. Empty for none.
	EvccURL string `yaml:"evcc_url"`
	// EvccLink is the address a person's browser opens for evcc's own
	// pages: where "Open evcc" leads for a site whose evcc address is
	// EvccURL. Empty for none.
	EvccLink string `yaml:"evcc_link"`
	// SourceURL is where the "Source code" links lead: the source of the
	// program that is running. A changed version points at its own.
	SourceURL string `yaml:"source_url"`
	// SeedDemoSites makes the local demo's two sites, "Apartment garage"
	// and "Rooftop", when the inventory manager keeps no site.
	SeedDemoSites bool `yaml:"seed_demo_sites"`
	// DemoGarageLimitW and DemoGaragePeakW are the grid connection and the
	// charger peak of the demo's "Apartment garage", in watts. Zero means
	// 5,000 and 3,500 W.
	DemoGarageLimitW float64 `yaml:"demo_garage_limit_w"`
	DemoGaragePeakW  float64 `yaml:"demo_garage_peak_w"`
	// AgentChart is the address of the node agent's Helm chart in the
	// install command the pages show for adding GPU servers, such as
	// oci://registry.example/team/wattplane-node-agent.
	AgentChart string `yaml:"agent_chart"`
	// AgentInventory is the inventory manager's host:port as the agents
	// reach it, in the install command. Empty: Inventory.
	AgentInventory string `yaml:"agent_inventory"`
	// Timeout bounds one call to another program.
	Timeout time.Duration `yaml:"timeout"`
	SignIn  signInConfig  `yaml:"sign_in"`

	// sessionKey signs the cookies. Empty means a key made at start-up.
	sessionKey []byte
	// tokenKey makes the site's token: $WATTPLANE_CONSOLE_TOKEN_KEY.
	tokenKey []byte
	// budgetToken is $WATTPLANE_BUDGET_TOKEN. Empty: a replay cannot
	// apply a budget from outside.
	budgetToken string
}

type signInConfig struct {
	// Email and PasswordHash are the one account: the sign-in email and
	// the bcrypt hash of the password. Left out, they come from
	// $WATTPLANE_CONSOLE_EMAIL and $WATTPLANE_CONSOLE_PASSWORD_HASH.
	Email        string `yaml:"email"`
	PasswordHash string `yaml:"password_hash"`
}

func defaults() config {
	return config{
		Listen:        ":8090",
		Inventory:     "localhost:9090",
		SimulatorURL:  "http://localhost:8020",
		ControllerURL: "http://localhost:8080",
		DocsURL:       "https://github.com/baazhq/wattplane/blob/main/docs/",
		SourceURL:     "https://github.com/baazhq/wattplane",
		Timeout:       3 * time.Second,
	}
}

// loadConfig works out the configuration from the command line: the
// defaults, then the file named by -config, then every flag that was
// given, then the environment for what the file leaves out of sign_in.
func loadConfig(args []string, getenv func(string) (string, bool)) (config, error) {
	cfg, def := defaults(), defaults()

	fs := flag.NewFlagSet("wattplane-console", flag.ContinueOnError)
	var (
		path = fs.String("config", "", "YAML file with the console's configuration; a flag given on the command line wins over the file")
		f    config
	)
	fs.StringVar(&f.Listen, "listen", def.Listen, "HTTP listen address of the pages")
	fs.StringVar(&f.Inventory, "inventory", def.Inventory, "address of the inventory manager's gRPC API")
	fs.StringVar(&f.SimulatorURL, "simulator-url", def.SimulatorURL, "HTTP address of the simulator")
	fs.StringVar(&f.ControllerURL, "controller-url", def.ControllerURL, "HTTP address of the site controller")
	fs.StringVar(&f.DocsURL, "docs-url", def.DocsURL, "where the Docs links lead")
	fs.StringVar(&f.EvccURL, "evcc-url", def.EvccURL, "the evcc address New site offers for a real Solar + battery site, such as http://192.168.1.20:7070; empty for none")
	fs.StringVar(&f.EvccLink, "evcc-link", def.EvccLink, "the address a browser opens for evcc's own pages, where \"Open evcc\" leads; empty for none")
	fs.StringVar(&f.SourceURL, "source-url", def.SourceURL, "where the Source code links lead: the source of this program, changes included")
	fs.BoolVar(&f.SeedDemoSites, "seed-demo-sites", def.SeedDemoSites, "make the local demo's two sites when there is no site")
	fs.Float64Var(&f.DemoGarageLimitW, "demo-garage-limit-w", def.DemoGarageLimitW, "grid connection of the demo's Apartment garage, in watts (default 5000)")
	fs.Float64Var(&f.DemoGaragePeakW, "demo-garage-peak-w", def.DemoGaragePeakW, "charger peak of the demo's Apartment garage, in watts (default 3500)")
	fs.StringVar(&f.AgentChart, "agent-chart", def.AgentChart, "address of the node agent's Helm chart in the install command the pages show")
	fs.StringVar(&f.AgentInventory, "agent-inventory", def.AgentInventory, "the inventory manager's host:port as the agents reach it, in the install command (default: -inventory)")
	fs.DurationVar(&f.Timeout, "timeout", def.Timeout, "longest wait for an answer from another program")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := configfile.Read(*path, &cfg); err != nil {
		return config{}, err
	}
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "listen":
			cfg.Listen = f.Listen
		case "inventory":
			cfg.Inventory = f.Inventory
		case "simulator-url":
			cfg.SimulatorURL = f.SimulatorURL
		case "controller-url":
			cfg.ControllerURL = f.ControllerURL
		case "docs-url":
			cfg.DocsURL = f.DocsURL
		case "evcc-url":
			cfg.EvccURL = f.EvccURL
		case "evcc-link":
			cfg.EvccLink = f.EvccLink
		case "source-url":
			cfg.SourceURL = f.SourceURL
		case "seed-demo-sites":
			cfg.SeedDemoSites = f.SeedDemoSites
		case "demo-garage-limit-w":
			cfg.DemoGarageLimitW = f.DemoGarageLimitW
		case "demo-garage-peak-w":
			cfg.DemoGaragePeakW = f.DemoGaragePeakW
		case "agent-chart":
			cfg.AgentChart = f.AgentChart
		case "agent-inventory":
			cfg.AgentInventory = f.AgentInventory
		case "timeout":
			cfg.Timeout = f.Timeout
		}
	})

	if cfg.SignIn.Email == "" {
		cfg.SignIn.Email, _ = getenv(_emailEnv)
	}
	if cfg.SignIn.PasswordHash == "" {
		cfg.SignIn.PasswordHash, _ = getenv(_passwordHashEnv)
	}
	cfg.AgentChart = strings.TrimSpace(cfg.AgentChart)
	cfg.AgentInventory = strings.TrimSpace(cfg.AgentInventory)
	if cfg.AgentInventory == "" {
		cfg.AgentInventory = cfg.Inventory
	}
	cfg.SignIn.Email = strings.TrimSpace(cfg.SignIn.Email)
	cfg.SignIn.PasswordHash = strings.TrimSpace(cfg.SignIn.PasswordHash)
	if key, ok := getenv(_sessionKeyEnv); ok && key != "" {
		cfg.sessionKey = []byte(key)
	}
	if key, ok := getenv(_tokenKeyEnv); ok {
		cfg.tokenKey = []byte(strings.TrimSpace(key))
	}
	if token, ok := getenv(_budgetTokenEnv); ok {
		cfg.budgetToken = strings.TrimSpace(token)
	}

	switch {
	case cfg.Listen == "":
		return config{}, errors.New("listen: an address is required")
	case cfg.Inventory == "":
		return config{}, errors.New("inventory: an address is required")
	case cfg.Timeout <= 0:
		return config{}, fmt.Errorf("timeout %s: must be positive", cfg.Timeout)
	case cfg.SignIn.Email == "":
		return config{}, fmt.Errorf("sign_in.email: an email is required, here or in $%s", _emailEnv)
	case !strings.Contains(cfg.SignIn.Email, "@"):
		return config{}, errors.New("sign_in.email: not an email address")
	case cfg.SignIn.PasswordHash == "":
		return config{}, fmt.Errorf("sign_in.password_hash: a bcrypt hash is required, here or in $%s", _passwordHashEnv)
	case cfg.sessionKey != nil && len(cfg.sessionKey) < _minSessionKey:
		return config{}, fmt.Errorf("$%s: must be at least %d characters", _sessionKeyEnv, _minSessionKey)
	case len(cfg.tokenKey) < sitetoken.MinKeyLen:
		return config{}, fmt.Errorf("$%s: a key of at least %d characters is required, and must stay the same: the site's token is made with it", _tokenKeyEnv, sitetoken.MinKeyLen)
	case strings.ContainsAny(cfg.AgentChart+cfg.AgentInventory, " \t\n'\"\\$`;&|"):
		return config{}, errors.New("agent_chart and agent_inventory: an address without spaces or shell characters")
	}
	if cfg.EvccURL = strings.TrimSpace(cfg.EvccURL); cfg.EvccURL != "" {
		u, err := url.Parse(cfg.EvccURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return config{}, fmt.Errorf("evcc_url %q: want an address such as http://192.168.1.20:7070", cfg.EvccURL)
		}
	}
	if cfg.EvccLink = strings.TrimSpace(cfg.EvccLink); cfg.EvccLink != "" {
		u, err := url.Parse(cfg.EvccLink)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return config{}, fmt.Errorf("evcc_link %q: want an address such as http://192.168.1.20:7070", cfg.EvccLink)
		}
	}
	if _, err := bcrypt.Cost([]byte(cfg.SignIn.PasswordHash)); err != nil {
		return config{}, errors.New("sign_in.password_hash: not a bcrypt hash; wattplane-console -hash-password makes one")
	}
	for key, value := range map[string]string{
		"simulator_url": cfg.SimulatorURL, "controller_url": cfg.ControllerURL, "docs_url": cfg.DocsURL,
		"source_url": cfg.SourceURL,
	} {
		u, err := url.Parse(value)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return config{}, fmt.Errorf("%s %q: want an address such as http://host:8020", key, value)
		}
	}
	return cfg, nil
}
