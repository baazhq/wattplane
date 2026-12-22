// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock

import (
	"errors"
	"fmt"
	"math"
)

// _bestHoldStepW is how far apart the limits BestHold tries are.
const _bestHoldStepW = 1

// _bestHoldHours is the site time BestHold plays each limit through for
// each day asked for.
const _bestHoldHours = 24

// _bestHoldMinMarginPct is the least BestHold keeps the charge above the
// reserve, in points of charge.
const _bestHoldMinMarginPct = 1

// Fleet is the load a fleet puts on the site when every GPU is held at one
// limit.
type Fleet struct {
	// GPUs is the number of GPUs.
	GPUs int
	// BaseW is what the servers draw without their GPUs, all together.
	BaseW float64
	// MinW and MaxW are the lowest and the highest limit of a GPU.
	MinW, MaxW float64
}

// BestHold returns the highest limit, in watts, that every GPU of the fleet
// can be held at through a day of the replay without the site going dark.
//
// It tries the limits from MaxW down to MinW, 1 W apart. For each it plays
// the replay's model through 24 hours of site time from cfg.Start, in the
// replay's own steps (250 ms x Speed of site time), with the load held at
// BaseW plus GPUs times the limit. A limit is good when the site is never
// dark and the charge never falls below the reserve plus marginPct points,
// the floor the controller's plan keeps with controller.reserve_margin.
// With a margin under 1 the floor is one point above the reserve. The
// trace starts again at midnight, whatever cfg.Loop says: the 24 hours
// from a start in the afternoon need the next morning.
//
// With days above 1 it plays that many times 24 hours, each day's sun
// scaled by cfg.DayScalePct.
//
// It uses no clock and no network: the answer depends on cfg, the fleet,
// the margin and the number of days alone.
func BestHold(cfg ReplayConfig, fleet Fleet, marginPct float64, days int) (float64, error) {
	res, err := BestHoldResult(cfg, fleet, marginPct, days)
	if err != nil {
		return 0, err
	}
	return res.LimitW, nil
}

// ErrNoHold is the error of BestHold when no limit of the fleet's range
// keeps the site up.
var ErrNoHold = errors.New("best hold: no limit keeps the site up")

// HoldResult is what holding every GPU at one limit gives.
type HoldResult struct {
	// LimitW is the limit every GPU was held at.
	LimitW float64
	// Hours is the site time played.
	Hours int
	// DarkSeconds is the site time the site was dark for.
	DarkSeconds float64
	// GPUEnergyWh is the energy the GPUs got: the limit times the number
	// of GPUs, for the time the site was not dark.
	GPUEnergyWh float64
	// LowestChargePct is the lowest charge of the battery, from the start
	// on.
	LowestChargePct float64
}

// BestHoldResult is BestHold with what holding that limit gives. Its error
// wraps ErrNoHold when no limit is good.
func BestHoldResult(cfg ReplayConfig, fleet Fleet, marginPct float64, days int) (HoldResult, error) {
	b := cfg.Site.Battery
	switch {
	case days < 1:
		return HoldResult{}, errors.New("best hold: the number of days must be 1 or more")
	case math.IsNaN(marginPct) || marginPct < 0 || b.ReservePct+marginPct >= 100:
		return HoldResult{}, errors.New("best hold: the margin must not be negative, and the reserve plus it must be below 100")
	case fleet.GPUs <= 0:
		return HoldResult{}, errors.New("best hold: the number of GPUs must be above zero")
	case math.IsNaN(fleet.BaseW) || math.IsInf(fleet.BaseW, 0) || fleet.BaseW < 0:
		return HoldResult{}, errors.New("best hold: the base power must not be negative")
	case math.IsNaN(fleet.MinW) || math.IsNaN(fleet.MaxW) || math.IsInf(fleet.MaxW, 0) || !(fleet.MinW > 0 && fleet.MinW <= fleet.MaxW):
		return HoldResult{}, errors.New("best hold: the lowest limit must be above zero and not above the highest")
	}
	// The floor, as energy.
	floorPct := b.ReservePct + math.Max(marginPct, _bestHoldMinMarginPct)
	lowestWh := b.CapacityWh * floorPct / 100

	for limit := fleet.MaxW; limit >= fleet.MinW; limit -= _bestHoldStepW {
		res, good, err := hold(cfg, fleet.GPUs, fleet.BaseW, limit, days, &lowestWh)
		if err != nil {
			return HoldResult{}, err
		}
		if good {
			return res, nil
		}
	}
	return HoldResult{}, fmt.Errorf("%w: none from %g W down to %g W for %d hours with the charge at %g%% or more",
		ErrNoHold, fleet.MaxW, fleet.MinW, _bestHoldHours*days, floorPct)
}

// Hold plays the replay's model through days times 24 hours of site time
// from cfg.Start with every one of gpus GPUs held at limitW, the way
// BestHold plays each limit it tries, and returns what that gives. It
// plays to the end whatever happens to the site.
func Hold(cfg ReplayConfig, gpus int, baseW, limitW float64, days int) (HoldResult, error) {
	switch {
	case days < 1:
		return HoldResult{}, errors.New("hold: the number of days must be 1 or more")
	case gpus <= 0:
		return HoldResult{}, errors.New("hold: the number of GPUs must be above zero")
	case math.IsNaN(baseW) || math.IsInf(baseW, 0) || baseW < 0:
		return HoldResult{}, errors.New("hold: the base power must not be negative")
	case math.IsNaN(limitW) || math.IsInf(limitW, 0) || limitW <= 0:
		return HoldResult{}, errors.New("hold: the limit must be above zero")
	}
	res, _, err := hold(cfg, gpus, baseW, limitW, days, nil)
	return res, err
}

// hold plays one limit. With a floor it stops at the first step that is
// dark or leaves the battery below the floor, and reports the limit as not
// good; what it returns then covers the steps made.
func hold(cfg ReplayConfig, gpus int, baseW, limitW float64, days int, floorWh *float64) (HoldResult, bool, error) {
	cfg.Loop = true
	r, err := NewReplay(cfg)
	if err != nil {
		return HoldResult{}, false, err
	}
	hours := _bestHoldHours * days
	stepSeconds := _replayTick.Seconds() * cfg.Speed
	steps := int(math.Ceil(float64(hours) * 3600 / stepSeconds))
	gpuW := float64(gpus) * limitW
	r.SetLoad(baseW + gpuW)

	res := HoldResult{LimitW: limitW, Hours: hours}
	lowestWh := r.State().EnergyWh
	good := floorWh == nil || lowestWh >= *floorWh
	for i := 0; good && i < steps; i++ {
		r.Step()
		st := r.State()
		lowestWh = math.Min(lowestWh, st.EnergyWh)
		if st.Dark {
			res.DarkSeconds += stepSeconds
		} else {
			res.GPUEnergyWh += gpuW * stepSeconds / 3600
		}
		if floorWh != nil {
			good = !st.Dark && st.EnergyWh >= *floorWh
		}
	}
	res.LowestChargePct = lowestWh / cfg.Site.Battery.CapacityWh * 100
	return res, good, nil
}
