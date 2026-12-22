// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package decision

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

// eightGPUs is two nodes of four GPUs of 100 W to 350 W, with no base
// power: firm F0 to F3 on the first, flexible X0 to X3 on the second. Every
// GPU enforces and wants limitMW.
func eightGPUs(limitMW int64) inventory.ClusterSnapshot {
	node := func(name, prefix string, class inventory.Class) inventory.Node {
		n := inventory.Node{Cluster: "c1", Name: name, Status: inventory.NodeLive}
		for i := range 4 {
			n.GPUs = append(n.GPUs, inventory.GPU{
				UUID: fmt.Sprintf("%s%d", prefix, i), MinLimitMW: 100_000, MaxLimitMW: 350_000,
				EnforcedLimitMW: limitMW, DesiredLimitMW: limitMW, Class: class, UtilizationPct: 100, Pod: "p",
			})
		}
		return n
	}
	return inventory.ClusterSnapshot{Nodes: []inventory.Node{
		node("firm", "F", inventory.ClassFirm), node("flexible", "X", inventory.ClassFlexible),
	}}
}

// apply makes each decision the GPU's wanted limit, and if enforce is set
// the limit it enforces too.
func apply(cluster *inventory.ClusterSnapshot, decisions []inventory.Decision, enforce bool) {
	for _, d := range decisions {
		for n := range cluster.Nodes {
			for g := range cluster.Nodes[n].GPUs {
				gpu := &cluster.Nodes[n].GPUs[g]
				if gpu.UUID != d.GPUUUID {
					continue
				}
				gpu.DesiredLimitMW = d.NewLimitMW
				if enforce {
					gpu.EnforcedLimitMW = d.NewLimitMW
				}
			}
		}
	}
}

func byGPU(decisions []inventory.Decision) map[string]inventory.Decision {
	out := make(map[string]inventory.Decision, len(decisions))
	for _, d := range decisions {
		out[d.GPUUUID] = d
	}
	return out
}

var _idleOpts = Options{MinRaiseMW: 5_000}

func TestPlanIdleGivesTheFreedPowerToBusyFirmGPUsFirst(t *testing.T) {
	// 1,300 W for the GPUs: 800 W of lowest limits and 500 W over.
	sup := site.Supply{AvailableNowMW: 1_300_000}
	now := time.Unix(1000, 0)

	// By class only, the four firm GPUs share the 500 W: 225 W each.
	cluster := eightGPUs(350_000)
	first, err := Plan(sup, false, cluster, _idleOpts, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	for uuid, d := range byGPU(first) {
		want := int64(225_000)
		if uuid[0] == 'X' {
			want = 100_000
		}
		if d.NewLimitMW != want {
			t.Errorf("by class only: %s at %d mW, want %d", uuid, d.NewLimitMW, want)
		}
	}
	apply(&cluster, first, true)

	// F2 and F3 are released. They fall to 100 W on this tick, with the
	// reason idle_release. F0 and F1 are not raised yet: F2 and F3 still
	// enforce 225 W.
	idle := Idle{Released: map[string]bool{"F2": true, "F3": true}}
	second, err := PlanIdle(sup, false, cluster, _idleOpts, now, nil, idle)
	if err != nil {
		t.Fatal(err)
	}
	got := byGPU(second)
	if len(got) != 2 || got["F2"].NewLimitMW != 100_000 || got["F3"].NewLimitMW != 100_000 ||
		got["F2"].Reason != ReasonIdleRelease || got["F3"].Reason != ReasonIdleRelease {
		t.Fatalf("on the tick of the release: %+v, want F2 and F3 lowered to 100 W as idle_release and nothing else", second)
	}
	apply(&cluster, second, true)

	// Their lower limits are enforced: the 500 W goes to the two busy
	// firm GPUs, 350 W each, and nothing to the flexible ones.
	third, err := PlanIdle(sup, false, cluster, _idleOpts, now, nil, idle)
	if err != nil {
		t.Fatal(err)
	}
	got = byGPU(third)
	if len(got) != 2 || got["F0"].NewLimitMW != 350_000 || got["F1"].NewLimitMW != 350_000 || got["F0"].Reason != "supply_follow" {
		t.Fatalf("once the release is enforced: %+v, want F0 and F1 raised to 350 W as supply_follow", third)
	}
}

func TestPlanIdleWakesAGPUInTwoMoves(t *testing.T) {
	sup := site.Supply{AvailableNowMW: 1_300_000}
	now := time.Unix(1000, 0)
	// F2 and F3 were released: F0 and F1 have the pool's 500 W.
	cluster := eightGPUs(100_000)
	for i := range 2 {
		cluster.Nodes[0].GPUs[i].EnforcedLimitMW, cluster.Nodes[0].GPUs[i].DesiredLimitMW = 350_000, 350_000
	}

	// F2 wakes. Three firm GPUs now share the 500 W: 266 W each. F0 and
	// F1 come down on this tick. F2 stays at 100 W: they still enforce
	// 350 W, and with F2 at 266 W the enforced limits would pass the pool.
	idle := Idle{Released: map[string]bool{"F3": true}, Waking: map[string]bool{"F2": true}}
	first, err := PlanIdle(sup, false, cluster, _idleOpts, now, nil, idle)
	if err != nil {
		t.Fatal(err)
	}
	got := byGPU(first)
	if len(got) != 2 || got["F0"].NewLimitMW != 266_000 || got["F1"].NewLimitMW != 266_000 {
		t.Fatalf("on the tick of the wake: %+v, want F0 and F1 lowered to 266 W and F2 left alone", first)
	}
	if !idle.Waking["F2"] {
		t.Fatal("F2 is no longer waking, and has not been raised")
	}

	// The lower limits are wanted but not enforced yet: F2 still waits.
	apply(&cluster, first, false)
	if again, _ := PlanIdle(sup, false, cluster, _idleOpts, now, nil, idle); len(again) != 0 {
		t.Fatalf("before the lower limits are enforced: %+v, want no decision", again)
	}

	// They are enforced: F2 is raised to its share, as idle_wake.
	apply(&cluster, first, true)
	second, err := PlanIdle(sup, false, cluster, _idleOpts, now, nil, idle)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].GPUUUID != "F2" || second[0].NewLimitMW != 266_000 || second[0].Reason != ReasonIdleWake {
		t.Fatalf("once the lower limits are enforced: %+v, want F2 raised to 266 W as idle_wake", second)
	}
}

