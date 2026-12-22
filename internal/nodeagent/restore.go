// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package nodeagent

import (
	"context"
	"time"

	"github.com/baazhq/wattplane/internal/gpu"
)

// DefaultStopTimeout bounds what the agent does after it is told to stop:
// finding out whether it is being uninstalled and, if so, putting every
// limit back. It is under the 30 seconds Kubernetes gives a pod to stop.
const DefaultStopTimeout = 20 * time.Second

// To restore a GPU is to set its limit to its default limit, the one the
// driver reports as the default, and then leave the GPU alone. The agent
// restores in two cases, and in no other:
//
//   - in ModeRestore, once for each GPU (restoreDefaults);
//   - when it stops because it is being uninstalled (restoreOnUninstall).
//
// A restart never restores. An agent that stops for any other reason, or
// cannot tell why it stops, leaves every limit as it is: on a site with
// little power, GPUs that jump to full power while nobody is deciding is the
// dangerous direction.

// restoreDefaults is what ModeRestore does on each report: every GPU not
// yet dealt with since the agent entered the mode, and enforcing another
// limit than its default, is set to its default. A GPU is dealt with once
// its set went through or it was found at its default; a set that failed
// is tried again at the next report.
//
// samples are the latest samples, which say what each GPU enforces. A GPU
// with no sample waits for one.
func (a *Agent) restoreDefaults(ctx context.Context, samples []gpu.Sample) {
	if a.setter == nil {
		return
	}
	enforced := make(map[string]int64, len(samples))
	for _, s := range samples {
		enforced[s.UUID] = s.EnforcedLimitMW
	}
	for _, info := range a.registered {
		if _, done := a.restored[info.UUID]; done {
			continue
		}
		now, sampled := enforced[info.UUID]
		if !sampled {
			continue
		}
		if a.restoreOne(ctx, info, now, true) {
			a.restored[info.UUID] = struct{}{}
		}
	}
}

// restoreOne sets one GPU to its default limit unless it enforces it
// already, and returns whether the GPU needs nothing more. nowMW is the
// limit the GPU enforces; known says whether that is known.
func (a *Agent) restoreOne(ctx context.Context, info gpu.Info, nowMW int64, known bool) bool {
	def := info.DefaultLimitMW
	if def <= 0 {
		if a.note(info.UUID, 0, _noteNoDefault) {
			a.cfg.Logf("GPU %d (%s): no default limit is known; leaving it at %s",
				info.Index, info.UUID, enforcedText(nowMW, known))
		}
		return true
	}
	if known && nowMW == def {
		delete(a.limitErr, info.UUID)
		return true
	}
	if err := a.setter.SetLimit(ctx, info.UUID, def); err != nil {
		a.limitErr[info.UUID] = err.Error()
		if a.note(info.UUID, def, _noteRestoreFailed) {
			a.cfg.Logf("GPU %d (%s): set the default limit of %s: %v; trying again every interval",
				info.Index, info.UUID, watts(def), err)
		}
		return false
	}
	delete(a.limitErr, info.UUID)
	a.limitsSet = true
	delete(a.noted, info.UUID)
	a.cfg.Logf("GPU %d (%s): limit set from %s to the default of %s",
		info.Index, info.UUID, enforcedText(nowMW, known), watts(def))
	return true
}

// restoreOnUninstall runs when the agent has been told to stop. It asks
// Config.Uninstalling whether the agent is being uninstalled, and only on a
// plain yes sets every GPU of the node to its default limit, whatever the
// limit mode. With no answer it changes nothing.
func (a *Agent) restoreOnUninstall() {
	if a.cfg.Uninstalling == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.cfg.StopTimeout)
	defer cancel()

	uninstalling, err := a.cfg.Uninstalling(ctx)
	switch {
	case err != nil:
		a.cfg.Logf("stopping: cannot tell whether the agent is being uninstalled: %v; leaving every limit as it is", err)
		return
	case !uninstalling:
		a.cfg.Logf("stopping: the agent is not being uninstalled; leaving every limit as it is")
		return
	case a.setter == nil:
		a.cfg.Logf("stopping: the agent is being uninstalled; it has no way to set limits, so every limit is left as it is")
		return
	}
	a.cfg.Logf("stopping: the agent is being uninstalled; putting every GPU back to its default limit")

	// An agent that never registered may still be on a node whose GPUs an
	// earlier agent set.
	infos := a.registered
	if len(infos) == 0 {
		if infos, err = a.backend.Discover(ctx); err != nil {
			a.cfg.Logf("stopping: discover GPUs: %v; no limit was put back", err)
			return
		}
	}
	// Without a sample every GPU is set, whatever it enforces.
	enforced := make(map[string]int64, len(infos))
	if samples, err := a.backend.Sample(ctx); err == nil {
		for _, s := range samples {
			enforced[s.UUID] = s.EnforcedLimitMW
		}
	}
	clear(a.noted)
	left := 0
	for _, info := range infos {
		now, known := enforced[info.UUID]
		if !a.restoreOne(ctx, info, now, known) {
			left++
		}
	}
	if left > 0 {
		a.cfg.Logf("stopping: %d of %d GPUs could not be put back to their default limit; on this server run: wattplane-node-agent -restore-limits", left, len(infos))
		return
	}
	a.cfg.Logf("stopping: all %d GPUs are at their default limit", len(infos))
}
