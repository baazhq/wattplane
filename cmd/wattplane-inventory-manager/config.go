// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/baazhq/wattplane/internal/configfile"
	"github.com/baazhq/wattplane/internal/inventorymanager"
)

const (
	_databaseURLEnv = "WATTPLANE_DATABASE_URL"
	// _agentTokenEnv is a token AgentService takes besides the site's own,
	// for a cluster whose agents start before a site exists, such as the
	// kind cluster. It comes from a Secret, so the config file has no key
	// for it.
	_agentTokenEnv = "WATTPLANE_AGENT_TOKEN" //nolint:gosec // the name of a variable, not a token
	// _budgetTokenEnv is the token every BudgetService call must carry:
	// what a system outside WattPlane sets the site's power budget with.
	// It comes from a Secret too. Without it BudgetService takes no call.
	_budgetTokenEnv = "WATTPLANE_BUDGET_TOKEN" //nolint:gosec // the name of a variable, not a token
)

// config is everything the inventory manager is told at start-up: the file
// named by -config, with any flag given on the command line put over it.
// The YAML names are the file's keys; docs/configuration.md describes each.
type config struct {
	// Listen is the gRPC listen address.
	Listen   string         `yaml:"listen"`
	Database databaseConfig `yaml:"database"`
	// The three below are what the settings of the same meaning start
	// with: agent.report_interval, inventory.node_stale_after and
	// inventory.limits_valid_for.
	ReportInterval time.Duration `yaml:"report_interval"`
	NodeStaleAfter time.Duration `yaml:"node_stale_after"`
	LimitsValidFor time.Duration `yaml:"limits_valid_for"`

	// agentToken is $WATTPLANE_AGENT_TOKEN; empty when it is not set.
	agentToken string
	// budgetToken is $WATTPLANE_BUDGET_TOKEN; empty when it is not set.
	budgetToken string
}

type databaseConfig struct {
	// URLFile is a file that holds the Postgres connection URL, such as a
	// mounted Secret. The URL carries the password, so the config file has
	// no key for the URL itself.
	URLFile string `yaml:"url_file"`
	// Migrate applies pending schema migrations at start.
	Migrate bool `yaml:"migrate"`

	// url is the URL in force: -database-url, the file or the environment.
	url string
}

func defaults() config {
	return config{
		Listen:         ":9090",
		Database:       databaseConfig{Migrate: true},
		ReportInterval: inventorymanager.DefaultReportInterval,
		NodeStaleAfter: inventorymanager.DefaultStaleAfter,
		LimitsValidFor: inventorymanager.DefaultLimitsValidFor,
	}
}

// loadConfig works out the configuration from the command line: the
// defaults, then the file named by -config, then every flag that was given.
// getenv is os.LookupEnv outside tests.
func loadConfig(args []string, getenv func(string) (string, bool)) (config, error) {
	cfg, def := defaults(), defaults()

	fs := flag.NewFlagSet("wattplane-inventory-manager", flag.ContinueOnError)
	var (
		path        = fs.String("config", "", "YAML file with the inventory manager's configuration; a flag given on the command line wins over the file")
		databaseURL = fs.String("database-url", "", "Postgres connection URL (default: the file named by database.url_file, then $"+_databaseURLEnv+")")
		f           config
	)
	fs.StringVar(&f.Listen, "listen", def.Listen, "gRPC listen address")
	fs.BoolVar(&f.Database.Migrate, "migrate", def.Database.Migrate, "apply pending schema migrations at start")
	fs.DurationVar(&f.ReportInterval, "report-interval", def.ReportInterval, "how often agents are told to report samples; the default of the agent.report_interval setting")
	fs.DurationVar(&f.NodeStaleAfter, "stale-after", def.NodeStaleAfter, "mark a node stale after this long without a report; the default of the inventory.node_stale_after setting")
	fs.DurationVar(&f.LimitsValidFor, "limits-valid-for", def.LimitsValidFor, "how long limits stay valid after the controller's last supply reading; the default of the inventory.limits_valid_for setting")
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
		case "migrate":
			cfg.Database.Migrate = f.Database.Migrate
		case "report-interval":
			cfg.ReportInterval = f.ReportInterval
		case "stale-after":
			cfg.NodeStaleAfter = f.NodeStaleAfter
		case "limits-valid-for":
			cfg.LimitsValidFor = f.LimitsValidFor
		}
	})

	switch {
	case *databaseURL != "":
		cfg.Database.url = *databaseURL
	case cfg.Database.URLFile != "":
		url, err := configfile.ReadSecret(cfg.Database.URLFile)
		if err != nil {
			return config{}, fmt.Errorf("database.url_file: %w", err)
		}
		cfg.Database.url = url
	default:
		cfg.Database.url, _ = getenv(_databaseURLEnv)
	}
	if token, ok := getenv(_agentTokenEnv); ok {
		cfg.agentToken = strings.TrimSpace(token)
	}
	if token, ok := getenv(_budgetTokenEnv); ok {
		cfg.budgetToken = strings.TrimSpace(token)
	}
	if cfg.Database.url == "" {
		return config{}, errors.New("no database: set database.url_file in the config file, $" + _databaseURLEnv + " or -database-url")
	}

	for _, d := range []struct {
		key string
		d   time.Duration
	}{
		{"report_interval", cfg.ReportInterval},
		{"node_stale_after", cfg.NodeStaleAfter},
		{"limits_valid_for", cfg.LimitsValidFor},
	} {
		if d.d <= 0 {
			return config{}, fmt.Errorf("%s %s: must be positive", d.key, d.d)
		}
	}
	return cfg, nil
}
