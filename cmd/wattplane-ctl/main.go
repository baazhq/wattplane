// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command wattplane-ctl shows and changes the settings stored in the
// inventory manager, sets the budget from outside, switches the scenario
// of the mock inverter, and exports a run and reports on it.
//
//	wattplane-ctl sites                          list the sites with their ids
//	wattplane-ctl -site 3 settings               a real site's settings, by its id
//	wattplane-ctl settings                       list every setting
//	wattplane-ctl set gpu.safe_limit=150         store a value
//	wattplane-ctl set agent.report_interval=1s agent.limit_mode=autonomous
//	wattplane-ctl set gpu.safe_limit=            remove the stored value
//	wattplane-ctl budget set 2000W --for 10m --source demo
//	                                             compute may use 2,000 W for ten minutes
//	wattplane-ctl budget clear                   end the budget in force
//	wattplane-ctl budget status [--json]         the budget, what compute draws, whether it is met
//	wattplane-ctl gpus                           every GPU on one tab-separated line
//	wattplane-ctl await -limits wanted -within 10s
//	                                             wait until every GPU enforces its wanted limit
//	wattplane-ctl await -set agent.limit_mode=restore -limits default
//	                                             store a setting, then wait for the default limits
//	wattplane-ctl await -limits unchanged -within 30s
//	                                             fail if any GPU's enforced limit changes
//	wattplane-ctl scenario                       show the mock inverter's scenarios
//	wattplane-ctl scenario at_reserve            switch the mock inverter to one
//	wattplane-ctl export -from T -label NAME -out DIR [-to T] [-sim-url URL]
//	                                             write a run's history as CSV files
//	wattplane-ctl report DIR                     print the numbers of an exported run
//	wattplane-ctl report -html FILE DIR...       write one HTML file about some runs
//
// A change to a setting reaches the node agents and the site controller
// with their next call to the inventory manager. Nothing is restarted.
//
// With no -site a command is about the simulated side. With -site and a
// real site's id, settings, set, gpus, await and export are about that
// site.
//
// The budget commands need $WATTPLANE_BUDGET_TOKEN: a real site's cap
// token, or the inventory manager's budget token for the simulated side.
// The token names the site, so they need no -site.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

const (
	_inventoryEnv = "WATTPLANE_INVENTORY"
	_simEnv       = "WATTPLANE_SIM"
	_timeout      = 10 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "wattplane-ctl:", err)
		os.Exit(1)
	}
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func run(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("wattplane-ctl", flag.ContinueOnError)
	inventoryAddr := fs.String("inventory", envOr(_inventoryEnv, "localhost:9090"),
		"address of the inventory manager's gRPC API (default: $"+_inventoryEnv+", then localhost:9090)")
	simURL := fs.String("sim", envOr(_simEnv, "http://localhost:8020"),
		"URL of the mock inverter's HTTP control (default: $"+_simEnv+", then http://localhost:8020)")
	site := fs.Int64("site", 0,
		"id of the real site the command is about, as `wattplane-ctl sites` lists it (default: the simulated side)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: wattplane-ctl [flags] sites | settings | set KEY=VALUE... | budget set|clear|status ... | gpus | await FLAGS | scenario [ID] | export FLAGS | report [-html FILE] DIR...")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *site < 0 {
		return fmt.Errorf("-site %d: want a site's id, as `wattplane-ctl sites` lists it", *site)
	}
	ctx = withSite(ctx, *site)

	// An export reads a whole run and takes its own, longer, time.
	whole := ctx
	ctx, cancel := context.WithTimeout(ctx, _timeout)
	defer cancel()

	switch cmd, rest := fs.Arg(0), fs.Args(); cmd {
	case "sites":
		return sites(ctx, out, *inventoryAddr, rest[1:])
	case "settings":
		if len(rest) != 1 {
			return errors.New("settings takes no argument")
		}
		return withSettings(*inventoryAddr, func(c inventoryv1.SettingsServiceClient) error {
			resp, err := c.ListSettings(ctx, &inventoryv1.ListSettingsRequest{})
			if err != nil {
				return rpcError(err)
			}
			return printSettings(out, resp.GetSettings())
		})
	case "set":
		req := &inventoryv1.UpdateSettingsRequest{}
		for _, arg := range rest[1:] {
			key, value, ok := strings.Cut(arg, "=")
			if !ok || key == "" {
				return fmt.Errorf("%q: want KEY=VALUE", arg)
			}
			req.Changes = append(req.Changes, &inventoryv1.SettingChange{Key: key, Value: value})
		}
		if len(req.GetChanges()) == 0 {
			return errors.New("set needs at least one KEY=VALUE")
		}
		return withSettings(*inventoryAddr, func(c inventoryv1.SettingsServiceClient) error {
			resp, err := c.UpdateSettings(ctx, req)
			if err != nil {
				return rpcError(err)
			}
			return printSettings(out, resp.GetSettings())
		})
	case "budget":
		return budget(ctx, out, *inventoryAddr, rest[1:])
	case "scenario":
		if len(rest) > 2 {
			return errors.New("scenario takes at most one scenario ID")
		}
		return scenario(ctx, out, *simURL, fs.Arg(1))
	case "gpus":
		return gpus(ctx, out, *inventoryAddr, rest[1:])
	case "await":
		// A wait takes its own time.
		return await(whole, out, *inventoryAddr, rest[1:])
	case "export":
		return export(whole, out, *inventoryAddr, rest[1:])
	case "report":
		return reportRuns(out, rest[1:])
	case "":
		fs.Usage()
		return errors.New("no command")
	default:
		return fmt.Errorf("unknown command %q: want sites, settings, set, budget, gpus, await, scenario, export or report", cmd)
	}
}

