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

	"github.com/baazhq/wattplane/internal/configfile"
	"github.com/baazhq/wattplane/internal/driver/evcc"
)

// config is everything the site controller is told at start-up: the file
// named by -config, with any flag given on the command line put over it.
// The YAML names are the file's keys; docs/configuration.md describes each.
type config struct {
	// Inventory is the address of the inventory manager's gRPC API.
	Inventory string `yaml:"inventory"`
	// Listen is the HTTP listen address for /healthz and /status.
	Listen    string         `yaml:"listen"`
	Inverters inverterConfig `yaml:"inverters"`
	Site      siteConfig     `yaml:"site"`
	Evcc      evccConfig     `yaml:"evcc"`
	// The fields below are what the controller.* settings of the same
	// meaning start with.
	PollInterval     time.Duration `yaml:"poll_interval"`
	SupplyStaleAfter time.Duration `yaml:"supply_stale_after"`
	MarginWatts      float64       `yaml:"margin_watts"`
	MinRaiseWatts    float64       `yaml:"min_raise_watts"`
	RaiseCooldown    time.Duration `yaml:"raise_cooldown"`
	// ReserveMarginPct is how many points of charge above the reserve the
	// plan leaves in the batteries when it paces them.
	ReserveMarginPct float64 `yaml:"reserve_margin_pct"`
	// NightAllowancePct is extra energy counted for the night, in percent,
	// when a time to be ready for the night by is stored.
	NightAllowancePct float64 `yaml:"night_allowance_pct"`
	// IdleRelease says whether idle GPUs give up their power, IdleBelowPct
	// the use below which a GPU is idle, and IdleAfter how long it must
	// stay idle first.
	IdleRelease  bool          `yaml:"idle_release"`
	IdleBelowPct float64       `yaml:"idle_below_pct"`
	IdleAfter    time.Duration `yaml:"idle_after"`
	// OutsideBudgetRequired says whether every GPU goes to its safe limit
	// while no budget from outside is in force.
	OutsideBudgetRequired bool `yaml:"outside_budget_required"`
}

type siteConfig struct {
	// TimeZone is the IANA name of the time zone the site keeps its clock
	// in, such as "Australia/Brisbane". A time of day in a setting is a
	// time on this clock.
	TimeZone string `yaml:"time_zone"`
	// location is TimeZone, loaded.
	location *time.Location
}

// evccConfig is the evcc a real site's solar and battery are read
// through. WattPlane only asks it GET /api/state.
type evccConfig struct {
	// URL is where evcc answers, such as http://192.168.1.20:7070. Empty
	// means none is set.
	URL string `yaml:"url"`
	// Timeout bounds one read.
	Timeout time.Duration `yaml:"timeout"`
}

type inverterConfig struct {
	// Addresses are the Modbus TCP addresses of the SunSpec inverters.
	Addresses []string `yaml:"addresses"`
	// Unit is the Modbus unit ID.
	Unit uint `yaml:"unit"`
	// Timeout bounds one request. Also the controller.inverter_timeout
	// setting.
	Timeout time.Duration `yaml:"timeout"`
}

func defaults() config {
	return config{
		Inventory:        "localhost:9090",
		Listen:           ":8080",
		Inverters:        inverterConfig{Addresses: []string{"localhost:5020"}, Unit: 1, Timeout: 3 * time.Second},
		Site:             siteConfig{TimeZone: "UTC", location: time.UTC},
		Evcc:             evccConfig{Timeout: evcc.DefaultTimeout},
		PollInterval:     2 * time.Second,
		SupplyStaleAfter: 15 * time.Second,
		MinRaiseWatts:    5,
		RaiseCooldown:    2 * time.Second,
		IdleBelowPct:     5,
		IdleAfter:        5 * time.Minute,
	}
}

