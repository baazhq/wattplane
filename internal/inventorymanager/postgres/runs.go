// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// The values of replay_runs.outcome, by the API's outcome.
var _outcomeNames = map[inventoryv1.RunOutcome]string{
	inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING:  "running",
	inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED: "finished",
	inventoryv1.RunOutcome_RUN_OUTCOME_STOPPED:  "stopped",
	inventoryv1.RunOutcome_RUN_OUTCOME_FAILED:   "failed",
}

// outcomeOf returns the API's outcome for a value of replay_runs.outcome.
func outcomeOf(name string) inventoryv1.RunOutcome {
	for outcome, n := range _outcomeNames {
		if n == name {
			return outcome
		}
	}
	return inventoryv1.RunOutcome_RUN_OUTCOME_UNSPECIFIED
}

// ErrRunGoing says a run could not be stored because another is going.
var ErrRunGoing = errors.New("a run is going")

// RunEndedError says a run could not be set going because it has ended.
type RunEndedError struct {
	ID int64
}

func (e *RunEndedError) Error() string {
	return fmt.Sprintf("run %d has ended", e.ID)
}

// _oneRunningIndex is the index that allows one going run.
const _oneRunningIndex = "replay_runs_one_running"

const _runColumns = `id, trace, title, speed, days, day_scale_pct, rated_ac_w, pv_peak_w,
	battery_capacity_wh, battery_reserve_pct, started_at, ended_at, first_site_time, last_site_time,
	outcome, failure, settings_before, settings_during, readings, dark_seconds, gpu_energy_wh,
	firm_energy_wh, flexible_energy_wh, lowest_charge_pct, lowest_charge_at, budget_readings,
	over_budget_readings, fleet_gpus, fleet_base_w, gpu_min_w, gpu_max_w, reserve_margin_pct,
	full_power, best_fixed, budget_from_s, budget_to_s, budget_mw, site_kind, connection_limit_w,
	other_load_peak_w, limit_readings, over_limit_readings, longest_over_seconds, spare_energy_wh,
	compute_energy_wh, other_energy_wh, site_place, site_id, overshoots, longest_over_wall_seconds,
	over_wall_seconds, gpu_mode, gpu_models`

