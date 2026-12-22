// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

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
	// InverterEfficiencyPct is the share of the power the inverter takes
	// in for the load that reaches the load, from 50 to 100. Zero means
	// 100: no loss.
	InverterEfficiencyPct float64 `yaml:"inverter_efficiency_pct" json:"inverter_efficiency_pct"`
	// OwnUseW is what the inverter draws for itself, whether it serves a
	// load or not.
	OwnUseW float64 `yaml:"own_use_w" json:"own_use_w"`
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
	// RoundTripEfficiencyPct is the share of the energy sent into the
	// battery that comes out of it again, from 50 to 100. Zero means 100:
	// no loss. Half of the loss is taken on the way in and half on the way
	// out.
	RoundTripEfficiencyPct float64 `yaml:"round_trip_efficiency_pct" json:"round_trip_efficiency_pct"`
}

// The bounds of the two efficiencies, in percent.
const (
	_minEfficiencyPct = 50
	_maxEfficiencyPct = 100
)

// efficiency turns a percentage of the config file into a factor. Zero, a
// key that was left out, is no loss.
func efficiency(pct float64) float64 {
	if pct == 0 {
		return 1
	}
	return pct / 100
}

// inverterEfficiency is the inverter's efficiency as a factor.
func (s Site) inverterEfficiency() float64 {
	return efficiency(s.InverterEfficiencyPct)
}

// oneWayEfficiency is what is left of energy on its way into the battery,
// and again on its way out: the square root of the round-trip efficiency.
func (b Battery) oneWayEfficiency() float64 {
	return math.Sqrt(efficiency(b.RoundTripEfficiencyPct))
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
	for name, v := range map[string]float64{
		"inverter_efficiency_pct": s.InverterEfficiencyPct, "battery.round_trip_efficiency_pct": b.RoundTripEfficiencyPct,
	} {
		if v != 0 && !(v >= _minEfficiencyPct && v <= _maxEfficiencyPct) {
			return fmt.Errorf("site.%s: must be from %d to %d", name, _minEfficiencyPct, _maxEfficiencyPct)
		}
	}
	switch {
	case math.IsNaN(s.OwnUseW) || math.IsInf(s.OwnUseW, 0) || s.OwnUseW < 0:
		return errors.New("site.own_use_w: must not be negative")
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

	// OtherLoadW is, at a site on a grid connection, what the load that
	// shares the connection with compute draws. Zero at a solar and
	// battery site.
	OtherLoadW float64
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
// To serve the load the inverter takes in the load divided by its
// efficiency, plus its own use. Energy that goes into the battery is
// multiplied by the battery's one-way efficiency, and energy that comes out
// of it is divided by it. The battery's charge and discharge rates bound the
// power at the battery, before that loss on the way in and after it on the
// way out. With both efficiencies at 100 and no own use, the intake is the
// load and nothing is lost.
//
//  1. Sun above the intake: the rest charges the battery, up to its charge
//     rate and up to full. Sun the battery cannot take is not produced.
//  2. Sun below the intake: the battery makes up the difference, up to its
//     discharge rate and down to its reserve.
//  3. An intake that still cannot be met turns the site dark: no output, and
//     the sun charges the battery. It stays dark until the charge is above
//     the reserve plus the restart margin. A dark inverter still draws its
//     own use: from the sun first, then from the battery, also below the
//     reserve.
func (s Site) step(st DayState, seconds, sunW, loadW float64) DayState {
	b := s.Battery
	hours := seconds / 3600
	reserveWh := b.CapacityWh * b.ReservePct / 100
	oneWay := b.oneWayEfficiency()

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

	// What the inverter takes in to serve the load.
	intake := loadW/s.inverterEfficiency() + s.OwnUseW
	if !next.Dark && sunW < intake {
		need := intake - sunW
		discharge := math.Min(need, b.MaxDischargeW)
		if hours > 0 {
			discharge = math.Min(discharge, math.Max(next.EnergyWh-reserveWh, 0)*oneWay/hours)
		}
		if discharge >= need-_powerSlack {
			next.EnergyWh -= discharge / oneWay * hours
			next.PVReportedW = sunW
			next.BatteryW = discharge
			next.OutputW = loadW
			return next
		}
		next.Dark = true
	}

	served := loadW
	if next.Dark {
		// No output: only the inverter's own use is left to feed.
		served, intake = 0, s.OwnUseW
	}
	if sunW < intake {
		// Dark with too little sun for the inverter itself: the battery
		// feeds it, down to empty.
		discharge := math.Min(intake-sunW, b.MaxDischargeW)
		if hours > 0 {
			discharge = math.Min(discharge, math.Max(next.EnergyWh, 0)*oneWay/hours)
		}
		next.EnergyWh = math.Max(next.EnergyWh-discharge/oneWay*hours, 0)
		next.PVReportedW = sunW
		next.BatteryW = discharge
		return next
	}

	// Dark, or the sun covers the intake: what the intake leaves charges
	// the battery.
	charge := math.Min(sunW-intake, b.MaxChargeW)
	if hours > 0 {
		charge = math.Min(charge, math.Max(b.CapacityWh-next.EnergyWh, 0)/oneWay/hours)
	}
	charge = math.Max(charge, 0)
	next.EnergyWh = math.Min(next.EnergyWh+charge*oneWay*hours, b.CapacityWh)
	next.PVReportedW = intake + charge
	if charge > 0 {
		next.BatteryW = -charge
	}
	next.OutputW = served
	return next
}
