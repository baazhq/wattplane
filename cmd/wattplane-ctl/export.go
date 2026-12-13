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
	"sort"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

const (
	// _exportTimeout bounds one export: a day replayed in ten minutes is a
	// few thousand rows.
	_exportTimeout = 5 * time.Minute
	_exportPage    = 1000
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
	run := &report.Run{Meta: report.Meta{Label: *label, To: time.Now().UTC()}}
	var err error
	if run.Meta.From, err = time.Parse(time.RFC3339, *from); err != nil {
		return fmt.Errorf("-from %q: want a time such as 2026-05-01T09:00:00Z", *from)
	}
	if *to != "" {
		if run.Meta.To, err = time.Parse(time.RFC3339, *to); err != nil {
			return fmt.Errorf("-to %q: want a time such as 2026-05-01T09:10:00Z", *to)
		}
	}
	if !run.Meta.To.After(run.Meta.From) {
		return fmt.Errorf("-to %s is not after -from %s", run.Meta.To.Format(time.RFC3339), run.Meta.From.Format(time.RFC3339))
	}

	ctx, cancel := context.WithTimeout(ctx, _exportTimeout)
	defer cancel()

	if *simURL != "" {
		if run.Meta.Sim, err = simState(ctx, *simURL); err != nil {
			return err
		}
	}

	// Unencrypted for now; mutual TLS comes before any real site.
	conn, err := grpc.NewClient(inventoryAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", inventoryAddr, err)
	}
	defer func() { _ = conn.Close() }()
	if err := fetchRun(ctx, conn, run); err != nil {
		return rpcError(err)
	}

	if err := report.Write(*dir, run); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s: %d supply readings, %d decisions, %d GPU samples, %d node power readings, %d settings in %s\n",
		*label, len(run.Readings), len(run.Decisions), len(run.Samples), len(run.NodePower), len(run.Settings), *dir)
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
		return nil, fmt.Errorf("mock inverter at %s: GET /state: %s; only a replay has a state", simURL, resp.Status)
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("mock inverter at %s: GET /state did not answer with JSON", simURL)
	}
	return body, nil
}

// fetchRun reads every row of the run's window from the inventory manager,
// oldest first.
func fetchRun(ctx context.Context, conn *grpc.ClientConn, run *report.Run) error {
	query := inventoryv1.NewQueryServiceClient(conn)
	start, end := timestamppb.New(run.Meta.From), timestamppb.New(run.Meta.To)

	for token := ""; ; {
		resp, err := query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{
			StartTime: start, EndTime: end, PageSize: _exportPage, PageToken: token,
		})
		if err != nil {
			return err
		}
		for _, r := range resp.GetReadings() {
			run.Readings = append(run.Readings, readingOf(r))
		}
		if token = resp.GetNextPageToken(); token == "" {
			break
		}
	}
	for token := ""; ; {
		resp, err := query.ListDecisions(ctx, &inventoryv1.ListDecisionsRequest{
			StartTime: start, EndTime: end, PageSize: _exportPage, PageToken: token,
		})
		if err != nil {
			return err
		}
		for _, d := range resp.GetDecisions() {
			run.Decisions = append(run.Decisions, report.Decision{
				ID: d.GetId(), DecidedAt: d.GetDecidedAt().AsTime(), Cluster: d.GetCluster(), Node: d.GetNodeName(),
				GPU: d.GetGpuUuid(), OldLimitMW: d.GetOldLimitMw(), NewLimitMW: d.GetNewLimitMw(), Reason: d.GetReason(),
				AvailableSiteMW: d.GetAvailableSiteMw(), Stale: d.GetStale(), ReadingID: d.GetSupplyReadingId(),
				Class: className(d.GetWorkloadClass()),
			})
		}
		if token = resp.GetNextPageToken(); token == "" {
			break
		}
	}
	for token := ""; ; {
		resp, err := query.ListSamples(ctx, &inventoryv1.ListSamplesRequest{
			StartTime: start, EndTime: end, PageSize: _exportPage, PageToken: token,
		})
		if err != nil {
			return err
		}
		for _, s := range resp.GetSamples() {
			run.Samples = append(run.Samples, report.Sample{
				ID: s.GetId(), Cluster: s.GetCluster(), Node: s.GetNodeName(), GPU: s.GetGpuUuid(),
				SampledAt: s.GetSampledAt().AsTime(), RecordedAt: s.GetRecordedAt().AsTime(),
				PowerDrawMW: s.GetPowerDrawMw(), EnforcedLimitMW: s.GetEnforcedLimitMw(), DesiredLimitMW: s.GetDesiredLimitMw(),
				TempC: s.GetGpuTempC(), UtilizationPct: s.GetUtilizationPct(), EnergyMJ: s.GetEnergyMj(),
				Class: className(s.GetWorkloadClass()),
			})
		}
		if token = resp.GetNextPageToken(); token == "" {
			break
		}
	}
	for token := ""; ; {
		resp, err := query.ListNodePower(ctx, &inventoryv1.ListNodePowerRequest{
			StartTime: start, EndTime: end, PageSize: _exportPage, PageToken: token,
		})
		if err != nil {
			return err
		}
		for _, p := range resp.GetReadings() {
			run.NodePower = append(run.NodePower, report.NodePower{
				ID: p.GetId(), Cluster: p.GetCluster(), Node: p.GetNodeName(), ReadAt: p.GetReadAt().AsTime(),
				RecordedAt: p.GetRecordedAt().AsTime(), BasePowerMW: p.GetBasePowerMw(), TotalPowerMW: p.GetTotalPowerMw(),
				Source: enumName(p.GetSource().String(), "BASE_POWER_SOURCE_"),
			})
		}
		if token = resp.GetNextPageToken(); token == "" {
			break
		}
	}
	// The lists are newest first. The files are oldest first.
	sort.SliceStable(run.Readings, func(i, j int) bool { return run.Readings[i].ID < run.Readings[j].ID })
	sort.SliceStable(run.Decisions, func(i, j int) bool { return run.Decisions[i].ID < run.Decisions[j].ID })
	sort.SliceStable(run.Samples, func(i, j int) bool { return run.Samples[i].ID < run.Samples[j].ID })
	sort.SliceStable(run.NodePower, func(i, j int) bool { return run.NodePower[i].ID < run.NodePower[j].ID })

	settings, err := inventoryv1.NewSettingsServiceClient(conn).ListSettings(ctx, &inventoryv1.ListSettingsRequest{})
	if err != nil {
		return err
	}
	for _, s := range settings.GetSettings() {
		st := report.Setting{Key: s.GetKey(), Value: s.GetValue(), Default: s.GetDefaultValue()}
		if s.GetUpdatedAt() != nil {
			st.UpdatedAt = s.GetUpdatedAt().AsTime()
		}
		run.Settings = append(run.Settings, st)
	}
	return nil
}

