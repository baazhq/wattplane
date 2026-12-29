// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

const _awaitUsage = `await [-set KEY=VALUE]... -limits wanted|safe|default|unchanged [-within DURATION] [-since-supply]`

// _awaitPoll is how often await reads the GPUs.
const _awaitPoll = 250 * time.Millisecond

// gpuRow is one GPU as ListNodes gives it, with its server.
type gpuRow struct {
	Cluster, Node string
	Reporting     bool
	Simulated     bool
	// TestSwitch says that the server reports real GPUs by the agent's
	// test switch: its GPUs are simulated.
	TestSwitch   bool
	CanSetLimits bool
	Mode         inventoryv1.LimitMode
	Driver       string

	Index       int32
	UUID, Model string
	FromDriver  bool
	// Milliwatts. Wanted is 0 while the site controller wants nothing.
	Min, Max, Default, Safe, Enforced, Wanted, Draw int64
	Pod                                             string
	LimitError                                      string
	SampledAt                                       time.Time
	// Recommended is the limit of the GPU's pending recommendation, 0 with
	// none.
	Recommended int64
}

// name is how a GPU is named in what await prints.
func (g gpuRow) name() string {
	return fmt.Sprintf("%s/%s GPU %d", g.Cluster, g.Node, g.Index)
}

// inventory is the part of the inventory manager the GPU commands read.
type inventory struct {
	query    inventoryv1.QueryServiceClient
	recs     inventoryv1.RecommendationServiceClient
	settings inventoryv1.SettingsServiceClient
}

func withInventory(addr string, fn func(inventory) error) error {
	// Unencrypted: docs/install.md says so under "What it does not do".
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", addr, err)
	}
	err = fn(inventory{
		query:    inventoryv1.NewQueryServiceClient(conn),
		recs:     inventoryv1.NewRecommendationServiceClient(conn),
		settings: inventoryv1.NewSettingsServiceClient(conn),
	})
	return errors.Join(err, conn.Close())
}

// siteSafeLimit is the gpu.safe_limit setting in milliwatts, 0 with none.
func siteSafeLimit(ctx context.Context, inv inventory) (int64, error) {
	resp, err := inv.settings.ListSettings(ctx, &inventoryv1.ListSettingsRequest{})
	if err != nil {
		return 0, rpcError(err)
	}
	for _, s := range resp.GetSettings() {
		if s.GetKey() != "gpu.safe_limit" {
			continue
		}
		value := s.GetValue()
		if value == "" {
			value = s.GetDefaultValue()
		}
		if value == "" {
			return 0, nil
		}
		w, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return 0, fmt.Errorf("gpu.safe_limit %q: not a number of watts", value)
		}
		return int64(w * 1000), nil
	}
	return 0, nil
}

// safeLimit is the limit a GPU falls to when limits run out, as the agent
// works it out: the site's safe limit fitted into the GPU's range, or with
// none the GPU's own, or with none of that its lowest limit.
func safeLimit(info *inventoryv1.GpuInfo, site int64) int64 {
	safe := info.GetSafeLimitMw()
	if site > 0 {
		safe = site
	}
	if safe <= 0 {
		return info.GetMinLimitMw()
	}
	return min(max(safe, info.GetMinLimitMw()), info.GetMaxLimitMw())
}

// readGPUs lists every GPU that is not removed, by cluster, node and
// index. withRecs also reads each GPU's pending recommendation.
func readGPUs(ctx context.Context, inv inventory, withRecs bool) ([]gpuRow, error) {
	site, err := siteSafeLimit(ctx, inv)
	if err != nil {
		return nil, err
	}
	nodes, err := inv.query.ListNodes(ctx, &inventoryv1.ListNodesRequest{})
	if err != nil {
		return nil, rpcError(err)
	}
	pending := map[string]int64{}
	if withRecs {
		req := &inventoryv1.ListRecommendationsRequest{
			Statuses: []inventoryv1.RecommendationStatus{inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_PENDING},
			PageSize: 1000,
		}
		for {
			resp, err := inv.recs.ListRecommendations(ctx, req)
			if err != nil {
				return nil, rpcError(err)
			}
			for _, r := range resp.GetRecommendations() {
				pending[r.GetCluster()+"\x00"+r.GetNodeName()+"\x00"+r.GetGpuUuid()] = r.GetRecommendedLimitMw()
			}
			if resp.GetNextPageToken() == "" {
				break
			}
			req.PageToken = resp.GetNextPageToken()
		}
	}

	var rows []gpuRow
	for _, n := range nodes.GetNodes() {
		info := n.GetInfo()
		for _, g := range n.GetGpus() {
			gi, s := g.GetInfo(), g.GetSample()
			row := gpuRow{
				Cluster: info.GetCluster(), Node: info.GetName(),
				Reporting:    n.GetStatus() == inventoryv1.NodeStatus_NODE_STATUS_LIVE,
				Simulated:    info.GetSimulatedPower(),
				TestSwitch:   info.GetTestSwitch(),
				CanSetLimits: info.GetCanSetLimits(),
				Mode:         info.GetLimitMode(),
				Driver:       info.GetDriverVersion(),
				Index:        gi.GetIndex(), UUID: gi.GetUuid(), Model: gi.GetModel(),
				FromDriver: gi.GetLimitRangeSource() == inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_DRIVER,
				Min:        gi.GetMinLimitMw(), Max: gi.GetMaxLimitMw(), Default: gi.GetDefaultLimitMw(),
				Safe:     safeLimit(gi, site),
				Enforced: s.GetEnforcedLimitMw(), Wanted: g.GetDesiredLimitMw(), Draw: s.GetPowerDrawMw(),
				LimitError:  s.GetLimitError(),
				SampledAt:   g.GetSampledAt().AsTime(),
				Recommended: pending[info.GetCluster()+"\x00"+info.GetName()+"\x00"+gi.GetUuid()],
			}
			if s.GetPodName() != "" {
				row.Pod = s.GetPodNamespace() + "/" + s.GetPodName()
			}
			if g.GetSampledAt() == nil {
				row.SampledAt = time.Time{}
			}
			rows = append(rows, row)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		if a.Node != b.Node {
			return a.Node < b.Node
		}
		return a.Index < b.Index
	})
	return rows, nil
}