func scanRun(row pgx.CollectableRow) (*inventoryv1.Run, error) {
	var (
		r                      = &inventoryv1.Run{Site: &inventoryv1.RunSite{}}
		startedAt              time.Time
		endedAt, first, last   *time.Time
		outcome                string
		before, during         []byte
		readings, budget, over *int64
		dark, energy, firm     *float64
		flexible, lowest       *float64
		lowestAt               *time.Time
		fleetGPUs              *int32
		baseW, minW, maxW      *float64
		marginPct              *float64
		fullPower, bestFixed   []byte
		budgetFrom, budgetTo   *int32
		budgetMW               *int64
		connectionLimit        *float64
		limitReadings, overLim *int64
		longestOver, spare     *float64
		compute, other         *float64
		siteID                 *int64
		overshoots             *int64
		longestWall, overWall  *float64
		gpuMode                *int16
		gpuModels              []byte
	)
	if err := row.Scan(&r.Id, &r.Trace, &r.Title, &r.Speed, &r.Days, &r.DayScalePct, &r.Site.RatedAcW,
		&r.Site.PvPeakW, &r.Site.BatteryCapacityWh, &r.Site.BatteryReservePct, &startedAt, &endedAt, &first,
		&last, &outcome, &r.Failure, &before, &during, &readings, &dark, &energy, &firm, &flexible,
		&lowest, &lowestAt, &budget, &over, &fleetGPUs, &baseW, &minW, &maxW, &marginPct, &fullPower,
		&bestFixed, &budgetFrom, &budgetTo, &budgetMW, &r.Site.Kind, &connectionLimit, &r.Site.OtherLoadPeakW,
		&limitReadings, &overLim, &longestOver, &spare, &compute, &other, &r.Site.Place, &siteID,
		&overshoots, &longestWall, &overWall, &gpuMode, &gpuModels); err != nil {
		return nil, err
	}
	r.SiteId = deref(siteID)
	r.Site.ConnectionLimitW = deref(connectionLimit)
	r.StartedAt = timestamppb.New(startedAt)
	r.EndedAt, r.FirstSiteTime, r.LastSiteTime = stamp(endedAt), stamp(first), stamp(last)
	r.Outcome = outcomeOf(outcome)
	var err error
	if r.SettingsBefore, err = changesOf(before); err != nil {
		return nil, err
	}
	if r.SettingsDuring, err = changesOf(during); err != nil {
		return nil, err
	}
	if readings != nil {
		r.Numbers = &inventoryv1.RunNumbers{
			Readings: *readings, DarkSeconds: deref(dark), GpuEnergyWh: deref(energy), FirmEnergyWh: deref(firm),
			FlexibleEnergyWh: deref(flexible), LowestChargePct: deref(lowest), LowestChargeAt: stamp(lowestAt),
			BudgetReadings: deref(budget), OverBudgetReadings: deref(over),
		}
		if limitReadings != nil {
			r.Numbers.Grid = &inventoryv1.RunGridNumbers{
				LimitReadings: *limitReadings, OverLimitReadings: deref(overLim), LongestOverSeconds: deref(longestOver),
				SpareEnergyWh: deref(spare), ComputeEnergyWh: deref(compute), OtherEnergyWh: deref(other),
				Overshoots: deref(overshoots), LongestOverWallSeconds: deref(longestWall), OverWallSeconds: deref(overWall),
			}
		}
	}
	if fleetGPUs != nil {
		r.Fleet = &inventoryv1.RunFleet{
			Gpus: *fleetGPUs, BaseW: deref(baseW), GpuMinW: deref(minW), GpuMaxW: deref(maxW),
			ReserveMarginPct: deref(marginPct), GpuMode: inventoryv1.RunGpuMode(deref(gpuMode)),
		}
		if r.Fleet.GpuModels, err = modelsOf(gpuModels); err != nil {
			return nil, err
		}
	}
	if r.FullPower, err = holdOf(fullPower); err != nil {
		return nil, err
	}
	if r.BestFixed, err = holdOf(bestFixed); err != nil {
		return nil, err
	}
	if budgetMW != nil {
		r.OutsideBudget = &inventoryv1.RunBudget{
			FromSeconds: deref(budgetFrom), ToSeconds: deref(budgetTo), BudgetMw: *budgetMW,
		}
	}
	return r, nil
}

// storedHold is a RunHold as replay_runs keeps it.
type storedHold struct {
	Found           bool    `json:"found"`
	Reason          string  `json:"reason,omitempty"`
	LimitW          float64 `json:"limit_w"`
	Hours           int32   `json:"hours"`
	DarkSeconds     float64 `json:"dark_seconds"`
	GPUEnergyWh     float64 `json:"gpu_energy_wh"`
	LowestChargePct float64 `json:"lowest_charge_pct"`
}

// holdOf reads a stored hold, nil for none.
func holdOf(raw []byte) (*inventoryv1.RunHold, error) {
	if raw == nil {
		return nil, nil
	}
	var h storedHold
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("stored hold of a run: %w", err)
	}
	return &inventoryv1.RunHold{
		Found: h.Found, Reason: h.Reason, LimitW: h.LimitW, Hours: h.Hours, DarkSeconds: h.DarkSeconds,
		GpuEnergyWh: h.GPUEnergyWh, LowestChargePct: h.LowestChargePct,
	}, nil
}

// holdJSON writes a hold as replay_runs keeps it, nil for none.
func holdJSON(h *inventoryv1.RunHold) ([]byte, error) {
	if h == nil {
		return nil, nil
	}
	return json.Marshal(storedHold{
		Found: h.GetFound(), Reason: h.GetReason(), LimitW: h.GetLimitW(), Hours: h.GetHours(),
		DarkSeconds: h.GetDarkSeconds(), GPUEnergyWh: h.GetGpuEnergyWh(), LowestChargePct: h.GetLowestChargePct(),
	})
}

