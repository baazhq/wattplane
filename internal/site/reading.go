// Package site defines the canonical off-grid energy reading and driver interface.
package site

import (
	"context"
	"math"
)

// Reader reads a site's current power and battery state.
type Reader interface {
	Read(ctx context.Context) (Reading, error)
}

// Reading is one snapshot of an off-grid site's power and battery state.
// BatteryW is positive when discharging and negative when charging.
type Reading struct {
	PVW           float64 `json:"pv_w"`
	BatteryW      float64 `json:"battery_w"`
	LoadW         float64 `json:"load_w"`
	SoCPct        float64 `json:"soc_pct"`
	ReservePct    float64 `json:"reserve_pct"`
	RatedACW      float64 `json:"rated_ac_w"`
	CapacityWh    float64 `json:"capacity_wh"`
	MaxChargeW    float64 `json:"max_charge_w"`
	MaxDischargeW float64 `json:"max_discharge_w"`
}

// UsableWhAboveReserve returns the battery energy currently stored above ReservePct.
func (r Reading) UsableWhAboveReserve() float64 {
	pct := r.SoCPct - r.ReservePct
	if pct <= 0 {
		return 0
	}
	return (pct / 100.0) * r.CapacityWh
}

// AvailableNowW returns the maximum AC power available right now, capped by RatedACW.
func (r Reading) AvailableNowW() float64 {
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
