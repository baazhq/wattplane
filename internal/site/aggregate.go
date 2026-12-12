package site

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// Supply is the aggregated site-level power state across 1..n inverters,
// expressed in milliwatts (mW) for decision math alongside SoC/reserve percentages.
type Supply struct {
	AvailableNowMW int64   `json:"available_now_mw"`
	PVMW           int64   `json:"pv_mw"`
	BatteryMW      int64   `json:"battery_mw"`
	LoadMW         int64   `json:"load_mw"`
	RatedACMW      int64   `json:"rated_ac_mw"`
	MaxDischargeMW int64   `json:"max_discharge_mw"`
	MinSoCPct      float64 `json:"min_soc_pct"`
	MaxReservePct  float64 `json:"max_reserve_pct"`
	// SiteTime is the time at the site when the supply was read: the
	// SiteTime of the first inverter that gave one. Zero if none did.
	SiteTime  time.Time `json:"site_time,omitzero"`
	Inverters []Reading `json:"inverters"`
}

// AggregateReadings combines readings from 1..n inverters into a single Supply.
// AvailableNowMW is the sum of each inverter's AvailableNowW() converted to milliwatts.
func AggregateReadings(readings []Reading) (Supply, error) {
	if len(readings) == 0 {
		return Supply{}, errors.New("site: at least one inverter reading is required")
	}

	s := Supply{
		MinSoCPct: readings[0].SoCPct,
		Inverters: append([]Reading(nil), readings...),
	}
	for _, r := range readings {
		s.AvailableNowMW += wattsToMW(r.AvailableNowW())
		s.PVMW += wattsToMW(r.PVW)
		s.BatteryMW += wattsToMW(r.BatteryW)
		s.LoadMW += wattsToMW(r.LoadW)
		s.RatedACMW += wattsToMW(r.RatedACW)
		s.MaxDischargeMW += wattsToMW(r.MaxDischargeW)
		if r.SoCPct < s.MinSoCPct {
			s.MinSoCPct = r.SoCPct
		}
		if r.ReservePct > s.MaxReservePct {
			s.MaxReservePct = r.ReservePct
		}
		if s.SiteTime.IsZero() {
			s.SiteTime = r.SiteTime
		}
	}
	return s, nil
}

// MultiReader reads from 1..n site.Readers and aggregates them into a single Supply.
type MultiReader struct {
	readers []Reader
}

// NewMultiReader wraps one or more site.Readers.
func NewMultiReader(readers ...Reader) (*MultiReader, error) {
	if len(readers) == 0 {
		return nil, errors.New("site: at least one Reader is required")
	}
	for i, r := range readers {
		if r == nil {
			return nil, fmt.Errorf("site: reader %d is nil", i)
		}
	}
	cp := make([]Reader, len(readers))
	copy(cp, readers)
	return &MultiReader{readers: cp}, nil
}

// ReadAll polls every configured inverter and returns their aggregated Supply.
func (m *MultiReader) ReadAll(ctx context.Context) (Supply, error) {
	readings := make([]Reading, len(m.readers))
	for i, r := range m.readers {
		rd, err := r.Read(ctx)
		if err != nil {
			return Supply{}, fmt.Errorf("inverter %d: %w", i, err)
		}
		readings[i] = rd
	}
	return AggregateReadings(readings)
}

func wattsToMW(w float64) int64 {
	if math.IsNaN(w) || math.IsInf(w, 0) {
		return 0
	}
	return int64(math.Round(w * 1000.0))
}
