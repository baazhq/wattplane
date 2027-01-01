// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"context"
	"sort"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// _fetchPage is the page size Fetch asks for: the most the inventory
// manager gives.
const _fetchPage = 1000

// Source is the part of the inventory manager's QueryService a run is
// read from.
type Source interface {
	ListSupplyReadings(ctx context.Context, in *inventoryv1.ListSupplyReadingsRequest, opts ...grpc.CallOption) (*inventoryv1.ListSupplyReadingsResponse, error)
	ListDecisions(ctx context.Context, in *inventoryv1.ListDecisionsRequest, opts ...grpc.CallOption) (*inventoryv1.ListDecisionsResponse, error)
	ListSamples(ctx context.Context, in *inventoryv1.ListSamplesRequest, opts ...grpc.CallOption) (*inventoryv1.ListSamplesResponse, error)
	ListNodePower(ctx context.Context, in *inventoryv1.ListNodePowerRequest, opts ...grpc.CallOption) (*inventoryv1.ListNodePowerResponse, error)
	ListNodes(ctx context.Context, in *inventoryv1.ListNodesRequest, opts ...grpc.CallOption) (*inventoryv1.ListNodesResponse, error)
	ListOutsideBudgets(ctx context.Context, in *inventoryv1.ListOutsideBudgetsRequest, opts ...grpc.CallOption) (*inventoryv1.ListOutsideBudgetsResponse, error)
}