// stamp is the timestamp of t, or nil for none.
func stamp(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

// storedModel is a RunGpuModel as replay_runs keeps it.
type storedModel struct {
	Model string `json:"model"`
	Count int32  `json:"count"`
}

// modelsOf reads the GPU models of a run, nil for none.
func modelsOf(raw []byte) ([]*inventoryv1.RunGpuModel, error) {
	if raw == nil {
		return nil, nil
	}
	var stored []storedModel
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, fmt.Errorf("stored GPU models of a run: %w", err)
	}
	out := make([]*inventoryv1.RunGpuModel, 0, len(stored))
	for _, m := range stored {
		out = append(out, &inventoryv1.RunGpuModel{Model: m.Model, Count: m.Count})
	}
	return out, nil
}

// modelsJSON writes the GPU models of a run, nil for none.
func modelsJSON(models []*inventoryv1.RunGpuModel) ([]byte, error) {
	if len(models) == 0 {
		return nil, nil
	}
	stored := make([]storedModel, 0, len(models))
	for _, m := range models {
		stored = append(stored, storedModel{Model: m.GetModel(), Count: m.GetCount()})
	}
	return json.Marshal(stored)
}

// changesOf reads settings stored as {"key": "value"}, ordered by key.
func changesOf(raw []byte) ([]*inventoryv1.SettingChange, error) {
	values := map[string]string{}
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("stored settings of a run: %w", err)
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]*inventoryv1.SettingChange, 0, len(keys))
	for _, key := range keys {
		out = append(out, &inventoryv1.SettingChange{Key: key, Value: values[key]})
	}
	return out, nil
}

// changesJSON writes settings as {"key": "value"}.
func changesJSON(changes []*inventoryv1.SettingChange) ([]byte, error) {
	values := make(map[string]string, len(changes))
	for _, c := range changes {
		values[c.GetKey()] = c.GetValue()
	}
	return json.Marshal(values)
}

