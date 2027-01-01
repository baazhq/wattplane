// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package nodeagent

import (
	"context"
	"strconv"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/gpu"
)

// LimitMode says what the agent does with the limit the site controller
// wants on a GPU.
type LimitMode string

const (
	// ModeRecommend leaves the GPUs alone. The agent logs each wanted
	// limit, with the command that sets it, for a person to apply.
	ModeRecommend LimitMode = "recommend"
	// ModeAutonomous sets each wanted limit on its GPU.
	ModeAutonomous LimitMode = "autonomous"
	// ModeRestore sets every GPU that enforces another limit to its
	// default limit, once, and after that leaves the GPUs alone as
	// ModeRecommend does.
	ModeRestore LimitMode = "restore"
)

// protoLimitMode is the mode as the inventory manager is told it. The
// inventory manager keeps recommendations only for a node in recommend mode.
func protoLimitMode(m LimitMode) inventoryv1.LimitMode {
	switch m {
	case ModeAutonomous:
		return inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS
	case ModeRestore:
		return inventoryv1.LimitMode_LIMIT_MODE_RESTORE
	case ModeRecommend:
	}
	return inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND
}

// limitNote is what the agent last logged about one GPU's wanted limit.
type limitNote struct {
	limitMW int64
	what    noteKind
}

type noteKind int

const (
	_noteRecommended noteKind = iota + 1
	_noteSet
	_noteSetFailed
	_noteOutOfRange
	_noteSafeRecommended
	_noteSafeSet
	_noteSafeSetFailed
	_noteRestoreFailed
	_noteNoDefault
)

// handleLimits acts on the limits in a report's answer. samples are the
// samples that report sent: they say what each GPU enforces now.
//
// A limit is acted on only while the answer says the limits are valid, which
// is while the site controller keeps renewing them. holdSafeIfExpired is
// what the agent does when they run out.
func (a *Agent) handleLimits(ctx context.Context, resp *inventoryv1.ReportSamplesResponse, samples []gpu.Sample) {
	if resp.GetLimitsValidFor().AsDuration() <= 0 {
		return
	}

	enforced := make(map[string]int64, len(samples))
	for _, s := range samples {
		enforced[s.UUID] = s.EnforcedLimitMW
	}
	infos := make(map[string]gpu.Info, len(a.registered))
	for _, g := range a.registered {
		infos[g.UUID] = g
	}

	wanted := make(map[string]struct{}, len(resp.GetLimits()))
	for _, l := range resp.GetLimits() {
		uuid, want := l.GetUuid(), l.GetLimitMw()
		info, registered := infos[uuid]
		now, sampled := enforced[uuid]
		if !registered || !sampled {
			// A GPU that has left the node. The next rediscovery tells
			// the inventory manager.
			continue
		}
		wanted[uuid] = struct{}{}

		switch {
		case want == now:
			if a.noted[uuid].what == _noteRecommended {
				a.cfg.Logf("GPU %d (%s) now enforces the recommended %s", info.Index, uuid, watts(want))
			}
			delete(a.noted, uuid)
			delete(a.limitErr, uuid)
		case want < info.MinLimitMW || want > info.MaxLimitMW:
			// Never moved into range without a word: a limit the GPU
			// cannot take means the controller works from old figures.
			if a.note(uuid, want, _noteOutOfRange) {
				a.cfg.Logf("GPU %d (%s): the wanted limit of %s is outside what the GPU accepts, %s to %s; leaving it at %s",
					info.Index, uuid, watts(want), watts(info.MinLimitMW), watts(info.MaxLimitMW), watts(now))
			}
		case a.cfg.LimitMode == ModeAutonomous:
			a.setLimit(ctx, info, now, want)
		default:
			if a.note(uuid, want, _noteRecommended) {
				a.cfg.Logf("GPU %d (%s): recommended limit %s, enforcing %s; to apply: nvidia-smi -i %s -pl %s",
					info.Index, uuid, watts(want), watts(now), uuid, wattsArg(want))
			}
		}
	}

	// Forget what was logged for a GPU that no longer has a wanted limit.
	for uuid := range a.noted {
		if _, ok := wanted[uuid]; !ok {
			delete(a.noted, uuid)
		}
	}
}

// safeLimit returns the limit a GPU falls to when the limits run out: the
// site's safe limit from the settings, or with none the GPU's own, in both
// cases fitted into the range the GPU accepts.
func (a *Agent) safeLimit(info gpu.Info) int64 {
	safe := info.SafeLimitMW
	if a.siteSafeMW > 0 {
		safe = a.siteSafeMW
	}
	safe = max(safe, info.MinLimitMW)
	if info.MaxLimitMW > 0 {
		safe = min(safe, info.MaxLimitMW)
	}
	return safe
}