// Fetch reads what the inventory manager stored from from to to, both in
// real time, as a run: every row of the window, oldest first, the budgets
// from outside that were in force in it, and the GPUs as they are now. It
// reads no settings; AddSettings does.
func Fetch(ctx context.Context, src Source, from, to time.Time) (*Run, error) {
	run := &Run{Meta: Meta{From: from, To: to}}
	start, end := timestamppb.New(from), timestamppb.New(to)

	for token := ""; ; {
		resp, err := src.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{
			StartTime: start, EndTime: end, PageSize: _fetchPage, PageToken: token,
		})
		if err != nil {
			return nil, err
		}
		for _, r := range resp.GetReadings() {
			run.Readings = append(run.Readings, readingOf(r))
		}
		if token = resp.GetNextPageToken(); token == "" {
			break
		}
	}
	for token := ""; ; {
		resp, err := src.ListDecisions(ctx, &inventoryv1.ListDecisionsRequest{
			StartTime: start, EndTime: end, PageSize: _fetchPage, PageToken: token,
		})
		if err != nil {
			return nil, err
		}
		for _, d := range resp.GetDecisions() {
			run.Decisions = append(run.Decisions, Decision{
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
		resp, err := src.ListSamples(ctx, &inventoryv1.ListSamplesRequest{
			StartTime: start, EndTime: end, PageSize: _fetchPage, PageToken: token,
		})
		if err != nil {
			return nil, err
		}
		for _, s := range resp.GetSamples() {
			run.Samples = append(run.Samples, Sample{
				ID: s.GetId(), Cluster: s.GetCluster(), Node: s.GetNodeName(), GPU: s.GetGpuUuid(),
				SampledAt: s.GetSampledAt().AsTime(), RecordedAt: s.GetRecordedAt().AsTime(),
				PowerDrawMW: s.GetPowerDrawMw(), EnforcedLimitMW: s.GetEnforcedLimitMw(), DesiredLimitMW: s.GetDesiredLimitMw(),
				TempC: s.GetGpuTempC(), UtilizationPct: s.GetUtilizationPct(), EnergyMJ: s.GetEnergyMj(),
				Class:        className(s.GetWorkloadClass()),
				PodNamespace: s.GetPodNamespace(), PodName: s.GetPodName(),
			})
		}
		if token = resp.GetNextPageToken(); token == "" {
			break
		}
	}
	for token := ""; ; {
		resp, err := src.ListNodePower(ctx, &inventoryv1.ListNodePowerRequest{
			StartTime: start, EndTime: end, PageSize: _fetchPage, PageToken: token,
		})
		if err != nil {
			return nil, err
		}
		for _, p := range resp.GetReadings() {
			run.NodePower = append(run.NodePower, NodePower{
				ID: p.GetId(), Cluster: p.GetCluster(), Node: p.GetNodeName(), ReadAt: p.GetReadAt().AsTime(),
				RecordedAt: p.GetRecordedAt().AsTime(), BasePowerMW: p.GetBasePowerMw(), TotalPowerMW: p.GetTotalPowerMw(),
				Source: enumName(p.GetSource().String(), "BASE_POWER_SOURCE_"),
			})
		}
		if token = resp.GetNextPageToken(); token == "" {
			break
		}
	}
	budgets, err := src.ListOutsideBudgets(ctx, &inventoryv1.ListOutsideBudgetsRequest{StartTime: start, EndTime: end})
	if err != nil {
		return nil, err
	}
	for _, b := range budgets.GetBudgets() {
		run.Budgets = append(run.Budgets, budgetOf(b))
	}
	// A GPU that was removed since still has samples in the run.
	nodes, err := src.ListNodes(ctx, &inventoryv1.ListNodesRequest{IncludeRemovedGpus: true})
	if err != nil {
		return nil, err
	}
	var simulated, real, testSwitch int
	var models []string
	for _, n := range nodes.GetNodes() {
		if n.GetInfo().GetSimulatedPower() {
			simulated++
		} else {
			real++
		}
		if n.GetInfo().GetTestSwitch() {
			testSwitch++
		}
		for _, g := range n.GetGpus() {
			info := g.GetInfo()
			if g.GetRemovedAt() == nil {
				models = append(models, info.GetModel())
			}
			run.GPUs = append(run.GPUs, GPU{
				Cluster: n.GetInfo().GetCluster(), Node: n.GetInfo().GetName(), UUID: info.GetUuid(), Model: info.GetModel(),
				MinLimitMW: info.GetMinLimitMw(), MaxLimitMW: info.GetMaxLimitMw(),
			})
		}
	}
	switch {
	case simulated > 0 && real == 0:
		run.Meta.GPUMode = GPUModeSimulation
	case real > 0 && simulated == 0 && testSwitch > 0:
		run.Meta.GPUMode = GPUModeRealTestSwitch
	case real > 0 && simulated == 0:
		run.Meta.GPUMode = GPUModeReal
	}
	run.Meta.GPUModels = CountModels(models)
	run.sort()
	return run, nil
}

func budgetOf(b *inventoryv1.OutsideBudget) OutsideBudget {
	out := OutsideBudget{
		ID: b.GetId(), BudgetMW: b.GetBudgetMw(), Source: b.GetSource(),
		ReceivedAt: b.GetReceivedAt().AsTime(), ValidUntil: b.GetValidUntil().AsTime(),
	}
	if b.GetClearedAt() != nil {
		out.ClearedAt = b.GetClearedAt().AsTime()
	}
	if b.GetReplacedAt() != nil {
		out.ReplacedAt = b.GetReplacedAt().AsTime()
	}
	if b.GetFirstMetAt() != nil {
		out.FirstMetAt = b.GetFirstMetAt().AsTime()
	}
	return out
}

// sort puts the rows oldest first. The lists are newest first.
func (run *Run) sort() {
	sort.SliceStable(run.Readings, func(i, j int) bool { return run.Readings[i].ID < run.Readings[j].ID })
	sort.SliceStable(run.Decisions, func(i, j int) bool { return run.Decisions[i].ID < run.Decisions[j].ID })
	sort.SliceStable(run.Samples, func(i, j int) bool { return run.Samples[i].ID < run.Samples[j].ID })
	sort.SliceStable(run.NodePower, func(i, j int) bool { return run.NodePower[i].ID < run.NodePower[j].ID })
	sort.SliceStable(run.Budgets, func(i, j int) bool { return run.Budgets[i].ID < run.Budgets[j].ID })
	sort.SliceStable(run.GPUs, func(i, j int) bool { return run.GPUs[i].UUID < run.GPUs[j].UUID })
}

// Merge adds the rows of more that run does not hold yet, and moves the
// run's end to more's if that is later: how a run that is still going is
// read a part at a time. Settings are not merged.
func (run *Run) Merge(more *Run) {
	run.Readings = merge(run.Readings, more.Readings, func(r *Reading) int64 { return r.ID })
	run.Decisions = merge(run.Decisions, more.Decisions, func(d *Decision) int64 { return d.ID })
	run.Samples = merge(run.Samples, more.Samples, func(s *Sample) int64 { return s.ID })
	run.NodePower = merge(run.NodePower, more.NodePower, func(p *NodePower) int64 { return p.ID })
	// A budget changes after it is stored, when it is met, cleared or
	// replaced, and so may a GPU: the later read stands for both.
	run.Budgets = mergeBudgets(run.Budgets, more.Budgets)
	if len(more.GPUs) > 0 {
		run.GPUs = more.GPUs
	}
	if more.Meta.To.After(run.Meta.To) {
		run.Meta.To = more.Meta.To
	}
	run.sort()
}

// merge appends the rows of more whose id is above every id of have: ids
// are given in the order rows are stored.
func merge[T any](have, more []T, id func(*T) int64) []T {
	var last int64
	for i := range have {
		last = max(last, id(&have[i]))
	}
	for i := range more {
		if id(&more[i]) > last {
			have = append(have, more[i])
		}
	}
	return have
}

// mergeBudgets returns the budgets of have and more, each once, as more
// has it when both do.
func mergeBudgets(have, more []OutsideBudget) []OutsideBudget {
	if len(more) == 0 {
		return have
	}
	later := make(map[int64]bool, len(more))
	for _, b := range more {
		later[b.ID] = true
	}
	out := make([]OutsideBudget, 0, len(have)+len(more))
	for _, b := range have {
		if !later[b.ID] {
			out = append(out, b)
		}
	}
	return append(out, more...)
}

// AddSettings sets the run's settings to those given, as ListSettings
// returns them.
func (run *Run) AddSettings(settings []*inventoryv1.Setting) {
	run.Settings = run.Settings[:0]
	for _, s := range settings {
		st := Setting{Key: s.GetKey(), Value: s.GetValue(), Default: s.GetDefaultValue()}
		if s.GetUpdatedAt() != nil {
			st.UpdatedAt = s.GetUpdatedAt().AsTime()
		}
		run.Settings = append(run.Settings, st)
	}
}

func readingOf(r *inventoryv1.SupplyReading) Reading {
	out := Reading{
		ID: r.GetId(), ReadAt: r.GetReadAt().AsTime(), RecordedAt: r.GetRecordedAt().AsTime(), Error: r.GetError(),
		AvailableNowMW: r.GetAvailableNowMw(), PVMW: r.GetPvMw(), BatteryMW: r.GetBatteryMw(), LoadMW: r.GetLoadMw(),
		RatedACMW: r.GetRatedAcMw(), MaxDischargeMW: r.GetMaxDischargeMw(), MinSoCPct: r.GetMinSocPct(),
		MaxReservePct: r.GetMaxReservePct(), UsableWh: r.UsableWh, BatteryShareMW: r.BatteryShareMw, BudgetMW: r.BudgetMw,
		BudgetRule: r.GetBudgetRule(), NightNeedWh: r.NightNeedWh,
		OutsideBudgetID: r.OutsideBudgetId, OutsideBudgetMW: r.OutsideBudgetMw,
		OtherLoadMW: r.OtherLoadMw, ConnectionLimitMW: r.ConnectionLimitMw,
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

// Point is one good supply reading of a run on the site's clock, with
// what the GPUs drew when it was taken.
type Point struct {
	Reading *Reading
	// SiteTime is the reading's site time, or its real time when the
	// inverters gave none.
	SiteTime time.Time
	// Dark is true when the site put out nothing because its batteries
	// were empty.
	Dark bool
	// GPUs is each GPU's sample stored nearest to the reading. A GPU with
	// no sample near it is left out.
	GPUs []*Sample
}

// GPUPowerMW is what the GPUs drew at the reading. A dark site delivers
// nothing to them.
func (p Point) GPUPowerMW() int64 {
	if p.Dark {
		return 0
	}
	var sum int64
	for _, s := range p.GPUs {
		sum += s.PowerDrawMW
	}
	return sum
}

// Timeline returns the run's good readings in the order they were stored,
// each with the GPUs' samples at it, ordered by GPU.
func Timeline(run *Run) []Point { return pointsOf(run, newTimeline(run)) }

// EveryRead is Timeline with the reads that failed among the good ones:
// a reading with an Error has no numbers, and the GPUs' samples at it.
func EveryRead(run *Run) []Point { return pointsOf(run, timelineOf(run, true)) }

func pointsOf(run *Run, tl timeline) []Point {
	byGPU := samplesByGPU(run)
	gpus := make([]string, 0, len(byGPU))
	for gpu := range byGPU {
		gpus = append(gpus, gpu)
	}
	sort.Strings(gpus)
	points := make([]Point, len(tl))
	for i, p := range tl {
		points[i] = Point{Reading: p.r, SiteTime: p.site, Dark: p.dark}
		for _, gpu := range gpus {
			if sm := sampleAt(byGPU[gpu], p.r.RecordedAt); sm != nil {
				points[i].GPUs = append(points[i].GPUs, sm)
			}
		}
	}
	return points
}