func modeName(m inventoryv1.LimitMode) string {
	switch m {
	case inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS:
		return "autonomous"
	case inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND:
		return "recommend"
	case inventoryv1.LimitMode_LIMIT_MODE_RESTORE:
		return "restore"
	default:
		return "unknown"
	}
}

// field is a value in a tab-separated line: never empty, never with a tab
// or a line break in it.
func field(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "-"
	}
	return s
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// gpus prints every GPU on one tab-separated line, after a line of column
// names, for a script to read. Powers are whole watts.
func gpus(ctx context.Context, out io.Writer, addr string, args []string) error {
	if len(args) > 0 {
		return errors.New("gpus takes no argument")
	}
	return withInventory(addr, func(inv inventory) error {
		rows, err := readGPUs(ctx, inv, true)
		if err != nil {
			return err
		}
		return printGPUs(out, rows)
	})
}

func printGPUs(out io.Writer, rows []gpuRow) error {
	var b strings.Builder
	b.WriteString("CLUSTER\tNODE\tREPORTING\tSIMULATED\tCAN_SET\tMODE\tDRIVER\tGPU\tUUID\tMODEL\tRANGE_FROM\tMIN_W\tMAX_W\tDEFAULT_W\tSAFE_W\tENFORCED_W\tWANTED_W\tDRAW_W\tRECOMMENDED_W\tPOD\tLIMIT_ERROR\tTEST_SWITCH\n")
	for _, g := range rows {
		from := "table"
		if g.FromDriver {
			from = "driver"
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t%s\n",
			field(g.Cluster), field(g.Node), yesNo(g.Reporting), yesNo(g.Simulated), yesNo(g.CanSetLimits),
			modeName(g.Mode), field(g.Driver), g.Index, field(g.UUID), field(g.Model), from,
			wholeWatts(g.Min), wholeWatts(g.Max), wholeWatts(g.Default), wholeWatts(g.Safe), wholeWatts(g.Enforced), wholeWatts(g.Wanted),
			wholeWatts(g.Draw), wholeWatts(g.Recommended), field(g.Pod), field(g.LimitError), yesNo(g.TestSwitch))
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// wholeWatts rounds milliwatts to whole watts.
func wholeWatts(mw int64) int64 {
	return (mw + 500) / 1000
}

// awaitTarget says which limit await waits for on a GPU, and whether the
// GPU has it. ok is false while the target is not known yet.
func awaitTarget(which string, g gpuRow) (target int64, ok bool) {
	switch which {
	case "wanted":
		return g.Wanted, g.Wanted > 0
	case "safe":
		// The agent only ever lowers a GPU to its safe limit.
		return min(g.Safe, g.Enforced), g.Safe > 0
	case "default":
		return g.Default, g.Default > 0
	}
	return 0, false
}

// await waits until every GPU enforces the limit named by -limits, and
// prints how long each took; or, with "unchanged", watches for -within and
// fails if any GPU's enforced limit changes. -set stores settings first,
// and the time counts from then. With -since-supply it counts from the
// site controller's last supply reading, for limits that run out.
func await(parent context.Context, out io.Writer, addr string, args []string) error {
	fs := flag.NewFlagSet("wattplane-ctl await", flag.ContinueOnError)
	var (
		sets        multi
		which       = fs.String("limits", "", "wanted, safe, default or unchanged")
		within      = fs.Duration("within", 30*time.Second, "how long to wait, or with unchanged how long to watch")
		sinceSupply = fs.Bool("since-supply", false, "count the time from the site controller's last supply reading")
	)
	fs.Var(&sets, "set", "a setting to store first, as KEY=VALUE; may be given more than once")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch *which {
	case "wanted", "safe", "default", "unchanged":
	default:
		return errors.New("usage: " + _awaitUsage)
	}
	if fs.NArg() > 0 || *within <= 0 {
		return errors.New("usage: " + _awaitUsage)
	}

	return withInventory(addr, func(inv inventory) error {
		// The calls before the wait share one time limit; each read of
		// the wait has its own.
		ctx, cancel := context.WithTimeout(parent, _timeout)
		defer cancel()
		start := time.Now()
		if len(sets) > 0 {
			req := &inventoryv1.UpdateSettingsRequest{}
			for _, arg := range sets {
				key, value, ok := strings.Cut(arg, "=")
				if !ok || key == "" {
					return fmt.Errorf("-set %q: want KEY=VALUE", arg)
				}
				req.Changes = append(req.Changes, &inventoryv1.SettingChange{Key: key, Value: value})
			}
			if _, err := inv.settings.UpdateSettings(ctx, req); err != nil {
				return rpcError(err)
			}
			start = time.Now()
		}
		if *sinceSupply {
			// The controller reads every few seconds: the last reading
			// of a stopped one is minutes old at most.
			resp, err := inv.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{
				StartTime: timestamppb.New(time.Now().Add(-10 * time.Minute)), PageSize: 1000, OmitInverters: true,
			})
			if err != nil {
				return rpcError(err)
			}
			last := time.Time{}
			for _, r := range resp.GetReadings() {
				if at := r.GetReadAt().AsTime(); at.After(last) {
					last = at
				}
			}
			if last.IsZero() {
				return errors.New("no supply reading is stored: the site controller has never run")
			}
			start = last
		}
		if *which == "unchanged" {
			return awaitUnchanged(parent, out, inv, *within)
		}
		return awaitLimits(parent, out, inv, *which, start, *within)
	})
}

// multi is a flag that may be given more than once.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, " ") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func awaitUnchanged(parent context.Context, out io.Writer, inv inventory, watch time.Duration) error {
	first := map[string]int64{}
	deadline := time.Now().Add(watch)
	var rows []gpuRow
	for {
		ctx, cancel := context.WithTimeout(parent, _timeout)
		var err error
		rows, err = readGPUs(ctx, inv, false)
		cancel()
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return errors.New("no GPU reports")
		}
		for _, g := range rows {
			was, seen := first[g.UUID+g.Node+g.Cluster]
			if !seen {
				first[g.UUID+g.Node+g.Cluster] = g.Enforced
				continue
			}
			if was != g.Enforced {
				return fmt.Errorf("%s: the enforced limit changed from %d W to %d W", g.name(), wholeWatts(was), wholeWatts(g.Enforced))
			}
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-parent.Done():
			return parent.Err()
		case <-time.After(_awaitPoll):
		}
	}
	for _, g := range rows {
		_, _ = fmt.Fprintf(out, "%s\t%d W\tunchanged\n", g.name(), wholeWatts(g.Enforced))
	}
	_, err := fmt.Fprintf(out, "unchanged for %s on %d GPUs\n", watch, len(rows))
	return err
}