// holdSafeIfExpired looks whether the limits handed to the agent have run
// out, and if so brings every GPU that enforces more than its safe limit
// down to it. It returns whether they have run out.
//
// Limits run out when the site controller stops renewing them, or when the
// agent cannot reach the inventory manager for as long as they were valid.
// Either way nobody can vouch for the supply any more, so the agent stops
// relying on it. A GPU already at or below its safe limit is left alone:
// with the supply unseen, the agent never raises a limit.
//
// samples are the latest samples, which say what each GPU enforces; nil if
// there are none. In recommend mode the agent sets nothing and logs the
// safe limit for a person to apply.
func (a *Agent) holdSafeIfExpired(parent context.Context, samples []gpu.Sample) bool {
	if a.cfg.Now().Before(a.validUntil) {
		if a.expired {
			a.expired = false
			a.cfg.Logf("limits are in force again")
			// What was logged about safe limits is over.
			clear(a.noted)
		}
		return false
	}
	if len(a.registered) == 0 {
		return true
	}
	if !a.expired {
		a.expired = true
		clear(a.noted)
		a.cfg.Logf("limits are no longer in force: the site controller has stopped renewing them, or the inventory manager cannot be reached; holding every GPU at its safe limit")
	}

	// The call that brought the agent here may have used up its own time.
	ctx, cancel := context.WithTimeout(parent, a.cfg.CallTimeout)
	defer cancel()

	enforced := make(map[string]int64, len(samples))
	for _, s := range samples {
		enforced[s.UUID] = s.EnforcedLimitMW
	}
	for _, info := range a.registered {
		safe := a.safeLimit(info)
		now, sampled := enforced[info.UUID]
		if sampled && now <= safe {
			continue
		}

		switch {
		case a.cfg.LimitMode != ModeAutonomous:
			if a.note(info.UUID, safe, _noteSafeRecommended) {
				a.cfg.Logf("GPU %d (%s): recommended safe limit %s, enforcing %s; to apply: nvidia-smi -i %s -pl %s",
					info.Index, info.UUID, watts(safe), enforcedText(now, sampled), info.UUID, wattsArg(safe))
			}
		case !sampled && a.noted[info.UUID] == limitNote{limitMW: safe, what: _noteSafeSet}:
			// Set already, and there is no sample to say it did not hold.
		default:
			if err := a.setter.SetLimit(ctx, info.UUID, safe); err != nil {
				// A call cut short because the agent is stopping is not a failure.
				if parent.Err() == nil {
					a.limitErr[info.UUID] = err.Error()
					if a.note(info.UUID, safe, _noteSafeSetFailed) {
						a.cfg.Logf("GPU %d (%s): set the safe limit of %s: %v; trying again every interval",
							info.Index, info.UUID, watts(safe), err)
					}
				}
				continue
			}
			delete(a.limitErr, info.UUID)
			a.limitsSet = true
			if a.note(info.UUID, safe, _noteSafeSet) {
				a.cfg.Logf("GPU %d (%s): limit set from %s to the safe limit of %s",
					info.Index, info.UUID, enforcedText(now, sampled), watts(safe))
			}
		}
	}
	return true
}

// enforcedText formats the limit a GPU enforces, which is not known without
// a sample.
func enforcedText(mw int64, sampled bool) string {
	if !sampled {
		return "an unknown limit"
	}
	return watts(mw)
}

// setLimit sets one GPU's limit. The next sample reads back what the GPU
// then enforces; if that is still not the wanted limit, the next report
// sets it again.
func (a *Agent) setLimit(ctx context.Context, info gpu.Info, nowMW, wantMW int64) {
	if err := a.setter.SetLimit(ctx, info.UUID, wantMW); err != nil {
		// A call cut short because the agent is stopping is not a failure.
		if ctx.Err() == nil {
			// Reported with the GPU's next sample, and until a set goes
			// through.
			a.limitErr[info.UUID] = err.Error()
			if a.note(info.UUID, wantMW, _noteSetFailed) {
				a.cfg.Logf("GPU %d (%s): set the limit to %s: %v; trying again every interval",
					info.Index, info.UUID, watts(wantMW), err)
			}
		}
		return
	}
	delete(a.limitErr, info.UUID)
	a.limitsSet = true
	if a.note(info.UUID, wantMW, _noteSet) {
		a.cfg.Logf("GPU %d (%s): limit set from %s to %s", info.Index, info.UUID, watts(nowMW), watts(wantMW))
	}
}

// note records what is about to be logged for a GPU, and returns false if
// the same thing was the last thing logged for it.
func (a *Agent) note(uuid string, limitMW int64, what noteKind) bool {
	n := limitNote{limitMW: limitMW, what: what}
	if a.noted[uuid] == n {
		return false
	}
	a.noted[uuid] = n
	return true
}

// wattsArg formats milliwatts as the watts nvidia-smi takes.
func wattsArg(mw int64) string {
	return strconv.FormatFloat(float64(mw)/1000, 'f', -1, 64)
}

// watts formats milliwatts for a log line, such as "250 W".
func watts(mw int64) string {
	return wattsArg(mw) + " W"
}