// CreateRun stores run as going since now and returns it as stored. It
// returns ErrRunGoing while another run is going, and ErrLiveSite while
// the open site is a real one: a real site has no replays.
func (s *Store) CreateRun(ctx context.Context, now time.Time, run *inventoryv1.Run) (*inventoryv1.Run, error) {
	before, err := changesJSON(run.GetSettingsBefore())
	if err != nil {
		return nil, fmt.Errorf("create run: %w", err)
	}
	during, err := changesJSON(run.GetSettingsDuring())
	if err != nil {
		return nil, fmt.Errorf("create run: %w", err)
	}
	scales := run.GetDayScalePct()
	if scales == nil {
		scales = []float64{}
	}
	// A run stored without a fleet keeps the five columns NULL.
	var (
		fleetGPUs                    *int32
		baseW, minW, maxW, marginPct *float64
	)
	var (
		gpuMode   *int16
		gpuModels []byte
	)
	if f := run.GetFleet(); f != nil {
		fleetGPUs, baseW, minW, maxW, marginPct = &f.Gpus, &f.BaseW, &f.GpuMinW, &f.GpuMaxW, &f.ReserveMarginPct
		if m := int16(f.GetGpuMode()); m >= 1 && m <= 3 {
			gpuMode = &m
		}
		if gpuModels, err = modelsJSON(f.GetGpuModels()); err != nil {
			return nil, fmt.Errorf("create run: %w", err)
		}
	}
	// So does a run with no budget from outside its three.
	var (
		budgetFrom, budgetTo *int32
		budgetMW             *int64
	)
	if b := run.GetOutsideBudget(); b != nil {
		budgetFrom, budgetTo, budgetMW = &b.FromSeconds, &b.ToSeconds, &b.BudgetMw
	}
	// A run with no kind is on a solar site, and one with no connection
	// limit keeps NULL.
	kind := run.GetSite().GetKind()
	if kind == "" {
		kind = "solar_battery"
	}
	var connectionLimit *float64
	if w := run.GetSite().GetConnectionLimitW(); w > 0 {
		connectionLimit = &w
	}
	var stored *inventoryv1.Run
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		// The lock keeps a real site from being made between the look and
		// the run: making a site waits for it, and then finds the run.
		if _, err := tx.Exec(ctx, `LOCK TABLE settings IN SHARE MODE`); err != nil {
			return fmt.Errorf("lock the settings: %w", err)
		}
		var live bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE key = $1 AND value = $2)`,
			_keySiteSource, SourceLive).Scan(&live); err != nil {
			return fmt.Errorf("look for a real site: %w", err)
		}
		if live {
			return ErrLiveSite
		}
		rows, err := tx.Query(ctx, `
		INSERT INTO replay_runs (trace, title, speed, days, day_scale_pct, rated_ac_w, pv_peak_w,
			battery_capacity_wh, battery_reserve_pct, started_at, outcome, settings_before, settings_during,
			fleet_gpus, fleet_base_w, gpu_min_w, gpu_max_w, reserve_margin_pct,
			budget_from_s, budget_to_s, budget_mw, site_kind, connection_limit_w, other_load_peak_w, site_place,
			site_id, gpu_mode, gpu_models)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'running', $11, $12, $13, $14, $15, $16, $17,
			$18, $19, $20, $21, $22, $23, $24, (SELECT id FROM sites WHERE open), $25, $26)
		RETURNING `+_runColumns,
			run.GetTrace(), run.GetTitle(), run.GetSpeed(), run.GetDays(), scales, run.GetSite().GetRatedAcW(),
			run.GetSite().GetPvPeakW(), run.GetSite().GetBatteryCapacityWh(), run.GetSite().GetBatteryReservePct(),
			now, before, during, fleetGPUs, baseW, minW, maxW, marginPct, budgetFrom, budgetTo, budgetMW,
			kind, connectionLimit, run.GetSite().GetOtherLoadPeakW(), run.GetSite().GetPlace(), gpuMode, gpuModels)
		if err != nil {
			return fmt.Errorf("create run: %w", err)
		}
		stored, err = pgx.CollectExactlyOneRow(rows, scanRun)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == _oneRunningIndex {
			return ErrRunGoing
		}
		if err != nil {
			return fmt.Errorf("create run: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return stored, nil
}

// RunUpdate is what UpdateRun stores of a run. A nil or zero field leaves
// what is stored.
type RunUpdate struct {
	FirstSiteTime, LastSiteTime *time.Time
	Outcome                     inventoryv1.RunOutcome
	Failure                     string
	Numbers                     *inventoryv1.RunNumbers
	FullPower, BestFixed        *inventoryv1.RunHold
}

// UpdateRun stores u for the run id and returns the run. A run whose
// outcome becomes anything but running ends at now, once. It returns a
// *NotFoundError if there is no such run and a *RunEndedError if u would
// set an ended run going.
func (s *Store) UpdateRun(ctx context.Context, now time.Time, id int64, u RunUpdate) (*inventoryv1.Run, error) {
	fullPower, err := holdJSON(u.FullPower)
	if err != nil {
		return nil, fmt.Errorf("update run %d: %w", id, err)
	}
	bestFixed, err := holdJSON(u.BestFixed)
	if err != nil {
		return nil, fmt.Errorf("update run %d: %w", id, err)
	}
	var run *inventoryv1.Run
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+_runColumns+` FROM replay_runs WHERE id = $1 FOR UPDATE`, id)
		if err != nil {
			return fmt.Errorf("read run %d: %w", id, err)
		}
		run, err = pgx.CollectExactlyOneRow(rows, scanRun)
		if errors.Is(err, pgx.ErrNoRows) {
			return &NotFoundError{Kind: "run", Key: strconv.FormatInt(id, 10)}
		}
		if err != nil {
			return fmt.Errorf("read run %d: %w", id, err)
		}

		ended := run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING
		outcome := run.GetOutcome()
		if u.Outcome != inventoryv1.RunOutcome_RUN_OUTCOME_UNSPECIFIED {
			outcome = u.Outcome
		}
		if ended && outcome == inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING {
			return &RunEndedError{ID: id}
		}
		var endedAt *time.Time
		switch {
		case ended:
			at := run.GetEndedAt().AsTime()
			endedAt = &at
		case outcome != inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING:
			endedAt = &now
		}
		failure := run.GetFailure()
		if u.Outcome != inventoryv1.RunOutcome_RUN_OUTCOME_UNSPECIFIED {
			failure = u.Failure
		}

		n := u.Numbers
		g := n.GetGrid()
		var lowestAt *time.Time
		if n.GetLowestChargeAt() != nil {
			at := n.GetLowestChargeAt().AsTime()
			lowestAt = &at
		}
		rows, err = tx.Query(ctx, `
			UPDATE replay_runs SET
				first_site_time = coalesce($2, first_site_time),
				last_site_time = coalesce($3, last_site_time),
				outcome = $4, ended_at = $5, failure = $6,
				readings = CASE WHEN $7 THEN $8 ELSE readings END,
				dark_seconds = CASE WHEN $7 THEN $9 ELSE dark_seconds END,
				gpu_energy_wh = CASE WHEN $7 THEN $10 ELSE gpu_energy_wh END,
				firm_energy_wh = CASE WHEN $7 THEN $11 ELSE firm_energy_wh END,
				flexible_energy_wh = CASE WHEN $7 THEN $12 ELSE flexible_energy_wh END,
				lowest_charge_pct = CASE WHEN $7 THEN $13 ELSE lowest_charge_pct END,
				lowest_charge_at = CASE WHEN $7 THEN $14 ELSE lowest_charge_at END,
				budget_readings = CASE WHEN $7 THEN $15 ELSE budget_readings END,
				over_budget_readings = CASE WHEN $7 THEN $16 ELSE over_budget_readings END,
				full_power = coalesce($17, full_power),
				best_fixed = coalesce($18, best_fixed),
				limit_readings = CASE WHEN $19 THEN $20 ELSE limit_readings END,
				over_limit_readings = CASE WHEN $19 THEN $21 ELSE over_limit_readings END,
				longest_over_seconds = CASE WHEN $19 THEN $22 ELSE longest_over_seconds END,
				spare_energy_wh = CASE WHEN $19 THEN $23 ELSE spare_energy_wh END,
				compute_energy_wh = CASE WHEN $19 THEN $24 ELSE compute_energy_wh END,
				other_energy_wh = CASE WHEN $19 THEN $25 ELSE other_energy_wh END,
				overshoots = CASE WHEN $19 THEN $26 ELSE overshoots END,
				longest_over_wall_seconds = CASE WHEN $19 THEN $27 ELSE longest_over_wall_seconds END,
				over_wall_seconds = CASE WHEN $19 THEN $28 ELSE over_wall_seconds END
			WHERE id = $1
			RETURNING `+_runColumns,
			id, u.FirstSiteTime, u.LastSiteTime, _outcomeNames[outcome], endedAt, failure,
			n != nil, n.GetReadings(), n.GetDarkSeconds(), n.GetGpuEnergyWh(), n.GetFirmEnergyWh(),
			n.GetFlexibleEnergyWh(), n.GetLowestChargePct(), lowestAt, n.GetBudgetReadings(),
			n.GetOverBudgetReadings(), fullPower, bestFixed,
			g != nil, g.GetLimitReadings(), g.GetOverLimitReadings(), g.GetLongestOverSeconds(),
			g.GetSpareEnergyWh(), g.GetComputeEnergyWh(), g.GetOtherEnergyWh(),
			g.GetOvershoots(), g.GetLongestOverWallSeconds(), g.GetOverWallSeconds())
		if err != nil {
			return fmt.Errorf("update run %d: %w", id, err)
		}
		if run, err = pgx.CollectExactlyOneRow(rows, scanRun); err != nil {
			return fmt.Errorf("update run %d: %w", id, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return run, nil
}

// ListRuns returns up to limit runs, newest first. With outcomes, only
// runs that stand like one of them. With a siteID other than zero, only
// the runs of that site.
func (s *Store) ListRuns(ctx context.Context, outcomes []inventoryv1.RunOutcome, siteID int64, limit int) ([]*inventoryv1.Run, error) {
	var cond conditions
	if siteID != 0 {
		cond.add("site_id = ?", siteID)
	}
	if len(outcomes) > 0 {
		names := make([]string, 0, len(outcomes))
		for _, o := range outcomes {
			names = append(names, _outcomeNames[o])
		}
		cond.add("outcome = ANY(?)", names)
	}
	cond.args = append(cond.args, limit)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT %s FROM replay_runs %s
		ORDER BY started_at DESC, id DESC LIMIT $%d`,
		_runColumns, cond.where(), len(cond.args)), cond.args...)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	runs, err := pgx.CollectRows(rows, scanRun)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	return runs, nil
}