func readingOf(r *inventoryv1.SupplyReading) report.Reading {
	out := report.Reading{
		ID: r.GetId(), ReadAt: r.GetReadAt().AsTime(), RecordedAt: r.GetRecordedAt().AsTime(), Error: r.GetError(),
		AvailableNowMW: r.GetAvailableNowMw(), PVMW: r.GetPvMw(), BatteryMW: r.GetBatteryMw(), LoadMW: r.GetLoadMw(),
		RatedACMW: r.GetRatedAcMw(), MaxDischargeMW: r.GetMaxDischargeMw(), MinSoCPct: r.GetMinSocPct(),
		MaxReservePct: r.GetMaxReservePct(), UsableWh: r.UsableWh, BatteryShareMW: r.BatteryShareMw, BudgetMW: r.BudgetMw,
		BudgetRule: r.GetBudgetRule(),
	}
	if r.GetSiteTime() != nil {
		out.SiteTime = r.GetSiteTime().AsTime()
	}
	for _, inv := range r.GetInverters() {
		out.BatteryStates = append(out.BatteryStates, enumName(inv.GetBatteryState().String(), "BATTERY_STATE_"))
	}
	return out
}

// enumName turns an enum value's name, such as BATTERY_STATE_EMPTY, into
// the word after its prefix, in lower case.
func enumName(name, prefix string) string {
	return strings.ToLower(strings.TrimPrefix(name, prefix))
}

// className is "firm", "flexible", or empty for no class.
func className(c inventoryv1.WorkloadClass) string {
	if c == inventoryv1.WorkloadClass_WORKLOAD_CLASS_UNSPECIFIED {
		return ""
	}
	return enumName(c.String(), "WORKLOAD_CLASS_")
}

// reportRuns prints the numbers of one exported run, or with -html writes
// one HTML file about one or more.
func reportRuns(out io.Writer, args []string) error {
	fs := flag.NewFlagSet("wattplane-ctl report", flag.ContinueOnError)
	htmlFile := fs.String("html", "", "write one self-contained HTML file about every run named, instead of printing one run's numbers; - writes it to standard output")
	nightLevel := fs.Bool("night-level", false, "print only the level the run's GPUs were held down to in its night, in watts: the lowest mean GPU limit between 20:00 and 05:00 at the site, rounded down to 10 W")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dirs := fs.Args()
	switch {
	case len(dirs) == 0:
		return errors.New("report needs the directory of an exported run")
	case *nightLevel && (*htmlFile != "" || len(dirs) > 1):
		return errors.New("report -night-level takes one run and no -html")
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
	switch {
	case *nightLevel:
		mw, err := report.NightLevelMW(runs[0], runs[0].Meta.Zone(), 20, 5)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, mw/1000)
		return err
	case *htmlFile == "":
		return report.WriteText(out, report.Summarize(runs[0]), runs[0].Meta.Zone())
	case *htmlFile == "-":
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
