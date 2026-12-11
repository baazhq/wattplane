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
	targets, reason := allocateProportionalMW(gpuPoolMW, liveGPUs)

	minRaise := max64(1_000, opts.MinRaiseMW)
	var out []inventory.Decision

	for i, ref := range liveGPUs {
		g := ref.gpu
		target := clampMW(targets[i], g.MinLimitMW, g.MaxLimitMW)
		current := g.CurrentLimitMW()
		diff := target - current

		apply := false
		switch {
		case diff <= -500:
			// Drop immediately to prevent site overdraw.
			apply = true
		case diff >= minRaise:
			if opts.RaiseCooldown <= 0 || lastRaised == nil {
				apply = true
			} else if prev, ok := lastRaised[g.UUID]; !ok || now.Sub(prev) >= opts.RaiseCooldown {
				apply = true
			}
		}

		if apply {
			out = append(out, inventory.Decision{
				Time:            now,
				Cluster:         ref.cluster,
				Node:            ref.node,
				GPUUUID:         g.UUID,
				OldLimitMW:      current,
				NewLimitMW:      target,
				Reason:          reason,
				AvailableSiteMW: availMW,
				Stale:           false,
			})
		}
	}

	return out, nil
}

func allocateProportionalMW(poolMW int64, gpus []gpuRef) ([]int64, string) {
	out := make([]int64, len(gpus))
	var sumMin, sumMax int64
	for _, ref := range gpus {
		sumMin += ref.gpu.MinLimitMW
		sumMax += ref.gpu.MaxLimitMW
	}

	if poolMW <= sumMin {
		for i, ref := range gpus {
			out[i] = ref.gpu.MinLimitMW
		}
		return out, "supply_floor"
	}
	if poolMW >= sumMax {
		for i, ref := range gpus {
			out[i] = ref.gpu.MaxLimitMW
		}
		return out, "supply_max"
	}

	headroom := float64(poolMW - sumMin)
	flexTotal := float64(sumMax - sumMin)
	for i, ref := range gpus {
		flex := float64(ref.gpu.MaxLimitMW - ref.gpu.MinLimitMW)
		if flexTotal > 0 {
			// Round to nearest watt (1000 mW) cleanly, then clamp.
			watts := float64(ref.gpu.MinLimitMW) + headroom*(flex/flexTotal)
			out[i] = int64(watts+500) / 1000 * 1000
		} else {
			out[i] = ref.gpu.MinLimitMW
		}
	}
	return out, "supply_follow"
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
