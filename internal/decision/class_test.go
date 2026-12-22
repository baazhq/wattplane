// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package decision

import (
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

// classCluster is two nodes of 250 W base power, each with two firm and two
// flexible GPUs of 100 W to 350 W, every GPU at limitMW. The fleet takes
// 1,300 W with every GPU at its lowest limit, 2,300 W with the firm ones at
// their highest, and 3,300 W with all of them there.
func classCluster(limitMW int64) inventory.ClusterSnapshot {
	node := func(name string) inventory.Node {
		n := inventory.Node{Cluster: "c1", Name: name, Status: inventory.NodeLive, BasePowerMW: 250_000}
		for i, class := range []inventory.Class{inventory.ClassFirm, inventory.ClassFlexible, inventory.ClassFirm, ""} {
			n.GPUs = append(n.GPUs, inventory.GPU{
				UUID: name + "-" + string(rune('0'+i)), MinLimitMW: 100_000, MaxLimitMW: 350_000,
				DesiredLimitMW: limitMW, EnforcedLimitMW: limitMW, Class: class,
			})
		}
		return n
	}
	return inventory.ClusterSnapshot{Nodes: []inventory.Node{node("a"), node("b")}}
}

// after returns each class's limit once the decisions are applied to snap,
// and fails the test if GPUs of one class differ or the limits pass poolMW.
func after(t *testing.T, snap inventory.ClusterSnapshot, decs []inventory.Decision, availableMW int64) (firmMW, flexibleMW int64) {
	t.Helper()
	limit := make(map[string]int64)
	for _, d := range decs {
		limit[d.GPUUUID] = d.NewLimitMW
	}
	total := int64(0)
	firmMW, flexibleMW = -1, -1
	for _, n := range snap.Nodes {
		total += n.BasePowerMW
		for _, g := range n.GPUs {
			mw, ok := limit[g.UUID]
			if !ok {
				mw = g.CurrentLimitMW()
			}
			total += mw
			if mw%1000 != 0 {
				t.Errorf("GPU %s: %d mW is not a whole watt", g.UUID, mw)
			}
			of := &flexibleMW
			if g.Class == inventory.ClassFirm {
				of = &firmMW
			}
			if *of >= 0 && *of != mw {
				t.Errorf("GPU %s: %d mW, others of its class %d mW", g.UUID, mw, *of)
			}
			*of = mw
		}
	}
	if total > availableMW && firmMW+flexibleMW > 200_000 {
		t.Errorf("base power and limits take %d mW of %d mW", total, availableMW)
	}
	return firmMW, flexibleMW
}

func TestPlanSplitsThePoolByClass(t *testing.T) {
	tests := []struct {
		name        string
		availableMW int64
		// startMW is every GPU's limit before the plan.
		startMW      int64
		firmMW       int64
		flexibleMW   int64
		reason       string
		wantNoChange bool
	}{
		// 3,400 W: more than the 3,300 W the fleet can take.
		{name: "a pool that fits everything", availableMW: 3_400_000, startMW: 100_000,
			firmMW: 350_000, flexibleMW: 350_000, reason: "supply_max"},
		// 2,900 W: 500 W base, 800 W of lowest limits, 1,000 W brings the
		// firm GPUs to 350 W, and the 600 W left is 150 W per flexible GPU.
		{name: "firm at full, flexible reduced", availableMW: 2_900_000, startMW: 350_000,
			firmMW: 350_000, flexibleMW: 250_000, reason: "supply_follow"},
		// 2,907 W: 607 W left is 151.75 W per flexible GPU, rounded down.
		{name: "limits are rounded down", availableMW: 2_907_000, startMW: 350_000,
			firmMW: 350_000, flexibleMW: 251_000, reason: "supply_follow"},
		// 2,300 W is exactly the firm GPUs at full.
		{name: "exactly firm at full", availableMW: 2_300_000, startMW: 350_000,
			firmMW: 350_000, flexibleMW: 100_000, reason: "supply_follow"},
		// 2,010 W: 710 W above the lowest limits is 177.5 W per firm GPU,
		// rounded down, and nothing is left for the flexible ones.
		{name: "a pool below firm at full", availableMW: 2_010_000, startMW: 350_000,
			firmMW: 277_000, flexibleMW: 100_000, reason: "supply_follow"},
		{name: "a pool below the lowest limits", availableMW: 900_000, startMW: 350_000,
			firmMW: 100_000, flexibleMW: 100_000, reason: "supply_floor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snap := classCluster(tt.startMW)
			decs, err := Plan(site.Supply{AvailableNowMW: tt.availableMW}, false, snap, DefaultOptions(), time.Unix(1000, 0), nil)
			if err != nil {
				t.Fatal(err)
			}
			firm, flexible := after(t, snap, decs, tt.availableMW)
			if firm != tt.firmMW || flexible != tt.flexibleMW {
				t.Errorf("firm %d mW, flexible %d mW; want %d and %d", firm, flexible, tt.firmMW, tt.flexibleMW)
			}
			for _, d := range decs {
				if d.Reason != tt.reason {
					t.Errorf("GPU %s: reason %q, want %q", d.GPUUUID, d.Reason, tt.reason)
				}
			}
		})
	}
}

