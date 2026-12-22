// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// fakeSource answers like the inventory manager: newest first, a page at a
// time, only the rows of the window asked for.
type fakeSource struct {
	readings []*inventoryv1.SupplyReading
	samples  []*inventoryv1.GpuSampleRecord
	nodes    []*inventoryv1.Node
	budgets  []*inventoryv1.OutsideBudget
	page     int
	calls    int
	err      error
}

func (f *fakeSource) ListSupplyReadings(_ context.Context, in *inventoryv1.ListSupplyReadingsRequest, _ ...grpc.CallOption) (*inventoryv1.ListSupplyReadingsResponse, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	var window []*inventoryv1.SupplyReading
	for i := len(f.readings) - 1; i >= 0; i-- {
		at := f.readings[i].GetRecordedAt().AsTime()
		if !at.Before(in.GetStartTime().AsTime()) && at.Before(in.GetEndTime().AsTime()) {
			window = append(window, f.readings[i])
		}
	}
	first := 0
	if in.GetPageToken() != "" {
		first, _ = strconv.Atoi(in.GetPageToken())
	}
	resp := &inventoryv1.ListSupplyReadingsResponse{}
	last := min(first+f.page, len(window))
	resp.Readings = window[first:last]
	if last < len(window) {
		resp.NextPageToken = strconv.Itoa(last)
	}
	return resp, nil
}

func (f *fakeSource) ListDecisions(context.Context, *inventoryv1.ListDecisionsRequest, ...grpc.CallOption) (*inventoryv1.ListDecisionsResponse, error) {
	return &inventoryv1.ListDecisionsResponse{}, nil
}

func (f *fakeSource) ListSamples(context.Context, *inventoryv1.ListSamplesRequest, ...grpc.CallOption) (*inventoryv1.ListSamplesResponse, error) {
	resp := &inventoryv1.ListSamplesResponse{}
	for i := len(f.samples) - 1; i >= 0; i-- {
		resp.Samples = append(resp.Samples, f.samples[i])
	}
	return resp, nil
}

func (f *fakeSource) ListNodePower(context.Context, *inventoryv1.ListNodePowerRequest, ...grpc.CallOption) (*inventoryv1.ListNodePowerResponse, error) {
	return &inventoryv1.ListNodePowerResponse{}, nil
}

func (f *fakeSource) ListNodes(context.Context, *inventoryv1.ListNodesRequest, ...grpc.CallOption) (*inventoryv1.ListNodesResponse, error) {
	return &inventoryv1.ListNodesResponse{Nodes: f.nodes}, nil
}

func (f *fakeSource) ListOutsideBudgets(context.Context, *inventoryv1.ListOutsideBudgetsRequest, ...grpc.CallOption) (*inventoryv1.ListOutsideBudgetsResponse, error) {
	return &inventoryv1.ListOutsideBudgetsResponse{Budgets: f.budgets}, nil
}

// stored is a source with n readings, 10 real seconds and one site hour
// apart from _real0 and _site0.
func stored(n int) *fakeSource {
	src := &fakeSource{page: 2}
	for i := 0; i < n; i++ {
		at := _real0.Add(time.Duration(i) * 10 * time.Second)
		src.readings = append(src.readings, &inventoryv1.SupplyReading{
			Id: int64(i + 1), ReadAt: timestamppb.New(at), RecordedAt: timestamppb.New(at),
			SiteTime: timestamppb.New(_site0.Add(time.Duration(i) * time.Hour)), LoadMw: 1_000_000,
			BudgetRule: "night_saving", NightNeedWh: ptr(1500.0),
		})
	}
	return src
}

func TestFetchReadsEveryPageOldestFirst(t *testing.T) {
	src := stored(5)
	run, err := Fetch(context.Background(), src, _real0, _real0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Readings) != 5 || src.calls != 3 {
		t.Fatalf("%d readings in %d calls, want 5 in 3 pages of two", len(run.Readings), src.calls)
	}
	for i, r := range run.Readings {
		if r.ID != int64(i+1) {
			t.Fatalf("reading %d has id %d: not oldest first", i, r.ID)
		}
	}
	r := run.Readings[0]
	if r.BudgetRule != "night_saving" || r.NightNeedWh == nil || *r.NightNeedWh != 1500 || !r.SiteTime.Equal(_site0) {
		t.Errorf("first reading = %+v, want its rule, its night need and its site time", r)
	}
	if !run.Meta.From.Equal(_real0) || !run.Meta.To.Equal(_real0.Add(time.Hour)) {
		t.Errorf("window = %v to %v, want the one asked for", run.Meta.From, run.Meta.To)
	}
}

func TestFetchGivesTheSourcesError(t *testing.T) {
	src := stored(1)
	src.err = errors.New("inventory manager gone")
	if _, err := Fetch(context.Background(), src, _real0, _real0.Add(time.Hour)); !errors.Is(err, src.err) {
		t.Fatalf("err = %v, want the source's", err)
	}
}

