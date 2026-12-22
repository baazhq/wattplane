// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager

import (
	"context"
	"math"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
)

const (
	_defaultRunsPage = 20
	_maxRunsPage     = 100
	// _maxRunDays is the most site days one run may replay.
	_maxRunDays = 31
)

// CreateRun implements RunService.
func (s *Server) CreateRun(ctx context.Context, req *inventoryv1.CreateRunRequest) (*inventoryv1.CreateRunResponse, error) {
	run := req.GetRun()
	if err := validateRun(run); err != nil {
		return nil, err
	}
	stored, err := s.store.CreateRun(ctx, s.cfg.Now(), run)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.CreateRunResponse{Run: stored}, nil
}

// validateRun checks a run to store.
func validateRun(run *inventoryv1.Run) error {
	positive := func(v float64) bool { return v > 0 && !math.IsInf(v, 0) && !math.IsNaN(v) }
	site := run.GetSite()
	switch {
	case run == nil:
		return invalid("run: required")
	case run.GetTrace() == "":
		return invalid("run.trace: required")
	case !positive(run.GetSpeed()):
		return invalid("run.speed: must be above zero")
	case run.GetDays() < 1 || run.GetDays() > _maxRunDays:
		return invalid("run.days: must be from 1 to %d", _maxRunDays)
	}
	amount := func(v float64) bool { return v >= 0 && !math.IsInf(v, 0) }
	switch site.GetKind() {
	case "", SiteKindSolarBattery:
		switch {
		case !positive(site.GetRatedAcW()):
			return invalid("run.site.rated_ac_w: must be above zero")
		case !positive(site.GetPvPeakW()):
			return invalid("run.site.pv_peak_w: must be above zero")
		case !positive(site.GetBatteryCapacityWh()):
			return invalid("run.site.battery_capacity_wh: must be above zero")
		case !(site.GetBatteryReservePct() >= 0 && site.GetBatteryReservePct() <= 100):
			return invalid("run.site.battery_reserve_pct: must be from 0 to 100")
		case site.GetConnectionLimitW() != 0 || site.GetOtherLoadPeakW() != 0:
			return invalid("run.site: only a run on a grid connection has a connection limit and an other load")
		}
	case SiteKindGrid:
		// A grid site may have no connection limit stored: zero says so.
		switch {
		case !amount(site.GetConnectionLimitW()):
			return invalid("run.site.connection_limit_w: must be zero or more")
		case !amount(site.GetOtherLoadPeakW()):
			return invalid("run.site.other_load_peak_w: must be zero or more")
		case site.GetRatedAcW() != 0 || site.GetPvPeakW() != 0 || site.GetBatteryCapacityWh() != 0 || site.GetBatteryReservePct() != 0:
			return invalid("run.site: a run on a grid connection has no inverter, panels or battery")
		}
	default:
		return invalid("run.site.kind: must be %s or %s", SiteKindSolarBattery, SiteKindGrid)
	}
	// The place goes with the kind: only "Solar and battery" is a solar
	// site. None is the run of a site with no place stored.
	switch place := site.GetPlace(); place {
	case "":
	case SitePlaceSolarBattery:
		if site.GetKind() == SiteKindGrid {
			return invalid("run.site.place: %s is not a place on a grid connection", place)
		}
	case SitePlaceRack, SitePlaceRoom, SitePlaceVenue, SitePlaceShared:
		if site.GetKind() != SiteKindGrid {
			return invalid("run.site.place: %s is a place on a grid connection", place)
		}
	default:
		return invalid("run.site.place: must be one of %s, %s, %s, %s and %s",
			SitePlaceRack, SitePlaceRoom, SitePlaceVenue, SitePlaceShared, SitePlaceSolarBattery)
	}
	if f := run.GetFleet(); f != nil {
		switch {
		case f.GetGpus() < 0:
			return invalid("run.fleet.gpus: must not be negative")
		case !(f.GetBaseW() >= 0) || math.IsInf(f.GetBaseW(), 0):
			return invalid("run.fleet.base_w: must be zero or more")
		case !(f.GetGpuMinW() >= 0) || math.IsInf(f.GetGpuMinW(), 0):
			return invalid("run.fleet.gpu_min_w: must be zero or more")
		case !(f.GetGpuMaxW() >= f.GetGpuMinW()) || math.IsInf(f.GetGpuMaxW(), 0):
			return invalid("run.fleet.gpu_max_w: must be gpu_min_w or more")
		case !(f.GetReserveMarginPct() >= 0 && f.GetReserveMarginPct() <= 100):
			return invalid("run.fleet.reserve_margin_pct: must be from 0 to 100")
		}
	}
	if b := run.GetOutsideBudget(); b != nil {
		switch {
		case b.GetFromSeconds() < 0 || b.GetFromSeconds() >= 86400:
			return invalid("run.outside_budget.from_seconds: must be a time of day")
		case b.GetToSeconds() <= b.GetFromSeconds() || b.GetToSeconds() > 86400:
			return invalid("run.outside_budget.to_seconds: must be after from_seconds, and in the same day")
		case b.GetBudgetMw() < 0:
			return invalid("run.outside_budget.budget_mw: must not be below zero")
		}
	}
	for i, pct := range run.GetDayScalePct() {
		if !(pct >= 0 && pct <= 100) {
			return invalid("run.day_scale_pct[%d]: must be from 0 to 100", i)
		}
	}
	for _, changes := range [][]*inventoryv1.SettingChange{run.GetSettingsBefore(), run.GetSettingsDuring()} {
		seen := map[string]bool{}
		for _, c := range changes {
			if c.GetKey() == "" {
				return invalid("run: a setting has no key")
			}
			if seen[c.GetKey()] {
				return invalid("run: setting %s is given twice", c.GetKey())
			}
			seen[c.GetKey()] = true
		}
	}
	return nil
}