func TestPlanPutsTheClassOnEachDecision(t *testing.T) {
	snap := classCluster(350_000)
	decs, err := Plan(site.Supply{AvailableNowMW: 1_000_000}, false, snap, DefaultOptions(), time.Unix(1000, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 8 {
		t.Fatalf("got %d decisions, want 8", len(decs))
	}
	want := map[string]inventory.Class{"a-0": inventory.ClassFirm, "a-1": inventory.ClassFlexible, "a-3": ""}
	for _, d := range decs {
		if class, ok := want[d.GPUUUID]; ok && d.Class != class {
			t.Errorf("GPU %s: class %q, want %q", d.GPUUUID, d.Class, class)
		}
	}
}

func TestPlanRaisesFirmGPUsBeforeFlexibleOnes(t *testing.T) {
	// Every GPU is at 100 W and the pool now fits everything, but the firm
	// GPUs were raised a moment ago and must wait. The flexible ones wait
	// with them: none may pass a firm GPU on the way up.
	snap := classCluster(100_000)
	now := time.Unix(1000, 0)
	lastRaised := make(map[string]time.Time)
	for _, n := range snap.Nodes {
		for _, g := range n.GPUs {
			if g.Class == inventory.ClassFirm {
				lastRaised[g.UUID] = now.Add(-time.Second)
			}
		}
	}
	opts := DefaultOptions()
	supply := site.Supply{AvailableNowMW: 3_400_000}

	decs, err := Plan(supply, false, snap, opts, now, lastRaised)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 0 {
		t.Fatalf("raised while the firm GPUs wait: %+v", decs)
	}

	// Once the wait is over, all of them go up together.
	decs, err = Plan(supply, false, snap, opts, now.Add(opts.RaiseCooldown), lastRaised)
	if err != nil {
		t.Fatal(err)
	}
	if firm, flexible := after(t, snap, decs, supply.AvailableNowMW); firm != 350_000 || flexible != 350_000 {
		t.Errorf("firm %d mW, flexible %d mW; want both at 350000", firm, flexible)
	}
}

func TestPlanBringsAFirmGPUToItsHighestLimitByASmallRaise(t *testing.T) {
	// 348 W to 350 W is less than the smallest raise worth making, but a
	// firm GPU left short of its highest limit would hold every flexible
	// GPU down for good.
	snap := classCluster(348_000)
	decs, err := Plan(site.Supply{AvailableNowMW: 3_400_000}, false, snap, DefaultOptions(), time.Unix(1000, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if firm, flexible := after(t, snap, decs, 3_400_000); firm != 350_000 || flexible != 350_000 {
		t.Errorf("firm %d mW, flexible %d mW; want both at 350000", firm, flexible)
	}
}