// loadConfig works out the configuration from the command line: the
// defaults, then the file named by -config, then every flag that was given.
func loadConfig(args []string) (config, error) {
	cfg, def := defaults(), defaults()

	fs := flag.NewFlagSet("wattplane-controller", flag.ContinueOnError)
	var (
		path  = fs.String("config", "", "YAML file with the site controller's configuration; a flag given on the command line wins over the file")
		addrs = fs.String("addrs", strings.Join(def.Inverters.Addresses, ","), "comma-separated Modbus TCP addresses of SunSpec inverters")
		f     config
	)
	fs.UintVar(&f.Inverters.Unit, "unit", def.Inverters.Unit, "Modbus unit ID")
	fs.DurationVar(&f.Inverters.Timeout, "timeout", def.Inverters.Timeout, "Modbus request timeout")
	fs.StringVar(&f.Inventory, "inventory", def.Inventory, "address of the inventory manager's gRPC API")
	fs.StringVar(&f.Site.TimeZone, "site-time-zone", def.Site.TimeZone, "IANA name of the time zone the site keeps its clock in")
	fs.StringVar(&f.Listen, "listen", def.Listen, "HTTP listen address for /healthz and /status")
	fs.DurationVar(&f.PollInterval, "poll-interval", def.PollInterval, "supply poll and decision loop interval")
	fs.DurationVar(&f.SupplyStaleAfter, "stale-after", def.SupplyStaleAfter, "mark supply stale after this duration without fresh readings")
	fs.Float64Var(&f.MarginWatts, "margin-w", def.MarginWatts, "safety margin in watts subtracted from available site power")
	fs.Float64Var(&f.MinRaiseWatts, "min-raise-w", def.MinRaiseWatts, "minimum watt increase before raising a GPU limit")
	fs.DurationVar(&f.RaiseCooldown, "raise-cooldown", def.RaiseCooldown, "minimum time between upward GPU limit changes")
	fs.Float64Var(&f.ReserveMarginPct, "reserve-margin-pct", def.ReserveMarginPct, "points of charge above the reserve that the plan leaves in the batteries when it paces them, from 0 to 30")
	fs.Float64Var(&f.NightAllowancePct, "night-allowance-pct", def.NightAllowancePct, "extra energy counted for the night, in percent from 0 to 50, when a time to be ready for the night by is stored")
	fs.BoolVar(&f.IdleRelease, "idle-release", def.IdleRelease, "idle GPUs give up their power: each goes to its lowest limit, and what it held is shared among the working GPUs")
	fs.Float64Var(&f.IdleBelowPct, "idle-below-pct", def.IdleBelowPct, "a GPU whose use is below this, in percent from 0 to 100, is idle")
	fs.DurationVar(&f.IdleAfter, "idle-after", def.IdleAfter, "how long a GPU must stay idle before it gives up its power")
	fs.StringVar(&f.Evcc.URL, "evcc-url", def.Evcc.URL, "where the evcc of a real site answers, such as http://192.168.1.20:7070; empty for none")
	fs.DurationVar(&f.Evcc.Timeout, "evcc-timeout", def.Evcc.Timeout, "how long one read of evcc may take")
	fs.BoolVar(&f.OutsideBudgetRequired, "outside-budget-required", def.OutsideBudgetRequired, "with no budget from outside in force, every GPU goes to its safe limit until one arrives")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	// A list in the file takes the place of the default list; it is not
	// added to it.
	cfg.Inverters.Addresses = nil
	if err := configfile.Read(*path, &cfg); err != nil {
		return config{}, err
	}
	if cfg.Inverters.Addresses == nil {
		cfg.Inverters.Addresses = def.Inverters.Addresses
	}

	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "addrs":
			cfg.Inverters.Addresses = strings.Split(*addrs, ",")
		case "unit":
			cfg.Inverters.Unit = f.Inverters.Unit
		case "timeout":
			cfg.Inverters.Timeout = f.Inverters.Timeout
		case "inventory":
			cfg.Inventory = f.Inventory
		case "listen":
			cfg.Listen = f.Listen
		case "site-time-zone":
			cfg.Site.TimeZone = f.Site.TimeZone
		case "poll-interval":
			cfg.PollInterval = f.PollInterval
		case "stale-after":
			cfg.SupplyStaleAfter = f.SupplyStaleAfter
		case "margin-w":
			cfg.MarginWatts = f.MarginWatts
		case "min-raise-w":
			cfg.MinRaiseWatts = f.MinRaiseWatts
		case "raise-cooldown":
			cfg.RaiseCooldown = f.RaiseCooldown
		case "reserve-margin-pct":
			cfg.ReserveMarginPct = f.ReserveMarginPct
		case "night-allowance-pct":
			cfg.NightAllowancePct = f.NightAllowancePct
		case "idle-release":
			cfg.IdleRelease = f.IdleRelease
		case "idle-below-pct":
			cfg.IdleBelowPct = f.IdleBelowPct
		case "idle-after":
			cfg.IdleAfter = f.IdleAfter
		case "outside-budget-required":
			cfg.OutsideBudgetRequired = f.OutsideBudgetRequired
		case "evcc-url":
			cfg.Evcc.URL = f.Evcc.URL
		case "evcc-timeout":
			cfg.Evcc.Timeout = f.Evcc.Timeout
		}
	})

	var addresses []string
	for _, a := range cfg.Inverters.Addresses {
		if a = strings.TrimSpace(a); a != "" {
			addresses = append(addresses, a)
		}
	}
	cfg.Inverters.Addresses = addresses
	cfg.Evcc.URL = strings.TrimSpace(cfg.Evcc.URL)
	if cfg.Evcc.URL != "" {
		u, err := url.Parse(cfg.Evcc.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return config{}, fmt.Errorf("evcc.url %q: want an address such as http://192.168.1.20:7070", cfg.Evcc.URL)
		}
	}

	switch {
	case len(cfg.Inverters.Addresses) == 0:
		return config{}, errors.New("inverters.addresses: at least one inverter is required")
	case cfg.Inverters.Unit > 247:
		return config{}, fmt.Errorf("inverters.unit %d: must be 0-247", cfg.Inverters.Unit)
	case cfg.Inverters.Timeout <= 0:
		return config{}, fmt.Errorf("inverters.timeout %s: must be positive", cfg.Inverters.Timeout)
	case cfg.Evcc.Timeout <= 0:
		return config{}, fmt.Errorf("evcc.timeout %s: must be positive", cfg.Evcc.Timeout)
	case cfg.PollInterval <= 0:
		return config{}, fmt.Errorf("poll_interval %s: must be positive", cfg.PollInterval)
	case cfg.SupplyStaleAfter <= 0:
		return config{}, fmt.Errorf("supply_stale_after %s: must be positive", cfg.SupplyStaleAfter)
	case cfg.RaiseCooldown < 0:
		return config{}, fmt.Errorf("raise_cooldown %s: must not be negative", cfg.RaiseCooldown)
	case cfg.MarginWatts < 0:
		return config{}, fmt.Errorf("margin_watts %v: must not be negative", cfg.MarginWatts)
	case cfg.MinRaiseWatts < 0:
		return config{}, fmt.Errorf("min_raise_watts %v: must not be negative", cfg.MinRaiseWatts)
	case !(cfg.ReserveMarginPct >= 0 && cfg.ReserveMarginPct <= 30):
		return config{}, fmt.Errorf("reserve_margin_pct %v: must be from 0 to 30", cfg.ReserveMarginPct)
	case !(cfg.NightAllowancePct >= 0 && cfg.NightAllowancePct <= 50):
		return config{}, fmt.Errorf("night_allowance_pct %v: must be from 0 to 50", cfg.NightAllowancePct)
	case !(cfg.IdleBelowPct >= 0 && cfg.IdleBelowPct <= 100):
		return config{}, fmt.Errorf("idle_below_pct %v: must be from 0 to 100", cfg.IdleBelowPct)
	case cfg.IdleAfter < 0:
		return config{}, fmt.Errorf("idle_after %s: must not be negative", cfg.IdleAfter)
	}
	loc, err := loadTimeZone(cfg.Site.TimeZone)
	if err != nil {
		return config{}, fmt.Errorf("site.time_zone %q: %w", cfg.Site.TimeZone, err)
	}
	cfg.Site.location = loc
	return cfg, nil
}

// loadTimeZone loads an IANA time zone by its name, from the copy of the
// time zone database built into the program when the machine has none.
// "Local" is not a name: it would mean whatever zone the machine is set to.
func loadTimeZone(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, errors.New("want an IANA time zone name such as UTC or Australia/Brisbane")
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, errors.New("not an IANA time zone name this program knows")
	}
	return loc, nil
}
