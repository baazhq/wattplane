package decision

import (
	"context"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

func TestPlanProportionalHeterogeneousCluster(t *testing.T) {
	// Default mock cluster:
	// node-a: Base 200W, 4 GPUs x [150W, 600W] -> [600W, 2400W] (flex 1800W = 75%)
	// node-b: Base 200W, 2 GPUs x [300W, 600W] -> [600W, 1200W] (flex 600W  = 25%)
	// Available site = 3400W (3,400,000 mW) -> minus 400W base = 3000W GPU pool.
	// Headroom = 3000 - 1200 = 1800W (75% of 2400W total flex):
	//   node-a each GPU: 150 + 0.75 * 450 = 487.5 -> 488W (488000 mW)
	//   node-b each GPU: 300 + 0.75 * 300 = 525W  (525000 mW)
	store := inventory.NewDefaultMock()
	snap, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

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
	if got := byUUID["GPU-A0"].NewLimitMW; got != 488_000 {
		t.Fatalf("GPU-A0 NewLimitMW = %d, want 488000", got)
	}
	if got := byUUID["GPU-B0"].NewLimitMW; got != 525_000 {
		t.Fatalf("GPU-B0 NewLimitMW = %d, want 525000", got)
	}
}

func TestPlanStaleNodeAndStaleSupply(t *testing.T) {
	store := inventory.NewDefaultMock()
	if err := store.SetNodeStatus("node-b", inventory.NodeStale); err != nil {
		t.Fatal(err)
	}
	snap, _ := store.Snapshot(context.Background())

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
