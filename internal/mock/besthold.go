package mock

import (
	"errors"
	"fmt"
	"math"
)

// _bestHoldStepW is how far apart the limits BestHold tries are.
const _bestHoldStepW = 10

// _bestHoldHours is the site time BestHold plays each limit through.
const _bestHoldHours = 24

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
// It tries the limits from MaxW down to MinW, 10 W apart. For each it plays
// the replay's model through 24 hours of site time from cfg.Start, in the
// replay's own steps (250 ms x Speed of site time), with the load held at
// BaseW plus GPUs times the limit. A limit is good when the site is never
// dark and the charge never falls below one point above the reserve. The
// trace starts again at midnight, whatever cfg.Loop says: the 24 hours
// from a start in the afternoon need the next morning.
//
// It uses no clock and no network: the answer depends on cfg and the fleet
// alone.
func BestHold(cfg ReplayConfig, fleet Fleet) (float64, error) {
	switch {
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
	steps := int(math.Ceil(_bestHoldHours * 3600 / (_replayTick.Seconds() * cfg.Speed)))
	b := cfg.Site.Battery
	// One point above the reserve, as energy.
	lowestWh := b.CapacityWh * (b.ReservePct + 1) / 100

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
	return 0, fmt.Errorf("best hold: no limit from %g W down to %g W keeps the site up for %d hours with the charge a point above the reserve",
		fleet.MaxW, fleet.MinW, _bestHoldHours)
}
