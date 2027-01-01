// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package site defines the canonical off-grid energy reading and driver interface.
package site

import (
	"context"
	"math"
	"time"
)

// BatteryState says what the battery is doing.
type BatteryState int

// Battery states. The zero value means the inverter did not report one.
const (
	BatteryOff BatteryState = iota + 1
	BatteryEmpty
	BatteryDischarging
	BatteryCharging
	BatteryFull
	BatteryHolding
	BatteryTesting
)

// String returns the state's lower-case name.
func (s BatteryState) String() string {
	switch s {
	case BatteryOff:
		return "off"
	case BatteryEmpty:
		return "empty"
	case BatteryDischarging:
		return "discharging"
	case BatteryCharging:
		return "charging"
	case BatteryFull:
		return "full"
	case BatteryHolding:
		return "holding"
	case BatteryTesting:
		return "testing"
	default:
		return "unknown"
	}
}

// Reader reads a site's current power and battery state.
type Reader interface {
	Read(ctx context.Context) (Reading, error)
}

// Reading is one snapshot of a site's power source: an inverter's power and
// battery state at a solar and battery site, or a meter's power at a site
// on a grid connection. BatteryW is positive when discharging and negative
// when charging.
type Reading struct {
	// Name is what the reading is of, where the reader knows a name that
	// is not a device's address: "evcc" for a site read through evcc.
	// Empty for a device that is named by its address.
	Name string `json:"name,omitempty"`
	// Time is when the reading was taken. Zero if the reader did not stamp it.
	Time time.Time `json:"time"`
	// SiteTime is the time on the inverter's own clock when the reading
	// was taken: the time of day at the site. Zero if the inverter gave no
	// time. When a day is replayed faster than real time, this clock moves
	// through the day while Time stays on real time.
	SiteTime      time.Time    `json:"site_time,omitzero"`
	BatteryState  BatteryState `json:"battery_state"`
	PVW           float64      `json:"pv_w"`
	BatteryW      float64      `json:"battery_w"`
	LoadW         float64      `json:"load_w"`
	SoCPct        float64      `json:"soc_pct"`
	ReservePct    float64      `json:"reserve_pct"`
	RatedACW      float64      `json:"rated_ac_w"`
	CapacityWh    float64      `json:"capacity_wh"`
	MaxChargeW    float64      `json:"max_charge_w"`
	MaxDischargeW float64      `json:"max_discharge_w"`

	// Meter is true for the reading of a meter at a site on a grid
	// connection. The solar and battery fields above are then zero.
	Meter bool `json:"meter,omitempty"`
	// OtherLoadW is, for a meter reading, what the meter measures: the
	// load that shares the connection with compute. The meter does not
	// see compute.
	OtherLoadW float64 `json:"other_load_w,omitempty"`
	// ConnectionLimitW is, for a meter reading, the connection's ceiling:
	// the most compute and the other load may draw together. A meter does
	// not know it: it is a setting of the site, put on the reading by
	// whoever holds the settings. Zero means none is known.
	ConnectionLimitW float64 `json:"connection_limit_w,omitempty"`
}

// MarshalText writes the state's name, so JSON shows "discharging" not 3.
func (s BatteryState) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

// UsableWhAboveReserve returns the battery energy currently stored above ReservePct.
func (r Reading) UsableWhAboveReserve() float64 {
	pct := r.SoCPct - r.ReservePct
	if pct <= 0 {
		return 0
	}
	return (pct / 100.0) * r.CapacityWh
}

// AvailableNowW returns the maximum AC power available right now. For an
// inverter that is the sun plus what the battery can give, capped by
// RatedACW. For a meter it is the connection's ceiling less the other load,
// never below zero, and zero while no ceiling is known. An other load
// below zero, power fed into the connection, counts as none: the ceiling
// is never raised.
func (r Reading) AvailableNowW() float64 {
	if r.Meter {
		if r.ConnectionLimitW <= 0 {
			return 0
		}
		return math.Max(r.ConnectionLimitW-math.Max(r.OtherLoadW, 0), 0)
	}
	discharge := 0.0
	if r.SoCPct > r.ReservePct {
		discharge = r.MaxDischargeW
	}
	return math.Min(r.RatedACW, r.PVW+discharge)
}

// HoursAtThisLoad returns how many hours the battery can sustain the current
// discharge rate before hitting ReservePct, or false if not discharging.
func (r Reading) HoursAtThisLoad() (float64, bool) {
	if r.BatteryW <= 0 {
		return 0, false
	}
	return r.UsableWhAboveReserve() / r.BatteryW, true
}
