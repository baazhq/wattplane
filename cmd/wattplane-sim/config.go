package main

import (
	"flag"
	"fmt"
	"time"

	"github.com/baazhq/wattplane/internal/configfile"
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
}

func defaults() config {
	return config{
		Data:       "testdata/wattplane-sunspec-mock.yaml",
		Scenario:   "night_discharge",
		Listen:     ":5020",
		Unit:       1,
		HTTPListen: ":8020",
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
		}
	})

	switch {
	case cfg.Unit > 247:
		return config{}, fmt.Errorf("unit %d: must be 0-247", cfg.Unit)
	case cfg.Cycle < 0:
		return config{}, fmt.Errorf("cycle %s: must not be negative", cfg.Cycle)
	}
	return cfg, nil
}
