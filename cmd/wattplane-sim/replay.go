// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/mock"
)

const (
	// _loadEvery is how often the fleet's draw is read from the inventory.
	_loadEvery = time.Second
	// _loadTimeout is how long one read of it may take.
	_loadTimeout = 2 * time.Second
)

// replayOf is the replay the config file's replay block names.
func replayOf(cfg config) (mock.ReplayConfig, error) {
	rc := cfg.Replay
	trace, err := mock.LoadTrace(rc.Trace)
	if err != nil {
		return mock.ReplayConfig{}, fmt.Errorf("load trace: %w", err)
	}
	return mock.ReplayConfig{
		Trace:       trace,
		Speed:       rc.Speed,
		Start:       rc.start,
		Loop:        rc.Loop,
		DayScalePct: rc.DayScalePct,
		Site:        rc.Site,
		Unit:        uint8(cfg.Unit),
	}, nil
}

// bestHold prints the highest limit, in whole watts, that every GPU of
// cfg.BestHold can be held at through 24 site hours of the replay of
// cfg.Replay. It reads the trace and nothing else: no clock, no network.
func bestHold(cfg config, out io.Writer) error {
	replayCfg, err := replayOf(cfg)
	if err != nil {
		return err
	}
	limit, err := mock.BestHold(replayCfg, *cfg.BestHold, cfg.BestHoldMarginPct, cfg.BestHoldDays)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%.0f\n", limit)
	return err
}

// loadFollower keeps the simulator's load equal to what the fleet draws.
type loadFollower struct {
	query inventoryv1.QueryServiceClient
	sim   *mock.Sim
	log   *slog.Logger
	// failing is true after a read that failed, so a failure is logged
	// once, not every second.
	failing bool
}

// run reads the load once a second until ctx is done.
func (f *loadFollower) run(ctx context.Context) {
	t := time.NewTicker(_loadEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.read(ctx)
		}
	}
}

// read sets the simulator's load from the inventory. A read that fails leaves
// the load as it was.
func (f *loadFollower) read(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, _loadTimeout)
	defer cancel()
	resp, err := f.query.ListNodes(ctx, &inventoryv1.ListNodesRequest{})
	if err != nil {
		if !f.failing && ctx.Err() == nil {
			f.log.Warn("cannot read the load from the inventory manager; keeping the last one", "err", err)
		}
		f.failing = true
		return
	}
	if f.failing {
		f.log.Info("reading the load from the inventory manager again")
		f.failing = false
	}
	f.sim.SetLoad(fleetWatts(resp.GetNodes()))
}

// fleetWatts is what the fleet draws: the base power and the GPU draw of
// every live node.
func fleetWatts(nodes []*inventoryv1.Node) float64 {
	var mw int64
	for _, n := range nodes {
		if n.GetStatus() != inventoryv1.NodeStatus_NODE_STATUS_LIVE {
			continue
		}
		mw += n.GetInfo().GetBasePowerMw()
		for _, g := range n.GetGpus() {
			mw += g.GetSample().GetPowerDrawMw()
		}
	}
	return float64(mw) / 1000
}
