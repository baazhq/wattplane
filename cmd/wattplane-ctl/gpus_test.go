// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"strings"
	"testing"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

func TestSafeLimit(t *testing.T) {
	info := &inventoryv1.GpuInfo{MinLimitMw: 100_000, MaxLimitMw: 350_000, SafeLimitMw: 162_000}
	for _, tc := range []struct {
		name string
		info *inventoryv1.GpuInfo
		site int64
		want int64
	}{
		{"the GPU's own", info, 0, 162_000},
		{"the site's wins", info, 200_000, 200_000},
		{"the site's, fitted up", info, 50_000, 100_000},
		{"the site's, fitted down", info, 500_000, 350_000},
		{"none: the lowest limit", &inventoryv1.GpuInfo{MinLimitMw: 100_000, MaxLimitMw: 350_000}, 0, 100_000},
	} {
		if got := safeLimit(tc.info, tc.site); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestAwaitTarget(t *testing.T) {
	g := gpuRow{Wanted: 150_000, Safe: 162_000, Default: 350_000, Enforced: 300_000}
	for _, tc := range []struct {
		which string
		g     gpuRow
		want  int64
		ok    bool
	}{
		{"wanted", g, 150_000, true},
		{"wanted", gpuRow{}, 0, false},
		{"safe", g, 162_000, true},
		// A GPU under its safe limit is never raised to it.
		{"safe", gpuRow{Safe: 162_000, Enforced: 100_000}, 100_000, true},
		{"default", g, 350_000, true},
		{"default", gpuRow{}, 0, false},
	} {
		got, ok := awaitTarget(tc.which, tc.g)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s of %+v: got %d %v, want %d %v", tc.which, tc.g, got, ok, tc.want, tc.ok)
		}
	}
}

func TestPrintGPUs(t *testing.T) {
	var b strings.Builder
	err := printGPUs(&b, []gpuRow{{
		Cluster: "c1", Node: "server-1", Reporting: true, CanSetLimits: true,
		Mode: inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, Driver: "550.54.15",
		Index: 2, UUID: "GPU-1", Model: "NVIDIA L40S", FromDriver: true,
		Min: 100_000, Max: 350_000, Default: 350_000, Safe: 162_000, Enforced: 350_000, Wanted: 154_600,
		Draw: 91_400, Recommended: 154_600, Pod: "demo/llm-server-1", LimitError: "not\tsupported\nhere",
	}, {Cluster: "c1", Node: "server-2", Simulated: true}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3:\n%s", len(lines), b.String())
	}
	columns := len(strings.Split(lines[0], "\t"))
	for i, line := range lines {
		if got := len(strings.Split(line, "\t")); got != columns {
			t.Errorf("line %d has %d columns, want %d: %q", i, got, columns, line)
		}
	}
	want := "c1\tserver-1\tyes\tno\tyes\trecommend\t550.54.15\t2\tGPU-1\tNVIDIA L40S\tdriver\t100\t350\t350\t162\t350\t155\t91\t155\tdemo/llm-server-1\tnot supported here\tno"
	if lines[1] != want {
		t.Errorf("got  %q\nwant %q", lines[1], want)
	}
	if !strings.HasPrefix(lines[2], "c1\tserver-2\tno\tyes\tno\tunknown\t-\t0\t-\t-\ttable\t") {
		t.Errorf("a GPU with nothing known: got %q", lines[2])
	}
}
