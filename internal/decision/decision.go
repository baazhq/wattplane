// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package decision implements the cluster-wide per-GPU power decision math
// for Use Case 1.1 in milliwatts (mW).
package decision

import (
	"fmt"
	"time"

	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

// Options configures the Decision loop's safety margin and hysteresis.
type Options struct {
	MarginMW      int64
	MinRaiseMW    int64
	RaiseCooldown time.Duration
	// SafeLimitMW is the site's safe limit, fitted into the range each GPU
	// accepts. Zero means each GPU's own safe limit.
	SafeLimitMW int64
}

// DefaultOptions returns default options for Use Case 1.1 (5 W min raise, 2s cooldown).
func DefaultOptions() Options {
	return Options{
		MinRaiseMW:    5_000,
		RaiseCooldown: 2 * time.Second,
	}
}

type gpuRef struct {
	cluster string
	node    string
	gpu     inventory.GPU
}

// SafeLimitMW returns the limit g falls to when the supply cannot be seen:
// the site's safe limit if siteSafeMW is set, otherwise the GPU's own, in
// both cases fitted into the range the GPU accepts.
func SafeLimitMW(g inventory.GPU, siteSafeMW int64) int64 {
	safe := g.EffectiveSafeLimitMW()
	if siteSafeMW > 0 {
		safe = siteSafeMW
	}
	return clampMW(safe, g.MinLimitMW, g.MaxLimitMW)
}

// The reasons of the decisions made for idle GPUs.
const (
	// ReasonIdleRelease is the reason of a decision that lowers a GPU
	// because it is idle and gives up its power.
	ReasonIdleRelease = "idle_release"
	// ReasonIdleWake is the reason of a decision that raises a GPU that
	// gave up its power and is working again.
	ReasonIdleWake = "idle_wake"
)

// Idle is what a plan is told about idle GPUs when idle GPUs give up
// their power. The zero value means none does: the plan shares the power
// by class only.
type Idle struct {
	// Released holds the UUIDs of the GPUs that have given up their
	// power. Each gets its lowest limit and takes no part in the sharing.
	Released map[string]bool
	// Waking holds the UUIDs of the GPUs that gave up their power, are
	// working again and have not been raised since. Each stays at the
	// limit it has until the limits the GPUs enforce now leave room for
	// its new one. PlanIdle removes a GPU that is not below its share.
	Waking map[string]bool
}

// Plan computes target per-GPU power limits (in milliwatts) from the site Supply
// and full ClusterSnapshot, returning only the GPUs whose limit should change.
// A GPU's limit is the one last decided for it (inventory.GPU.CurrentLimitMW).
func Plan(
	supply site.Supply,
	staleSupply bool,
	cluster inventory.ClusterSnapshot,
	opts Options,
	now time.Time,
	lastRaised map[string]time.Time,
) ([]inventory.Decision, error) {
	return PlanIdle(supply, staleSupply, cluster, opts, now, lastRaised, Idle{})
}

// PlanIdle is Plan with idle GPUs giving up their power.
//
// A released GPU gets its lowest limit, and the pool that is left is shared
// among the others as Plan shares it, firm first. A decision that lowers a
// released GPU carries ReasonIdleRelease.
//
// A GPU that wakes is raised in two moves, so that the site is never
// overdrawn. On the tick it rejoins the sharing, the limits of the others
// come down. It is raised, with ReasonIdleWake, only on a tick where the
// limits the GPUs enforce now, by their latest samples, leave room for its
// new limit in the pool. Until then it keeps the limit it has, and cannot
// draw more than that.
//
// Giving power up is two moves too. On the tick a GPU is released its limit
// comes down, and while it still enforces more than its lowest limit, no
// other GPU is raised unless the enforced limits leave room: a GPU that
// woke in between could draw all of its old limit.
//
// A supply that cannot be seen sends every GPU to its safe limit, released
// or not, as in Plan.
func PlanIdle(
	supply site.Supply,
	staleSupply bool,
	cluster inventory.ClusterSnapshot,
	opts Options,
	now time.Time,
	lastRaised map[string]time.Time,
	idle Idle,
) ([]inventory.Decision, error) {
	if opts.MinRaiseMW == 0 && opts.RaiseCooldown == 0 {
		def := DefaultOptions()
		opts.MinRaiseMW, opts.RaiseCooldown = def.MinRaiseMW, def.RaiseCooldown
	}

	availMW := supply.AvailableNowMW - max64(0, opts.MarginMW)
	if availMW < 0 {
		availMW = 0
	}

	var liveGPUs []gpuRef
	var liveBaseMW, staleDrawnMW int64

	for _, n := range cluster.Nodes {
		if n.BasePowerMW < 0 {
			return nil, fmt.Errorf("decision: node %q negative base_power_mw %d", n.Name, n.BasePowerMW)
		}
		if n.Status == inventory.NodeStale {
			staleDrawnMW += n.BasePowerMW
			for _, g := range n.GPUs {
				staleDrawnMW += g.EnforcedLimitMW
			}
			continue
		}
		liveBaseMW += n.BasePowerMW
		for _, g := range n.GPUs {
			if g.MinLimitMW < 0 || g.MaxLimitMW < g.MinLimitMW {
				return nil, fmt.Errorf("decision: gpu %s invalid limits [%d, %d]", g.UUID, g.MinLimitMW, g.MaxLimitMW)
			}
			liveGPUs = append(liveGPUs, gpuRef{cluster: n.Cluster, node: n.Name, gpu: g})
		}
	}

	if len(liveGPUs) == 0 {
		return nil, nil
	}

	if staleSupply {
		var out []inventory.Decision
		for _, ref := range liveGPUs {
			safe := SafeLimitMW(ref.gpu, opts.SafeLimitMW)
			if ref.gpu.CurrentLimitMW() != safe {
				out = append(out, inventory.Decision{
					Time:            now,
					Cluster:         ref.cluster,
					Node:            ref.node,
					GPUUUID:         ref.gpu.UUID,
					Class:           ref.gpu.Class,
					OldLimitMW:      ref.gpu.CurrentLimitMW(),
					NewLimitMW:      safe,
					Reason:          "supply_stale",
					AvailableSiteMW: availMW,
					Stale:           true,
				})
			}
		}
		return out, nil
	}

	gpuPoolMW := max64(0, availMW-liveBaseMW-staleDrawnMW)
	targets, reason := allocateMW(gpuPoolMW, liveGPUs, idle.Released)

	minRaise := max64(1_000, opts.MinRaiseMW)

	// due says whether a GPU's limit changes on this tick.
	due := func(g inventory.GPU, target int64) bool {
		diff := target - g.CurrentLimitMW()
		switch {
		case diff <= -500:
			// Drop immediately to prevent site overdraw.
			return true
		case diff >= minRaise, diff > 0 && target == g.MaxLimitMW:
			// A small raise is not worth a change, unless it brings the
			// GPU to its highest limit: it would never get there.
			if opts.RaiseCooldown <= 0 || lastRaised == nil {
				return true
			}
			prev, ok := lastRaised[g.UUID]
			return !ok || now.Sub(prev) >= opts.RaiseCooldown
		}
		return false
	}

	// Firm GPUs are raised first: while one of them is still below its
	// highest limit after this tick, no flexible GPU is raised. A released
	// firm GPU is left out: it is idle, and would hold every flexible GPU
	// down for as long as it is.
	firmBelowMax := false
	for i, ref := range liveGPUs {
		g := ref.gpu
		if g.Class != inventory.ClassFirm || idle.Released[g.UUID] {
			continue
		}
		after := g.CurrentLimitMW()
		// One that woke counts at the limit it has: its raise may wait.
		if target := clampMW(targets[i], g.MinLimitMW, g.MaxLimitMW); due(g, target) && !idle.Waking[g.UUID] {
			after = target
		}
		if after < g.MaxLimitMW {
			firmBelowMax = true
		}
	}

	// While a released GPU still enforces more than its lowest limit, the
	// power it gives up is not free yet: every raise waits for room, as
	// the raise of a GPU that woke always does.
	landing := false
	for _, ref := range liveGPUs {
		if g := ref.gpu; idle.Released[g.UUID] && g.EnforcedLimitMW > g.MinLimitMW {
			landing = true
		}
	}

	decide := func(ref gpuRef, target int64, why string) inventory.Decision {
		return inventory.Decision{
			Time:            now,
			Cluster:         ref.cluster,
			Node:            ref.node,
			GPUUUID:         ref.gpu.UUID,
			Class:           ref.gpu.Class,
			OldLimitMW:      ref.gpu.CurrentLimitMW(),
			NewLimitMW:      target,
			Reason:          why,
			AvailableSiteMW: availMW,
			Stale:           false,
		}
	}

	var out []inventory.Decision
	// after is each GPU's limit once this tick's decisions are made, and
	// waiting the GPUs whose raise waits for room.
	after := make([]int64, len(liveGPUs))
	var waiting []int
	for i, ref := range liveGPUs {
		g := ref.gpu
		target := clampMW(targets[i], g.MinLimitMW, g.MaxLimitMW)
		current := g.CurrentLimitMW()
		after[i] = current
		if idle.Waking[g.UUID] && target <= current {
			// At its share already: it has nothing to wait for.
			delete(idle.Waking, g.UUID)
		}
		if !due(g, target) {
			continue
		}
		if g.Class != inventory.ClassFirm && target > current && firmBelowMax {
			continue
		}
		if target > current && (landing || idle.Waking[g.UUID]) {
			waiting = append(waiting, i)
			continue
		}
		why := reason
		if idle.Released[g.UUID] && target < current {
			why = ReasonIdleRelease
		}
		out = append(out, decide(ref, target, why))
		after[i] = target
	}
	if len(waiting) == 0 {
		return out, nil
	}

	// What the GPUs can draw between now and the next tick: each one's
	// limit after this tick, or the one it still enforces if that is
	// higher, because a lower limit takes a report to reach the GPU.
	var boundMW int64
	for i, ref := range liveGPUs {
		boundMW += max(after[i], ref.gpu.EnforcedLimitMW)
	}
	// Firm GPUs first: while one of them waits, no flexible GPU is raised.
	firmWaits := false
	for _, firm := range []bool{true, false} {
		for _, i := range waiting {
			ref := liveGPUs[i]
			g := ref.gpu
			if (g.Class == inventory.ClassFirm) != firm || (!firm && firmWaits) {
				continue
			}
			target := clampMW(targets[i], g.MinLimitMW, g.MaxLimitMW)
			was, will := max(after[i], g.EnforcedLimitMW), max(target, g.EnforcedLimitMW)
			if boundMW-was+will > gpuPoolMW {
				// The others have not come down yet.
				firmWaits = firmWaits || firm
				continue
			}
			boundMW += will - was
			after[i] = target
			why := reason
			if idle.Waking[g.UUID] {
				why = ReasonIdleWake
			}
			out = append(out, decide(ref, target, why))
		}
	}

	return out, nil
}

// ReasonHeld is the reason of a decision made by Hold.
const ReasonHeld = "held"

// Hold returns the decisions that bring every GPU of a live node to one
// limit, holdMW fitted into the range the GPU accepts, whatever the supply
// is. A GPU already there gets no decision. Raises are not held back: there
// is no supply to follow. availableMW is recorded with each decision.
func Hold(cluster inventory.ClusterSnapshot, holdMW, availableMW int64, now time.Time) []inventory.Decision {
	var out []inventory.Decision
	for _, n := range cluster.Nodes {
		if n.Status == inventory.NodeStale {
			continue
		}
		for _, g := range n.GPUs {
			target := clampMW(holdMW, g.MinLimitMW, g.MaxLimitMW)
			if g.CurrentLimitMW() == target {
				continue
			}
			out = append(out, inventory.Decision{
				Time:            now,
				Cluster:         n.Cluster,
				Node:            n.Name,
				GPUUUID:         g.UUID,
				Class:           g.Class,
				OldLimitMW:      g.CurrentLimitMW(),
				NewLimitMW:      target,
				Reason:          ReasonHeld,
				AvailableSiteMW: availableMW,
			})
		}
	}
	return out
}

// The reasons of the decisions made because of a budget from outside.
const (
	// ReasonOutsideBudget is the reason of a decision made on a tick where
	// a budget from outside was lower than what the site's own supply
	// allowed.
	ReasonOutsideBudget = "outside_budget"
	// ReasonOutsideMissing is the reason of a decision that sends a GPU to
	// its safe limit because a budget from outside is required and none is
	// in force.
	ReasonOutsideMissing = "outside_budget_missing"
)

// ReasonConnectionLimitMissing is the reason of a decision that sends a
// GPU to its safe limit because the supply is read from a meter and no
// connection limit is stored.
const ReasonConnectionLimitMissing = "connection_limit_missing"

// Safe returns the decisions that bring every GPU of a live node to its
// safe limit, as SafeLimitMW works it out, for the reason given. A GPU
// already there gets no decision. The supply can be seen, so the decisions
// are not marked stale. availableMW is recorded with each decision.
func Safe(cluster inventory.ClusterSnapshot, siteSafeMW, availableMW int64, reason string, now time.Time) []inventory.Decision {
	var out []inventory.Decision
	for _, n := range cluster.Nodes {
		if n.Status == inventory.NodeStale {
			continue
		}
		for _, g := range n.GPUs {
			target := SafeLimitMW(g, siteSafeMW)
			if g.CurrentLimitMW() == target {
				continue
			}
			out = append(out, inventory.Decision{
				Time:            now,
				Cluster:         n.Cluster,
				Node:            n.Name,
				GPUUUID:         g.UUID,
				Class:           g.Class,
				OldLimitMW:      g.CurrentLimitMW(),
				NewLimitMW:      target,
				Reason:          reason,
				AvailableSiteMW: availableMW,
			})
		}
	}
	return out
}

// allocateMW hands poolMW out to the GPUs, in four steps:
//
//  1. Every GPU gets its lowest limit.
//  2. What is left goes to the firm GPUs, up to their highest limit, each
//     in proportion to the room between its lowest and highest limit.
//  3. What is still left goes to the flexible GPUs, by the same rule.
//  4. Every limit is rounded down to a whole watt, so that the limits
//     together never pass the pool.
//
// A GPU whose class is not known is flexible. A pool below the lowest limits
// still gives every GPU its lowest limit: a GPU accepts nothing lower.
//
// A GPU in released keeps its lowest limit and takes no part in steps 2
// and 3.
func allocateMW(poolMW int64, gpus []gpuRef, released map[string]bool) ([]int64, string) {
	out := make([]int64, len(gpus))
	var sumMin, sumMax int64
	for i, ref := range gpus {
		out[i] = ref.gpu.MinLimitMW
		sumMin += ref.gpu.MinLimitMW
		if released[ref.gpu.UUID] {
			sumMax += ref.gpu.MinLimitMW
		} else {
			sumMax += ref.gpu.MaxLimitMW
		}
	}

	left := poolMW - sumMin
	if left <= 0 {
		return out, "supply_floor"
	}
	left = share(left, gpus, out, true, released)
	share(left, gpus, out, false, released)

	if poolMW >= sumMax {
		return out, "supply_max"
	}
	return out, "supply_follow"
}

// share hands leftMW out to the firm GPUs, or to the others, on top of the
// lowest limit each already has in out, and returns what it did not hand
// out. If leftMW covers the room of all of them, each gets its highest
// limit. Otherwise each gets its part in proportion to its room, rounded
// down to a whole watt, and nothing is left. The GPUs in released get
// nothing.
func share(leftMW int64, gpus []gpuRef, out []int64, firm bool, released map[string]bool) int64 {
	var room int64
	for _, ref := range gpus {
		if (ref.gpu.Class == inventory.ClassFirm) == firm && !released[ref.gpu.UUID] {
			room += ref.gpu.MaxLimitMW - ref.gpu.MinLimitMW
		}
	}
	if room == 0 {
		return leftMW
	}
	for i, ref := range gpus {
		g := ref.gpu
		if (g.Class == inventory.ClassFirm) != firm || released[g.UUID] {
			continue
		}
		if leftMW >= room {
			out[i] = g.MaxLimitMW
			continue
		}
		part := float64(leftMW) * float64(g.MaxLimitMW-g.MinLimitMW) / float64(room)
		// A lowest limit that is not a whole watt stays as it is.
		out[i] = max(g.MinLimitMW, (g.MinLimitMW+int64(part))/1000*1000)
	}
	return max(leftMW-room, 0)
}

func clampMW(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if hi > 0 && v > hi {
		return hi
	}
	return v
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
