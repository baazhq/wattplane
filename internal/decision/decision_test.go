// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package decision

import (
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

// defaultCluster is the two-node cluster of docs/gpu_follows_supply.md:
// node-a with four GPUs of 150 W to 600 W, node-b with two of 300 W to
// 600 W, every GPU enforcing 600 W and 200 W of base power per node.
func defaultCluster() inventory.ClusterSnapshot {
	gpus := func(prefix string, n int, minMW int64) []inventory.GPU {
		out := make([]inventory.GPU, n)
		for i := range out {
			out[i] = inventory.GPU{
				UUID: prefix + string(rune('0'+i)), MinLimitMW: minMW, MaxLimitMW: 600_000,
				DefaultLimitMW: 600_000, SafeLimitMW: minMW, EnforcedLimitMW: 600_000, PowerDrawMW: 600_000,
			}
		}
		return out
	}
	return inventory.ClusterSnapshot{Nodes: []inventory.Node{
		{Cluster: "c1", Name: "node-a", Status: inventory.NodeLive, BasePowerMW: 200_000, GPUs: gpus("GPU-A", 4, 150_000)},
		{Cluster: "c1", Name: "node-b", Status: inventory.NodeLive, BasePowerMW: 200_000, GPUs: gpus("GPU-B", 2, 300_000)},
	}}
}

func TestPlanProportionalHeterogeneousCluster(t *testing.T) {
	// The cluster of defaultCluster:
	// node-a: Base 200W, 4 GPUs x [150W, 600W] -> [600W, 2400W] (flex 1800W = 75%)
	// node-b: Base 200W, 2 GPUs x [300W, 600W] -> [600W, 1200W] (flex 600W  = 25%)
	// Available site = 3400W (3,400,000 mW) -> minus 400W base = 3000W GPU pool.
	// Headroom = 3000 - 1200 = 1800W (75% of 2400W total flex):
	//   node-a each GPU: 150 + 0.75 * 450 = 487.5 -> 487W (487000 mW), rounded down
	//   node-b each GPU: 300 + 0.75 * 300 = 525W  (525000 mW)
	snap := defaultCluster()

	sup := site.Supply{AvailableNowMW: 3_400_000}
	now := time.Unix(1000, 0)
	decs, err := Plan(sup, false, snap, DefaultOptions(), now, nil)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(decs) != 6 {
		t.Fatalf("got %d decisions, want 6", len(decs))
	}

	byUUID := make(map[string]inventory.Decision)
	for _, d := range decs {
		byUUID[d.GPUUUID] = d
		if d.Reason != "supply_follow" {
			t.Fatalf("gpu %s reason = %q, want supply_follow", d.GPUUUID, d.Reason)
		}
	}
	if got := byUUID["GPU-A0"].NewLimitMW; got != 487_000 {
		t.Fatalf("GPU-A0 NewLimitMW = %d, want 487000", got)
	}
	if got := byUUID["GPU-B0"].NewLimitMW; got != 525_000 {
		t.Fatalf("GPU-B0 NewLimitMW = %d, want 525000", got)
	}
}

func TestPlanStaleNodeAndStaleSupply(t *testing.T) {
	snap := defaultCluster()
	snap.Nodes[1].Status = inventory.NodeStale

	// node-b is stale with 200W base + 2*600W enforced = 1400W still counted as drawn.
	// node-a has 200W base.
	// Total available = 3000W -> gpuPool for node-a = 3000 - 200 - 1400 = 1400W -> 350W per GPU on node-a.
	sup := site.Supply{AvailableNowMW: 3_000_000}
	now := time.Unix(1000, 0)
	decs, err := Plan(sup, false, snap, DefaultOptions(), now, nil)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(decs) != 4 {
		t.Fatalf("got %d decisions (only live node-a should change), want 4", len(decs))
	}
	for _, d := range decs {
		if d.Node != "node-a" || d.NewLimitMW != 350_000 {
			t.Fatalf("unexpected decision: %+v", d)
		}
	}

	// Stale supply drops all live GPUs to SafeLimitMW.
	decs, err = Plan(sup, true, snap, DefaultOptions(), now, nil)
	if err != nil {
		t.Fatalf("Plan stale supply: %v", err)
	}
	if len(decs) != 4 {
		t.Fatalf("got %d stale decisions, want 4", len(decs))
	}
	for _, d := range decs {
		if !d.Stale || d.Reason != "supply_stale" || d.NewLimitMW != 150_000 {
			t.Fatalf("unexpected stale decision: %+v", d)
		}
	}
}

func TestPlanHysteresis(t *testing.T) {
	now := time.Unix(1000, 0)
	opts := Options{MinRaiseMW: 10_000, RaiseCooldown: 5 * time.Second}
	lastRaised := map[string]time.Time{"GPU-0": now.Add(-2 * time.Second)}

	snap := inventory.ClusterSnapshot{
		Nodes: []inventory.Node{{
			Name:        "n1",
			Status:      inventory.NodeLive,
			BasePowerMW: 200_000,
			GPUs: []inventory.GPU{{
				UUID:            "GPU-0",
				MinLimitMW:      150_000,
				MaxLimitMW:      600_000,
				EnforcedLimitMW: 300_000,
			}},
		}},
	}

	// Raise blocked by cooldown.
	decs, err := Plan(site.Supply{AvailableNowMW: 700_000}, false, snap, opts, now, lastRaised)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 0 {
		t.Fatalf("expected raise blocked by cooldown, got %+v", decs)
	}

	// Raise allowed after cooldown.
	decs, err = Plan(site.Supply{AvailableNowMW: 700_000}, false, snap, opts, now.Add(4*time.Second), lastRaised)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].NewLimitMW != 500_000 {
		t.Fatalf("expected raise to 500000, got %+v", decs)
	}

	// Drop happens immediately even within cooldown.
	decs, err = Plan(site.Supply{AvailableNowMW: 400_000}, false, snap, opts, now, lastRaised)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].NewLimitMW != 200_000 {
		t.Fatalf("expected immediate drop to 200000, got %+v", decs)
	}
}

