// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"sort"
	"time"

	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/inventory"
)

// idleTracker remembers, for each GPU, when it last did work, and from
// that which GPUs have given up their power. It is kept in memory: after a
// restart every GPU counts as busy from the first tick that sees it.
type idleTracker struct {
	// lastBusy is when each GPU's use was last at or above the idle
	// threshold, or when the controller first saw the GPU.
	lastBusy map[string]time.Time
	// idle holds the GPUs whose use was below the threshold on the last
	// tick.
	idle map[string]bool
	// released and waking are what the plan is told: see decision.Idle.
	released map[string]bool
	waking   map[string]bool
}

func newIdleTracker() *idleTracker {
	return &idleTracker{
		lastBusy: make(map[string]time.Time),
		idle:     make(map[string]bool),
		released: make(map[string]bool),
		waking:   make(map[string]bool),
	}
}

// idleChange is one GPU that gave up its power, or woke, on a tick.
type idleChange struct {
	cluster, node string
	gpu           inventory.GPU
	// idleFor is how long the GPU had done no work when it was released.
	idleFor time.Duration
}

// observe takes in one tick's snapshot. It returns what the plan is told
// about idle GPUs, and the GPUs that were released and that woke on this
// tick. apply is false on a tick where idle GPUs keep their power whatever
// the setting says: while one limit is held on every GPU.
//
// A GPU is idle while its use is below cfg.IdleBelowPct. With idle release
// on, an idle GPU is released once it has been idle for cfg.IdleAfter, and
// at once if no pod uses it. The moment its use is at or above the
// threshold it is busy again, and it wakes: it rejoins the sharing on this
// tick. A GPU released when idle release is turned off rejoins the same
// way. The GPUs of a stale node are left as they were.
func (t *idleTracker) observe(cluster inventory.ClusterSnapshot, cfg Config, now time.Time, apply bool) (idle decision.Idle, released, woke []idleChange) {
	on := cfg.IdleRelease && apply
	seen := make(map[string]bool)
	for _, n := range cluster.Nodes {
		for _, g := range n.GPUs {
			seen[g.UUID] = true
			if n.Status == inventory.NodeStale {
				continue
			}
			if _, ok := t.lastBusy[g.UUID]; !ok {
				t.lastBusy[g.UUID] = now
			}
			isIdle := g.UtilizationPct < cfg.IdleBelowPct
			if !isIdle {
				t.lastBusy[g.UUID] = now
			}
			t.idle[g.UUID] = isIdle

			idleFor := now.Sub(t.lastBusy[g.UUID])
			was := t.released[g.UUID]
			is := on && isIdle && (g.Pod == "" || idleFor >= cfg.IdleAfter)
			switch {
			case is && !was:
				t.released[g.UUID] = true
				delete(t.waking, g.UUID)
				released = append(released, idleChange{n.Cluster, n.Name, g, idleFor})
			case !is && was:
				delete(t.released, g.UUID)
				// Also when idle release was turned off: the GPU gets
				// its power back in the same two moves.
				t.waking[g.UUID] = true
				if !isIdle {
					woke = append(woke, idleChange{cluster: n.Cluster, node: n.Name, gpu: g})
				}
			}
		}
	}
	for _, m := range []map[string]bool{t.idle, t.released, t.waking} {
		for uuid := range m {
			if !seen[uuid] {
				delete(m, uuid)
			}
		}
	}
	for uuid := range t.lastBusy {
		if !seen[uuid] {
			delete(t.lastBusy, uuid)
		}
	}
	return decision.Idle{Released: t.released, Waking: t.waking}, released, woke
}

// raised tells the tracker that a GPU that woke has been raised.
func (t *idleTracker) raised(uuid string) { delete(t.waking, uuid) }

// IdleGPU is one idle GPU as /status shows it.
type IdleGPU struct {
	UUID string `json:"uuid"`
	// IdleSince is when the GPU last did work, or when the controller
	// first saw it if it has done none since.
	IdleSince time.Time `json:"idle_since"`
	// Released is true if the GPU has given up its power.
	Released bool `json:"released"`
}

// WakingGPU is a GPU that gave up its power, is working again and waits
// to be raised.
type WakingGPU struct {
	UUID string `json:"uuid"`
}

// status returns the idle GPUs and the ones waiting to be raised, ordered
// by UUID.
func (t *idleTracker) status() ([]IdleGPU, []WakingGPU) {
	idle := make([]IdleGPU, 0, len(t.idle))
	for uuid, is := range t.idle {
		if is {
			idle = append(idle, IdleGPU{UUID: uuid, IdleSince: t.lastBusy[uuid], Released: t.released[uuid]})
		}
	}
	sort.Slice(idle, func(i, j int) bool { return idle[i].UUID < idle[j].UUID })
	waking := make([]WakingGPU, 0, len(t.waking))
	for uuid := range t.waking {
		waking = append(waking, WakingGPU{UUID: uuid})
	}
	sort.Slice(waking, func(i, j int) bool { return waking[i].UUID < waking[j].UUID })
	return idle, waking
}