func TestMergeAddsOnlyTheRowsARunDoesNotHold(t *testing.T) {
	src := stored(5)
	ctx := context.Background()
	// The first part holds readings 1 to 3; the second starts at reading
	// 3 again, as a run read a part at a time does.
	run, err := Fetch(ctx, src, _real0, _real0.Add(25*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	more, err := Fetch(ctx, src, _real0.Add(20*time.Second), _real0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Readings) != 3 || len(more.Readings) != 3 {
		t.Fatalf("parts of %d and %d readings, want 3 and 3", len(run.Readings), len(more.Readings))
	}
	run.Merge(more)
	if len(run.Readings) != 5 {
		t.Fatalf("%d readings after the merge, want 5", len(run.Readings))
	}
	for i, r := range run.Readings {
		if r.ID != int64(i+1) {
			t.Fatalf("reading %d has id %d after the merge", i, r.ID)
		}
	}
	if !run.Meta.From.Equal(_real0) || !run.Meta.To.Equal(_real0.Add(time.Minute)) {
		t.Errorf("window = %v to %v, want the first part's start and the second's end", run.Meta.From, run.Meta.To)
	}
	// Merging the same part again changes nothing.
	run.Merge(more)
	if len(run.Readings) != 5 {
		t.Errorf("%d readings after merging a part twice, want 5", len(run.Readings))
	}
}

func TestAddSettingsReplacesTheRunsSettings(t *testing.T) {
	run := &Run{Settings: []Setting{{Key: "old"}}}
	run.AddSettings([]*inventoryv1.Setting{
		{Key: "controller.ready_by", Value: "14:30", UpdatedAt: timestamppb.New(_real0)},
		{Key: "controller.margin", DefaultValue: "0"},
	})
	if len(run.Settings) != 2 {
		t.Fatalf("%d settings, want 2", len(run.Settings))
	}
	if s := run.Settings[0]; s.Key != "controller.ready_by" || s.Value != "14:30" || !s.UpdatedAt.Equal(_real0) {
		t.Errorf("first setting = %+v", s)
	}
	if s := run.Settings[1]; s.Default != "0" || !s.UpdatedAt.IsZero() {
		t.Errorf("a setting never stored = %+v, want its default and no time", s)
	}
}

func TestTimelineOfTheHandWorkedRun(t *testing.T) {
	points := Timeline(handWorked())
	// The failed read is left out. GPU-C stops after the second reading: its
	// last sample still counts at the third, 20 seconds on, and no longer
	// at the fourth.
	if len(points) != 6 {
		t.Fatalf("%d points, want the 6 good readings", len(points))
	}
	wantW := []int64{510, 410, 0, 0, 150, 150}
	wantGPUs := []int{3, 3, 3, 2, 2, 2}
	for i, p := range points {
		if !p.SiteTime.Equal(_site0.Add(time.Duration(i) * time.Hour)) {
			t.Errorf("point %d is at %v on the site's clock", i, p.SiteTime)
		}
		if dark := i == 2 || i == 3; p.Dark != dark {
			t.Errorf("point %d dark = %v, want %v", i, p.Dark, dark)
		}
		if got := p.GPUPowerMW(); got != wantW[i]*1000 {
			t.Errorf("point %d: the GPUs drew %d mW, want %d W", i, got, wantW[i])
		}
		if len(p.GPUs) != wantGPUs[i] {
			t.Errorf("point %d holds %d GPUs, want %d", i, len(p.GPUs), wantGPUs[i])
		}
	}
	if points[0].GPUs[0].GPU != "GPU-A" || points[0].GPUs[1].GPU != "GPU-B" {
		t.Errorf("the GPUs of a point are not ordered by GPU")
	}
}

func TestFetchCarriesThePodOfASample(t *testing.T) {
	src := stored(1)
	at := timestamppb.New(_real0)
	src.samples = []*inventoryv1.GpuSampleRecord{
		{Id: 1, GpuUuid: "GPU-A", RecordedAt: at, PodNamespace: "demo", PodName: "work-1"},
		{Id: 2, GpuUuid: "GPU-B", RecordedAt: at},
	}
	run, err := Fetch(context.Background(), src, _real0, _real0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Samples) != 2 {
		t.Fatalf("%d samples, want 2", len(run.Samples))
	}
	if a := run.Samples[0]; a.PodNamespace != "demo" || a.PodName != "work-1" {
		t.Errorf("sample of GPU-A = %+v, want the pod demo/work-1", a)
	}
	if b := run.Samples[1]; b.PodNamespace != "" || b.PodName != "" {
		t.Errorf("sample of GPU-B = %+v, want no pod", b)
	}
}
