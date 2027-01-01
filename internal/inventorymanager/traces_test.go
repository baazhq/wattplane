// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager_test

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

const _testTrace = "# name: Yard, June\n# region: Your data\nt_seconds,pv_fraction\n0,0\n43200,0.5\n"

func TestSavedTracesAreKeptWhole(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	saved, err := h.runs.SaveTrace(ctx, &inventoryv1.SaveTraceRequest{Trace: &inventoryv1.SavedTrace{Name: "yard-june.csv", Content: _testTrace}})
	if err != nil {
		t.Fatalf("SaveTrace: %v", err)
	}
	got := saved.GetTrace()
	if got.GetId() == 0 || got.GetName() != "yard-june.csv" || got.GetContent() != "" ||
		got.GetSizeBytes() != int64(len(_testTrace)) || !got.GetSavedAt().AsTime().Equal(h.clock.Now()) {
		t.Errorf("saved = %v", got)
	}
	second, err := h.runs.SaveTrace(ctx, &inventoryv1.SaveTraceRequest{Trace: &inventoryv1.SavedTrace{Name: "second.csv", Content: _testTrace}})
	if err != nil {
		t.Fatalf("SaveTrace: %v", err)
	}

	list, err := h.runs.ListTraces(ctx, &inventoryv1.ListTracesRequest{})
	if err != nil {
		t.Fatalf("ListTraces: %v", err)
	}
	if len(list.GetTraces()) != 2 || list.GetTraces()[0].GetId() != got.GetId() || list.GetTraces()[1].GetId() != second.GetTrace().GetId() ||
		list.GetTraces()[0].GetContent() != "" || list.GetTraces()[0].GetSizeBytes() != int64(len(_testTrace)) {
		t.Errorf("ListTraces = %v, want the two oldest first, without content", list.GetTraces())
	}

	one, err := h.runs.GetTrace(ctx, &inventoryv1.GetTraceRequest{Id: got.GetId()})
	if err != nil {
		t.Fatalf("GetTrace: %v", err)
	}
	if one.GetTrace().GetContent() != _testTrace || one.GetTrace().GetName() != "yard-june.csv" {
		t.Errorf("GetTrace = %v", one.GetTrace())
	}
	if _, err := h.runs.GetTrace(ctx, &inventoryv1.GetTraceRequest{Id: got.GetId() + 100}); status.Code(err) != codes.NotFound {
		t.Errorf("GetTrace of no trace: %v, want NotFound", err)
	}
}

func TestSaveTraceRefusesWhatIsNotATrace(t *testing.T) {
	h := newHarness(t)
	for name, tr := range map[string]*inventoryv1.SavedTrace{
		"no trace":       nil,
		"no name":        {Content: _testTrace},
		"name of spaces": {Name: "  ", Content: _testTrace},
		"two lines":      {Name: "a\nb", Content: _testTrace},
		"long name":      {Name: strings.Repeat("n", 121), Content: _testTrace},
		"no content":     {Name: "a.csv"},
		"not a trace":    {Name: "a.csv", Content: "time,solar_kw\n"},
		"too large":      {Name: "a.csv", Content: _testTrace + strings.Repeat("0,0\n", 3<<18)},
	} {
		_, err := h.runs.SaveTrace(context.Background(), &inventoryv1.SaveTraceRequest{Trace: tr})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v, want InvalidArgument", name, err)
		}
	}
}