// withSettings calls fn with a client of the inventory manager's settings.
func withSettings(addr string, fn func(inventoryv1.SettingsServiceClient) error) error {
	conn, err := grpc.NewClient(addr, dialOptions()...)
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", addr, err)
	}
	err = fn(inventoryv1.NewSettingsServiceClient(conn))
	return errors.Join(err, conn.Close())
}

// rpcError returns what the inventory manager said, without gRPC's wrapping.
func rpcError(err error) error {
	if st, ok := status.FromError(err); ok {
		return fmt.Errorf("%s: %s", st.Code(), st.Message())
	}
	return err
}

func printSettings(out io.Writer, settings []*inventoryv1.Setting) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "SETTING\tSTORED\tWITHOUT A STORED VALUE\tRANGE")
	for _, s := range settings {
		stored := s.GetValue()
		if stored == "" {
			stored = "-"
		}
		def := s.GetDefaultValue()
		if def == "" {
			def = "-"
		}
		if s.GetDefaultFromFlag() {
			def = "each program's flag (" + def + ")"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.GetKey(), stored, def, rangeOf(s))
	}
	// A failed write shows in Flush.
	return w.Flush()
}

func rangeOf(s *inventoryv1.Setting) string {
	unit := ""
	switch s.GetKind() {
	case inventoryv1.SettingKind_SETTING_KIND_WATTS:
		unit = " W"
	case inventoryv1.SettingKind_SETTING_KIND_PERCENT:
		unit = " %"
	case inventoryv1.SettingKind_SETTING_KIND_WATT_HOURS:
		unit = " Wh"
	case inventoryv1.SettingKind_SETTING_KIND_TEXT:
		if s.GetMaxValue() != "" {
			return "up to " + s.GetMaxValue() + " characters"
		}
		return ""
	}
	from := "from "
	if s.GetMinExclusive() {
		from = "above "
	}
	switch {
	case len(s.GetChoices()) > 0:
		return strings.Join(s.GetChoices(), " | ")
	case s.GetMinValue() != "" && s.GetMaxValue() != "":
		return s.GetMinValue() + " to " + s.GetMaxValue() + unit
	case s.GetMinValue() != "":
		return from + s.GetMinValue() + unit
	case s.GetMaxValue() != "":
		return "up to " + s.GetMaxValue() + unit
	default:
		return ""
	}
}

// scenario switches the mock inverter to the scenario id, or with no id
// lists its scenarios.
func scenario(ctx context.Context, out io.Writer, simURL, id string) error {
	method, path := http.MethodGet, "/scenarios"
	if id != "" {
		method, path = http.MethodPost, "/scenario/"+url.PathEscape(id)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(simURL, "/")+path, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("mock inverter at %s: %w", simURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("mock inverter at %s: %w", simURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		var msg struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &msg) == nil && msg.Error != "" {
			return errors.New(msg.Error)
		}
		return fmt.Errorf("mock inverter at %s: %s", simURL, resp.Status)
	}
	_, err = out.Write(body)
	return err
}