func TestPlanIdleForgetsAWokenGPUThatIsAtItsShare(t *testing.T) {
	// The pool covers the lowest limits only: a GPU that wakes has
	// nothing to be raised to.
	cluster := eightGPUs(100_000)
	idle := Idle{Waking: map[string]bool{"F2": true}}
	got, err := PlanIdle(site.Supply{AvailableNowMW: 800_000}, false, cluster, _idleOpts, time.Unix(1000, 0), nil, idle)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %+v, %v, want no decision", got, err)
	}
	if idle.Waking["F2"] {
		t.Error("F2 still waits, at its share")
	}
}

func TestPlanIdleAReleasedFirmGPUDoesNotHoldFlexibleGPUsDown(t *testing.T) {
	// 2,200 W for the GPUs. F3 is released and stays at 100 W, below its
	// highest limit. That must not count as a firm GPU still to be raised:
	// the three busy firm GPUs take 1,050 W, and the 650 W left is the
	// flexible ones' to share: 100 W + 162 W each.
	sup := site.Supply{AvailableNowMW: 2_200_000}
	cluster := eightGPUs(100_000)
	idle := Idle{Released: map[string]bool{"F3": true}}
	got, err := PlanIdle(sup, false, cluster, _idleOpts, time.Unix(1000, 0), nil, idle)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{
		"F0": 350_000, "F1": 350_000, "F2": 350_000,
		"X0": 262_000, "X1": 262_000, "X2": 262_000, "X3": 262_000,
	}
	if len(got) != len(want) {
		t.Fatalf("%d decisions, want %d: %+v", len(got), len(want), got)
	}
	for uuid, d := range byGPU(got) {
		if d.NewLimitMW != want[uuid] {
			t.Errorf("%s at %d mW, want %d", uuid, d.NewLimitMW, want[uuid])
		}
	}
}

// With no GPU released or waking, PlanIdle is Plan: the same decisions in
// the same order, for supplies from nothing to more than the fleet takes,
// from limits low, high and mixed.
func TestPlanIdleWithNothingIdleIsPlan(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, start := range []int64{100_000, 225_000, 350_000} {
		for availW := int64(0); availW <= 3_200; availW += 50 {
			sup := site.Supply{AvailableNowMW: availW * 1000}
			cluster := eightGPUs(start)
			// One GPU wants less than it enforces, and one node is stale.
			cluster.Nodes[1].GPUs[3].DesiredLimitMW = 120_000
			cluster.Nodes = append(cluster.Nodes, inventory.Node{
				Cluster: "c1", Name: "gone", Status: inventory.NodeStale, BasePowerMW: 50_000,
				GPUs: []inventory.GPU{{UUID: "S0", MinLimitMW: 100_000, MaxLimitMW: 350_000, EnforcedLimitMW: 200_000}},
			})
			for _, stale := range []bool{false, true} {
				lastRaised := map[string]time.Time{"F0": now.Add(-time.Second)}
				opts := Options{MinRaiseMW: 5_000, RaiseCooldown: 2 * time.Second, MarginMW: 20_000}
				want, err := Plan(sup, stale, cluster, opts, now, lastRaised)
				if err != nil {
					t.Fatal(err)
				}
				for name, idle := range map[string]Idle{
					"zero":  {},
					"empty": {Released: map[string]bool{}, Waking: map[string]bool{}},
				} {
					got, err := PlanIdle(sup, stale, cluster, opts, now, lastRaised, idle)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("%d W from %d mW, stale %v, %s: PlanIdle gives %+v, Plan gives %+v", availW, start, stale, name, got, want)
					}
				}
			}
		}
	}
}

// A supply that cannot be seen sends a released GPU to its safe limit like
// any other.
func TestPlanIdleStaleSupplyIsAsInPlan(t *testing.T) {
	cluster := eightGPUs(350_000)
	idle := Idle{Released: map[string]bool{"F3": true}}
	got, err := PlanIdle(site.Supply{}, true, cluster, Options{SafeLimitMW: 150_000}, time.Unix(1000, 0), nil, idle)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 {
		t.Fatalf("%d decisions, want 8", len(got))
	}
	for _, d := range got {
		if d.NewLimitMW != 150_000 || d.Reason != "supply_stale" {
			t.Errorf("%s: %d mW as %s, want 150 W as supply_stale", d.GPUUUID, d.NewLimitMW, d.Reason)
		}
	}
}
