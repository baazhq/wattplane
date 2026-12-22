// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"errors"
	"flag"
	"fmt"
	"time"

	"github.com/baazhq/wattplane/internal/configfile"
	"github.com/baazhq/wattplane/internal/mock"
)

// config is everything the mock inverter is told at start-up: the file
// named by -config, with any flag given on the command line put over it.
// The YAML names are the file's keys; docs/configuration.md describes each.
type config struct {
	// Data is the file with the scenarios to serve.
	Data string `yaml:"data"`
	// Scenario is the scenario served first.
	Scenario string `yaml:"scenario"`
	// Listen is the Modbus TCP listen address.
	Listen string `yaml:"listen"`
	// Unit is the Modbus unit ID answered.
	Unit uint `yaml:"unit"`
	// Cycle steps through the scenarios at this interval. Zero stays on
	// one.
	Cycle time.Duration `yaml:"cycle"`
	// HTTPListen is the HTTP control listen address. Empty turns it off.
	HTTPListen string `yaml:"http_listen"`
	// TraceDir is the directory of the trace files GET /traces lists and
	// POST /replay plays by name.
	TraceDir string `yaml:"trace_dir"`
	// Replay, when the file has the block, is the site a replay simulates.
	// With a trace in it the simulator starts on a replay of that trace in
	// place of the scenarios; without one it starts on the scenarios, and
	// a replay is started with POST /replay.
	Replay *replayConfig `yaml:"replay"`

	// BestHold, set by the flag -best-hold, is the fleet to print the best
	// held limit for, in place of serving anything.
	BestHold *mock.Fleet `yaml:"-"`
	// BestHoldMarginPct, set by the flag -margin-pct, is how many points
	// of charge above the reserve that limit keeps the battery.
	BestHoldMarginPct float64 `yaml:"-"`
	// BestHoldDays, set by the flag -days, is how many days of 24 site
	// hours that limit is played through.
	BestHoldDays int `yaml:"-"`
}

// replayConfig is the file's replay block.
type replayConfig struct {
	// Trace is the trace file to play from the start. Empty starts on the
	// scenarios.
	Trace string `yaml:"trace"`
	// Speed is how many seconds of site time pass in one second.
	Speed float64 `yaml:"speed"`
	// Start is the time of day on the trace's clock to start at, as HH:MM.
	Start string `yaml:"start"`
	// Loop starts the trace again at midnight.
	Loop bool `yaml:"loop"`
	// DayScalePct scales the trace day by day, in percent: the n-th number
	// is for the n-th day of the run, and later days use the last.
	DayScalePct []float64 `yaml:"day_scale_pct"`
	// Inventory is the address of the inventory manager the load is read
	// from. Empty means no load.
	Inventory string `yaml:"inventory"`
	// Site is the site's fixed numbers.
	Site mock.Site `yaml:"site"`

	// start is Start as a time since midnight.
	start time.Duration
}

// check fills in the block's defaults and checks it.
func (r *replayConfig) check() error {
	if r.Speed == 0 {
		r.Speed = 1
	}
	if r.Speed < 0 {
		return fmt.Errorf("replay.speed %v: must be above zero", r.Speed)
	}
	if r.Start == "" {
		r.Start = "00:00"
	}
	at, err := time.Parse("15:04", r.Start)
	if err != nil {
		return fmt.Errorf("replay.start %q: want a time of day such as \"14:00\"", r.Start)
	}
	r.start = time.Duration(at.Hour())*time.Hour + time.Duration(at.Minute())*time.Minute
	for i, pct := range r.DayScalePct {
		if !(pct >= 0 && pct <= 100) {
			return fmt.Errorf("replay.day_scale_pct: number %d is %v, must be from 0 to 100", i+1, pct)
		}
	}
	if err := r.Site.Check(); err != nil {
		return fmt.Errorf("replay.%w", err)
	}
	return nil
}

func defaults() config {
	return config{
		Data:       "testdata/wattplane-sunspec-mock.yaml",
		Scenario:   "night_discharge",
		Listen:     ":5020",
		Unit:       1,
		HTTPListen: ":8020",
		TraceDir:   "testdata/traces",
	}
}

// loadConfig works out the configuration from the command line: the
// defaults, then the file named by -config, then every flag that was given.
func loadConfig(args []string) (config, error) {
	cfg, def := defaults(), defaults()

	fs := flag.NewFlagSet("wattplane-sim", flag.ContinueOnError)
	var (
		path = fs.String("config", "", "YAML file with the mock inverter's configuration; a flag given on the command line wins over the file")
		f    config
	)
	fs.StringVar(&f.Data, "data", def.Data, "mock data file")
	fs.StringVar(&f.Scenario, "scenario", def.Scenario, "scenario to serve first")
	fs.StringVar(&f.Listen, "addr", def.Listen, "Modbus TCP listen address")
	fs.UintVar(&f.Unit, "unit", def.Unit, "Modbus unit ID to answer")
	fs.DurationVar(&f.Cycle, "cycle", def.Cycle, "step through the scenarios in order at this interval (0: stay on one)")
	fs.StringVar(&f.HTTPListen, "http", def.HTTPListen, "HTTP control listen address (empty: off)")
	fs.StringVar(&f.TraceDir, "trace-dir", def.TraceDir, "directory of the trace files")
	var (
		bestHold = fs.Bool("best-hold", false, "print the highest limit, in watts, that every GPU can be held at through 24 site hours of the replay without the site going dark, and exit; needs a replay block in the config file")
		fleet    mock.Fleet
	)
	fs.IntVar(&fleet.GPUs, "gpus", 0, "with -best-hold: the number of GPUs")
	fs.Float64Var(&fleet.BaseW, "base-w", 0, "with -best-hold: what the servers draw without their GPUs, all together, in watts")
	fs.Float64Var(&fleet.MinW, "min-w", 0, "with -best-hold: a GPU's lowest limit, in watts")
	fs.Float64Var(&fleet.MaxW, "max-w", 0, "with -best-hold: a GPU's highest limit, in watts")
	marginPct := fs.Float64("margin-pct", 0, "with -best-hold: the points of charge above the reserve the limit keeps the battery at or above, as controller.reserve_margin does for the controller's plan; under 1 counts as 1")
	days := fs.Int("days", 1, "with -best-hold: how many times 24 site hours to play from the start time, with the day scales of the config file")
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
		case "data":
			cfg.Data = f.Data
		case "scenario":
			cfg.Scenario = f.Scenario
		case "addr":
			cfg.Listen = f.Listen
		case "unit":
			cfg.Unit = f.Unit
		case "cycle":
			cfg.Cycle = f.Cycle
		case "http":
			cfg.HTTPListen = f.HTTPListen
		case "trace-dir":
			cfg.TraceDir = f.TraceDir
		}
	})

	switch {
	case cfg.Unit > 247:
		return config{}, fmt.Errorf("unit %d: must be 0-247", cfg.Unit)
	case cfg.Cycle < 0:
		return config{}, fmt.Errorf("cycle %s: must not be negative", cfg.Cycle)
	}
	if cfg.Replay != nil {
		if err := cfg.Replay.check(); err != nil {
			return config{}, err
		}
	}
	if *bestHold {
		if cfg.Replay == nil || cfg.Replay.Trace == "" {
			return config{}, errors.New("-best-hold: the config file has no replay block with a trace")
		}
		cfg.BestHold = &fleet
		cfg.BestHoldMarginPct = *marginPct
		if *days < 1 {
			return config{}, fmt.Errorf("-days %d: must be 1 or more", *days)
		}
		cfg.BestHoldDays = *days
	}
	return cfg, nil
}