func awaitLimits(parent context.Context, out io.Writer, inv inventory, which string, start time.Time, within time.Duration) error {
	took := map[string]time.Duration{}
	deadline := time.Now().Add(within)
	for {
		ctx, cancel := context.WithTimeout(parent, _timeout)
		rows, err := readGPUs(ctx, inv, false)
		cancel()
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return errors.New("no GPU reports")
		}
		var late []string
		for _, g := range rows {
			key := g.UUID + g.Node + g.Cluster
			target, ok := awaitTarget(which, g)
			// A sample taken before the start says nothing about now.
			if ok && g.Enforced == target && g.SampledAt.After(start) {
				if _, seen := took[key]; !seen {
					took[key] = g.SampledAt.Sub(start)
				}
				continue
			}
			// A GPU that had the limit and lost it is late again.
			delete(took, key)
			switch {
			case !ok:
				late = append(late, fmt.Sprintf("%s: no %s limit is known", g.name(), which))
			case g.LimitError != "":
				late = append(late, fmt.Sprintf("%s: enforces %d W, want %d W; the driver said: %s", g.name(), wholeWatts(g.Enforced), wholeWatts(target), g.LimitError))
			default:
				late = append(late, fmt.Sprintf("%s: enforces %d W, want %d W", g.name(), wholeWatts(g.Enforced), wholeWatts(target)))
			}
		}
		if len(late) == 0 {
			var slowest time.Duration
			for _, g := range rows {
				d := took[g.UUID+g.Node+g.Cluster]
				slowest = max(slowest, d)
				_, _ = fmt.Fprintf(out, "%s\t%d W\t%.1f s\n", g.name(), wholeWatts(g.Enforced), d.Seconds())
			}
			_, err := fmt.Fprintf(out, "slowest %.1f s on %d GPUs\n", slowest.Seconds(), len(rows))
			return err
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("after %s:\n  %s", within, strings.Join(late, "\n  "))
		}
		select {
		case <-parent.Done():
			return parent.Err()
		case <-time.After(_awaitPoll):
		}
	}
}
