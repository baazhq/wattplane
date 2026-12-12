package mock

import (
	"errors"
	"fmt"
	"math"
)

// Site is the fixed numbers of the solar and battery site a replay
// simulates.
type Site struct {
	// RatedACW is the inverter's AC rating.
	RatedACW float64 `yaml:"rated_ac_w" json:"rated_ac_w"`
	// PVPeakW is the array's rating: its output at a pv_fraction of 1.
	PVPeakW float64 `yaml:"pv_peak_w" json:"pv_peak_w"`
	Battery Battery `yaml:"battery" json:"battery"`
}

// Battery is the fixed numbers of the site's battery.
type Battery struct {
	CapacityWh float64 `yaml:"capacity_wh" json:"capacity_wh"`
	// ReservePct is the charge the battery keeps back.
	ReservePct    float64 `yaml:"reserve_pct" json:"reserve_pct"`
	MaxChargeW    float64 `yaml:"max_charge_w" json:"max_charge_w"`
	MaxDischargeW float64 `yaml:"max_discharge_w" json:"max_discharge_w"`
	// StartSoCPct is the charge a replay starts with.
	StartSoCPct float64 `yaml:"start_soc_pct" json:"start_soc_pct"`
	// RestartMarginPct is how far above the reserve the charge must be
	// before a dark site serves its load again.
	RestartMarginPct float64 `yaml:"restart_margin_pct" json:"restart_margin_pct"`
}

// Check reports whether the site's numbers make sense.
func (s Site) Check() error {
	b := s.Battery
	for name, v := range map[string]float64{
		"rated_ac_w": s.RatedACW, "pv_peak_w": s.PVPeakW, "battery.capacity_wh": b.CapacityWh,
		"battery.max_charge_w": b.MaxChargeW, "battery.max_discharge_w": b.MaxDischargeW,
	} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return fmt.Errorf("site.%s: must be above zero", name)
		}
	}
	switch {
	case !(b.ReservePct >= 0 && b.ReservePct < 100):
		return errors.New("site.battery.reserve_pct: must be from 0 to below 100")
	case !(b.StartSoCPct >= b.ReservePct && b.StartSoCPct <= 100):
		return errors.New("site.battery.start_soc_pct: must be from reserve_pct to 100")
	case !(b.RestartMarginPct >= 0 && b.ReservePct+b.RestartMarginPct < 100):
		return errors.New("site.battery.restart_margin_pct: must not be negative, and reserve_pct plus it must be below 100")
	}
	return nil
}

// DayState is the site at one moment of a replay.
type DayState struct {
	// SiteSeconds is the site's time, in seconds since midnight of the
	// trace's day. It keeps counting up when the trace starts again.
	SiteSeconds float64
	// EnergyWh is the energy in the battery.
	EnergyWh float64
	// Dark is true while the site serves no load: the battery reached its
	// reserve with too little sun, and has not charged back past the
	// restart margin.
	Dark bool

	// The powers over the last step.

	// PVAvailableW is what the sun could give.
	PVAvailableW float64
	// PVReportedW is what the array produced: less than PVAvailableW when
	// neither the load nor the battery could take the rest.
	PVReportedW float64
	// BatteryW is positive when discharging and negative when charging.
	BatteryW float64
	// LoadW is what the fleet asked for.
	LoadW float64
	// OutputW is the AC power served: LoadW, or zero when dark.
	OutputW float64
}

// SoCPct is the battery's charge as a percentage of its capacity.
func (s Site) SoCPct(st DayState) float64 {
	return st.EnergyWh / s.Battery.CapacityWh * 100
}

// start is the site at the start of a replay, at seconds since midnight.
func (s Site) start(seconds float64) DayState {
	return DayState{SiteSeconds: seconds, EnergyWh: s.Battery.CapacityWh * s.Battery.StartSoCPct / 100}
}

// _powerSlack is the shortfall, in watts, that still counts as a load met:
// it covers the rounding of the sums below.
const _powerSlack = 1e-6

// step moves the site forward by seconds of site time, with the sun giving
// sunW and the fleet asking for loadW throughout.
//
//  1. Sun above the load: the rest charges the battery, up to its charge
//     rate and up to full. Sun the battery cannot take is not produced.
//  2. Sun below the load: the battery makes up the difference, up to its
//     discharge rate and down to its reserve.
//  3. A load that still cannot be met turns the site dark: no output, and
//     the sun charges the battery. It stays dark until the charge is above
//     the reserve plus the restart margin.
func (s Site) step(st DayState, seconds, sunW, loadW float64) DayState {
	b := s.Battery
	hours := seconds / 3600
	reserveWh := b.CapacityWh * b.ReservePct / 100

	next := DayState{
		SiteSeconds:  st.SiteSeconds + seconds,
		EnergyWh:     st.EnergyWh,
		Dark:         st.Dark,
		PVAvailableW: sunW,
		LoadW:        loadW,
	}
	if next.Dark && next.EnergyWh > b.CapacityWh*(b.ReservePct+b.RestartMarginPct)/100 {
		next.Dark = false
	}

	if !next.Dark && sunW < loadW {
		need := loadW - sunW
		discharge := math.Min(need, b.MaxDischargeW)
		if hours > 0 {
			discharge = math.Min(discharge, math.Max(next.EnergyWh-reserveWh, 0)/hours)
		}
		if discharge >= need-_powerSlack {
			next.EnergyWh -= discharge * hours
			next.PVReportedW = sunW
			next.BatteryW = discharge
			next.OutputW = loadW
			return next
		}
		next.Dark = true
	}

	// Dark, or the sun covers the load: what the load leaves charges the
	// battery.
	served := loadW
	if next.Dark {
		served = 0
	}
	charge := math.Min(sunW-served, b.MaxChargeW)
	if hours > 0 {
		charge = math.Min(charge, math.Max(b.CapacityWh-next.EnergyWh, 0)/hours)
	}
	charge = math.Max(charge, 0)
	next.EnergyWh = math.Min(next.EnergyWh+charge*hours, b.CapacityWh)
	next.PVReportedW = served + charge
	if charge > 0 {
		next.BatteryW = -charge
	}
	next.OutputW = served
	return next
}