func TestPlanComparesWithTheLimitLastDecided(t *testing.T) {
	// The controller decided 487 W and 525 W on an earlier tick. The GPUs
	// still enforce 600 W: the agents have not set the limits yet, or run
	// in recommend mode. The same supply must not bring the same decisions
	// again.
	snap := defaultCluster()
	for i := range snap.Nodes[0].GPUs {
		snap.Nodes[0].GPUs[i].DesiredLimitMW = 487_000
	}
	for i := range snap.Nodes[1].GPUs {
		snap.Nodes[1].GPUs[i].DesiredLimitMW = 525_000
	}
	decs, err := Plan(site.Supply{AvailableNowMW: 3_400_000}, false, snap, DefaultOptions(), time.Unix(1000, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 0 {
		t.Fatalf("decided again what was already decided: %+v", decs)
	}

	// A lower supply changes them, from the decided limit.
	decs, err = Plan(site.Supply{AvailableNowMW: 1_000_000}, false, snap, DefaultOptions(), time.Unix(1000, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 6 || decs[0].OldLimitMW != 487_000 || decs[0].NewLimitMW != 150_000 || decs[0].Cluster != "c1" {
		t.Fatalf("decisions at a lower supply: %+v", decs)
	}
}

func TestPlanStaleSupplyUsesTheSiteSafeLimit(t *testing.T) {
	snap := defaultCluster()
	opts := DefaultOptions()

	// 200 W fits node-a's GPUs (150 W to 600 W); node-b's accept no less
	// than 300 W.
	opts.SafeLimitMW = 200_000
	decs, err := Plan(site.Supply{}, true, snap, opts, time.Unix(1000, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 6 {
		t.Fatalf("got %d decisions, want 6", len(decs))
	}
	for _, d := range decs {
		want := int64(200_000)
		if d.Node == "node-b" {
			want = 300_000
		}
		if d.NewLimitMW != want || d.Reason != "supply_stale" {
			t.Errorf("gpu %s on %s: %d mW for %s, want %d mW for supply_stale", d.GPUUUID, d.Node, d.NewLimitMW, d.Reason, want)
		}
	}
}

func TestHoldPutsEveryLiveGPUAtOneLimitFittedIntoItsRange(t *testing.T) {
	now := time.Unix(1700000000, 0)
	snap := defaultCluster()
	// One GPU is already there, and node-b is stale.
	snap.Nodes[0].GPUs[1].DesiredLimitMW = 200_000
	snap.Nodes[1].Status = inventory.NodeStale

	got := Hold(snap, 200_000, 5_000_000, now)
	if len(got) != 3 {
		t.Fatalf("%d decisions, want 3: node-a's GPUs that are not at 200 W", len(got))
	}
	for _, d := range got {
		if d.Node != "node-a" || d.GPUUUID == "GPU-A1" || d.OldLimitMW != 600_000 || d.NewLimitMW != 200_000 ||
			d.Reason != "held" || d.Stale || d.AvailableSiteMW != 5_000_000 || !d.Time.Equal(now) {
			t.Errorf("decision %+v", d)
		}
	}

	// A limit outside a GPU's range is fitted into it: node-b's GPUs go no
	// lower than 300 W, and no GPU goes above 600 W.
	snap = defaultCluster()
	limits := func(decisions []inventory.Decision) map[string]int64 {
		out := map[string]int64{}
		for _, d := range decisions {
			out[d.GPUUUID] = d.NewLimitMW
		}
		return out
	}
	low := limits(Hold(snap, 100_000, 0, now))
	if len(low) != 6 || low["GPU-A0"] != 150_000 || low["GPU-B0"] != 300_000 {
		t.Errorf("held at 100 W: %v, want 150 W on node-a and 300 W on node-b", low)
	}
	if high := Hold(snap, 900_000, 0, now); len(high) != 0 {
		t.Errorf("held at 900 W with every GPU at its highest 600 W: %d decisions, want none", len(high))
	}
}

func TestSafePutsEveryLiveGPUAtItsSafeLimit(t *testing.T) {
	now := time.Unix(1700000000, 0)
	snap := defaultCluster()
	// One GPU is already there, and node-b is stale.
	snap.Nodes[0].GPUs[1].DesiredLimitMW = 150_000
	snap.Nodes[1].Status = inventory.NodeStale

	got := Safe(snap, 0, 2_000_000, ReasonOutsideMissing, now)
	if len(got) != 3 {
		t.Fatalf("%d decisions, want 3: node-a's GPUs that are not at their safe limit", len(got))
	}
	for _, d := range got {
		if d.Node != "node-a" || d.OldLimitMW != 600_000 || d.NewLimitMW != 150_000 || d.Reason != "outside_budget_missing" ||
			d.Stale || d.AvailableSiteMW != 2_000_000 || !d.Time.Equal(now) {
			t.Errorf("decision %+v", d)
		}
	}

	// The site's safe limit is fitted into each GPU's range, as when the
	// supply is stale: 200 W for node-a, and node-b's lowest, 300 W.
	snap = defaultCluster()
	for _, d := range Safe(snap, 200_000, 0, ReasonOutsideMissing, now) {
		want := int64(200_000)
		if d.Node == "node-b" {
			want = 300_000
		}
		if d.NewLimitMW != want {
			t.Errorf("gpu %s on %s: %d mW, want %d", d.GPUUUID, d.Node, d.NewLimitMW, want)
		}
	}
}
