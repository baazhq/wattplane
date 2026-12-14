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
	b := cfg.Site.Battery
	switch {
	case days < 1:
		return 0, errors.New("best hold: the number of days must be 1 or more")
	case math.IsNaN(marginPct) || marginPct < 0 || b.ReservePct+marginPct >= 100:
		return 0, errors.New("best hold: the margin must not be negative, and the reserve plus it must be below 100")
	case fleet.GPUs <= 0:
		return 0, errors.New("best hold: the number of GPUs must be above zero")
	case math.IsNaN(fleet.BaseW) || math.IsInf(fleet.BaseW, 0) || fleet.BaseW < 0:
		return 0, errors.New("best hold: the base power must not be negative")
	case math.IsNaN(fleet.MinW) || math.IsInf(fleet.MaxW, 0) || !(fleet.MinW > 0 && fleet.MinW <= fleet.MaxW):
		return 0, errors.New("best hold: the lowest limit must be above zero and not above the highest")
	}
	cfg.Loop = true
	if _, err := NewReplay(cfg); err != nil {
		return 0, err
	}
	hours := _bestHoldHours * days
	steps := int(math.Ceil(float64(hours) * 3600 / (_replayTick.Seconds() * cfg.Speed)))
	// The floor, as energy.
	floorPct := b.ReservePct + math.Max(marginPct, _bestHoldMinMarginPct)
	lowestWh := b.CapacityWh * floorPct / 100

	for limit := fleet.MaxW; limit >= fleet.MinW; limit -= _bestHoldStepW {
		r, err := NewReplay(cfg)
		if err != nil {
			return 0, err
		}
		r.SetLoad(fleet.BaseW + float64(fleet.GPUs)*limit)
		good := r.State().EnergyWh >= lowestWh
		for i := 0; good && i < steps; i++ {
			r.Step()
			st := r.State()
			good = !st.Dark && st.EnergyWh >= lowestWh
		}
		if good {
			return limit, nil
		}
	}
	return 0, fmt.Errorf("best hold: no limit from %g W down to %g W keeps the site up for %d hours with the charge at %g%% or more",
		fleet.MaxW, fleet.MinW, hours, floorPct)
}
