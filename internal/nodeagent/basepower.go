// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package nodeagent

import (
	"context"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/gpu"
)

// DefaultNodePowerInterval is how often the agent reads the server's power
// from its BMC.
const DefaultNodePowerInterval = 10 * time.Second

// PowerReader reads the power the whole server draws now, in milliwatts,
// from its BMC.
type PowerReader interface {
	ReadPowerMW(ctx context.Context) (int64, error)
}

// nodePower holds the last reading of the server's power. A BMC can take
// seconds to answer, so a goroutine of its own reads it and reports never
// wait for it.
type nodePower struct {
	reader PowerReader
	now    func() time.Time
	logf   func(format string, args ...any)

	mu       sync.Mutex
	interval time.Duration
	totalMW  int64
	readAt   time.Time // zero until the first reading
	// changed wakes the reading loop when the interval changes.
	changed chan struct{}
}

func newNodePower(reader PowerReader, interval time.Duration, now func() time.Time, logf func(string, ...any)) *nodePower {
	return &nodePower{reader: reader, now: now, logf: logf, interval: interval, changed: make(chan struct{}, 1)}
}

// run reads the BMC every interval until ctx is done. A reading that fails
// is logged when the failures start and end, and the last good reading
// stays in use meanwhile.
func (p *nodePower) run(ctx context.Context) {
	failing := false
	for {
		mw, err := p.reader.ReadPowerMW(ctx)
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		first := p.readAt.IsZero()
		if err == nil {
			p.totalMW, p.readAt = mw, p.now()
		}
		interval := p.interval
		p.mu.Unlock()

		switch {
		case err != nil && !failing:
			failing = true
			if first {
				p.logf("read the server's power from its BMC: %v; using the configured base power and trying again every %s", err, interval)
			} else {
				p.logf("read the server's power from its BMC: %v; keeping the last reading and trying again every %s", err, interval)
			}
		case err == nil && (failing || first):
			failing = false
			p.logf("the BMC reports %s for the whole server; reading it every %s", watts(mw), interval)
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-p.changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// setInterval changes how often the BMC is read, from the next reading on.
func (p *nodePower) setInterval(d time.Duration) {
	p.mu.Lock()
	same := p.interval == d
	p.interval = d
	p.mu.Unlock()
	if !same {
		select {
		case p.changed <- struct{}{}:
		default:
		}
	}
}

// latest returns the last reading, and false if there is none yet.
func (p *nodePower) latest() (totalMW int64, readAt time.Time, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.totalMW, p.readAt, !p.readAt.IsZero()
}

// measurePower works out the node's base power from the BMC's last reading
// and the GPU samples just taken, remembers it for the next registration,
// and returns it for the report. It returns nil if the agent reads no BMC
// or has no reading yet: the base power then stays as it is.
//
// A BMC measures the whole server, GPUs included, so what the GPUs drew is
// taken off. The two are not read at the same instant, so the result moves
// a little when the GPUs' draw changes quickly; it never goes below zero.
// With Config.GPUPowerExcluded the reading is the base power as it is.
func (a *Agent) measurePower(samples []gpu.Sample) *inventoryv1.NodePower {
	if a.power == nil {
		return nil
	}
	total, readAt, ok := a.power.latest()
	if !ok {
		return nil
	}
	base := total
	if !a.cfg.GPUPowerExcluded {
		for _, s := range samples {
			base -= s.PowerDrawMW
		}
		base = max(base, 0)
	}
	a.measured = &inventoryv1.NodePower{
		BasePowerMw:  base,
		TotalPowerMw: total,
		ReadAt:       timestamppb.New(readAt),
	}
	return a.measured
}