// UpdateRun implements RunService.
func (s *Server) UpdateRun(ctx context.Context, req *inventoryv1.UpdateRunRequest) (*inventoryv1.UpdateRunResponse, error) {
	if req.GetId() <= 0 {
		return nil, invalid("id: required")
	}
	if _, ok := inventoryv1.RunOutcome_name[int32(req.GetOutcome())]; !ok {
		return nil, invalid("outcome: unknown value %d", req.GetOutcome())
	}
	u := postgres.RunUpdate{
		Outcome: req.GetOutcome(), Failure: req.GetFailure(), Numbers: req.GetNumbers(),
		FullPower: req.GetFullPower(), BestFixed: req.GetBestFixed(),
	}
	for name, h := range map[string]*inventoryv1.RunHold{"full_power": req.GetFullPower(), "best_fixed": req.GetBestFixed()} {
		if h == nil {
			continue
		}
		for field, v := range map[string]float64{
			"limit_w": h.GetLimitW(), "hours": float64(h.GetHours()), "dark_seconds": h.GetDarkSeconds(),
			"gpu_energy_wh": h.GetGpuEnergyWh(), "lowest_charge_pct": h.GetLowestChargePct(),
		} {
			if !(v >= 0) || math.IsInf(v, 0) {
				return nil, invalid("%s.%s: must be zero or more", name, field)
			}
		}
	}
	if g := req.GetNumbers().GetGrid(); g != nil {
		for field, v := range map[string]float64{
			"limit_readings": float64(g.GetLimitReadings()), "over_limit_readings": float64(g.GetOverLimitReadings()),
			"longest_over_seconds": g.GetLongestOverSeconds(), "spare_energy_wh": g.GetSpareEnergyWh(),
			"compute_energy_wh": g.GetComputeEnergyWh(), "other_energy_wh": g.GetOtherEnergyWh(),
			"overshoots": float64(g.GetOvershoots()), "longest_over_wall_seconds": g.GetLongestOverWallSeconds(),
			"over_wall_seconds": g.GetOverWallSeconds(),
		} {
			if !(v >= 0) || math.IsInf(v, 0) {
				return nil, invalid("numbers.grid.%s: must be zero or more", field)
			}
		}
	}
	if u.Failure != "" && u.Outcome != inventoryv1.RunOutcome_RUN_OUTCOME_FAILED {
		return nil, invalid("failure: only a failed run has one")
	}
	for _, f := range []struct {
		name string
		ts   *timestamppb.Timestamp
		to   **time.Time
	}{
		{"first_site_time", req.GetFirstSiteTime(), &u.FirstSiteTime},
		{"last_site_time", req.GetLastSiteTime(), &u.LastSiteTime},
	} {
		if err := checkTime(f.name, f.ts); err != nil {
			return nil, err
		}
		if f.ts != nil {
			at := f.ts.AsTime()
			*f.to = &at
		}
	}
	if n := req.GetNumbers(); n != nil {
		if err := checkTime("numbers.lowest_charge_at", n.GetLowestChargeAt()); err != nil {
			return nil, err
		}
		for name, v := range map[string]float64{
			"readings": float64(n.GetReadings()), "dark_seconds": n.GetDarkSeconds(), "gpu_energy_wh": n.GetGpuEnergyWh(),
			"firm_energy_wh": n.GetFirmEnergyWh(), "flexible_energy_wh": n.GetFlexibleEnergyWh(),
			"lowest_charge_pct": n.GetLowestChargePct(), "budget_readings": float64(n.GetBudgetReadings()),
			"over_budget_readings": float64(n.GetOverBudgetReadings()),
		} {
			if !(v >= 0) || math.IsInf(v, 0) {
				return nil, invalid("numbers.%s: must be zero or more", name)
			}
		}
	}
	run, err := s.store.UpdateRun(ctx, s.cfg.Now(), req.GetId(), u)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.UpdateRunResponse{Run: run}, nil
}

// ListRuns implements RunService.
func (s *Server) ListRuns(ctx context.Context, req *inventoryv1.ListRunsRequest) (*inventoryv1.ListRunsResponse, error) {
	size := int(req.GetPageSize())
	switch {
	case size < 0:
		return nil, invalid("page_size: must not be negative")
	case size == 0:
		size = _defaultRunsPage
	case size > _maxRunsPage:
		size = _maxRunsPage
	}
	for _, o := range req.GetOutcomes() {
		if _, ok := inventoryv1.RunOutcome_name[int32(o)]; !ok || o == inventoryv1.RunOutcome_RUN_OUTCOME_UNSPECIFIED {
			return nil, invalid("outcomes: unknown value %d", o)
		}
	}
	runs, err := s.store.ListRuns(ctx, req.GetOutcomes(), req.GetSiteId(), size)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.ListRunsResponse{Runs: runs}, nil
}
