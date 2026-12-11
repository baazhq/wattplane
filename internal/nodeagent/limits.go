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
)

// protoLimitMode is the mode as the inventory manager is told it. The
// inventory manager keeps recommendations only for a node in recommend mode.
func protoLimitMode(m LimitMode) inventoryv1.LimitMode {
	if m == ModeAutonomous {
		return inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS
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
)

// handleLimits acts on the limits in a report's answer. samples are the
// samples that report sent: they say what each GPU enforces now.
//
// A limit is acted on only while the answer says the limits are valid, which
// is while the site controller keeps renewing them. What the agent does when
// they run out, the fall to the safe limit, is roadmap step 2.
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

// setLimit sets one GPU's limit. The next sample reads back what the GPU
// then enforces; if that is still not the wanted limit, the next report
// sets it again.
func (a *Agent) setLimit(ctx context.Context, info gpu.Info, nowMW, wantMW int64) {
	if err := a.setter.SetLimit(ctx, info.UUID, wantMW); err != nil {
		// A call cut short because the agent is stopping is not a failure.
		if ctx.Err() == nil && a.note(info.UUID, wantMW, _noteSetFailed) {
			a.cfg.Logf("GPU %d (%s): set the limit to %s: %v; trying again every interval",
				info.Index, info.UUID, watts(wantMW), err)
		}
		return
	}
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
