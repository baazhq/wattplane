// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

const (
	// _exportTimeout bounds one export: a day replayed in ten minutes is a
	// few thousand rows.
	_exportTimeout = 5 * time.Minute
)

// export writes what the inventory manager stored between two moments of
// real time as CSV files, with a run.json that says what the run was.
func export(ctx context.Context, out io.Writer, inventoryAddr string, args []string) error {
	fs := flag.NewFlagSet("wattplane-ctl export", flag.ContinueOnError)
	var (
		from   = fs.String("from", "", "real start of the run, as RFC 3339, such as 2026-05-01T09:00:00Z")
		to     = fs.String("to", "", "real end of the run, as RFC 3339 (default: now)")
		label  = fs.String("label", "", "the run's name, shown in its report")
		simURL = fs.String("sim-url", "", "URL of the mock inverter's HTTP control; its /state is kept in run.json (default: none)")
		dir    = fs.String("out", "", "directory to write the files into; made if need be")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("export: unexpected argument %q", fs.Arg(0))
	case *from == "" || *label == "" || *dir == "":
		return errors.New("export needs -from, -label and -out")
	}
	meta := report.Meta{Label: *label, To: time.Now().UTC()}
	var err error
	if meta.From, err = time.Parse(time.RFC3339, *from); err != nil {
		return fmt.Errorf("-from %q: want a time such as 2026-05-01T09:00:00Z", *from)
	}
	if *to != "" {
		if meta.To, err = time.Parse(time.RFC3339, *to); err != nil {
			return fmt.Errorf("-to %q: want a time such as 2026-05-01T09:10:00Z", *to)
		}
	}
	if !meta.To.After(meta.From) {
		return fmt.Errorf("-to %s is not after -from %s", meta.To.Format(time.RFC3339), meta.From.Format(time.RFC3339))
	}

	ctx, cancel := context.WithTimeout(ctx, _exportTimeout)
	defer cancel()

	if *simURL != "" {
		if meta.Sim, err = simState(ctx, *simURL); err != nil {
			return err
		}
	}

	// Unencrypted: docs/install.md says so under "What it does not do".
	conn, err := grpc.NewClient(inventoryAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", inventoryAddr, err)
	}
	defer func() { _ = conn.Close() }()
	// Every row of the run's window, oldest first.
	run, err := report.Fetch(ctx, inventoryv1.NewQueryServiceClient(conn), meta.From, meta.To)
	if err != nil {
		return rpcError(err)
	}
	// What Fetch read of the servers goes with the label and the times.
	meta.GPUMode, meta.GPUModels = run.Meta.GPUMode, run.Meta.GPUModels
	run.Meta = meta
	settings, err := inventoryv1.NewSettingsServiceClient(conn).ListSettings(ctx, &inventoryv1.ListSettingsRequest{})
	if err != nil {
		return rpcError(err)
	}
	run.AddSettings(settings.GetSettings())

	if err := report.Write(*dir, run); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s: %d supply readings, %d decisions, %d GPU samples, %d node power readings, %d settings, %d GPUs, %d budgets from outside in %s\n",
		*label, len(run.Readings), len(run.Decisions), len(run.Samples), len(run.NodePower), len(run.Settings), len(run.GPUs), len(run.Budgets), *dir)
	return err
}

// simState returns the mock inverter's /state.
func simState(ctx context.Context, simURL string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(simURL, "/")+"/state", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mock inverter at %s: %w", simURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("mock inverter at %s: %w", simURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mock inverter at %s: GET /state: %s", simURL, resp.Status)
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("mock inverter at %s: GET /state did not answer with JSON", simURL)
	}
	return body, nil
}

// reportRuns prints the numbers of one exported run, or with -html writes
// one HTML file about one or more.
func reportRuns(out io.Writer, args []string) error {
	fs := flag.NewFlagSet("wattplane-ctl report", flag.ContinueOnError)
	htmlFile := fs.String("html", "", "write one self-contained HTML file about every run named, instead of printing one run's numbers; - writes it to standard output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dirs := fs.Args()
	switch {
	case len(dirs) == 0:
		return errors.New("report needs the directory of an exported run")
	case *htmlFile == "" && len(dirs) > 1:
		return errors.New("report prints one run; with -html FILE it takes more")
	}
	runs := make([]*report.Run, len(dirs))
	for i, dir := range dirs {
		run, err := report.Load(dir)
		if err != nil {
			return err
		}
		runs[i] = run
	}
	switch *htmlFile {
	case "":
		return report.WriteText(out, report.Summarize(runs[0]), runs[0].Meta.Zone())
	case "-":
		// For a program with no way to copy a file out of where it runs.
		return report.WriteHTML(out, runs)
	}

	f, err := os.Create(*htmlFile)
	if err != nil {
		return err
	}
	if err := report.WriteHTML(f, runs); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "wrote %s: %d run(s)\n", *htmlFile, len(runs))
	return err
}
