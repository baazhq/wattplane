// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// Cursor is a position in a newest-first list: the time and id of the last
// row of a page. The next page holds the rows strictly older than it.
type Cursor struct {
	At time.Time
	ID int64
}

// Page selects one page of a newest-first list.
type Page struct {
	// Start, if set, keeps only rows at or after it.
	Start *time.Time
	// End, if set, keeps only rows before it.
	End *time.Time
	// After, if set, keeps only rows older than the cursor.
	After *Cursor
	// Limit is the most rows to return. It must be positive.
	Limit int
}

// conditions builds a WHERE clause one test at a time, numbering the
// arguments as it goes.
type conditions struct {
	tests []string
	args  []any
}

// add appends a test. Each "?" in it is replaced by the next argument's
// placeholder.
func (c *conditions) add(test string, args ...any) {
	for _, a := range args {
		c.args = append(c.args, a)
		test = strings.Replace(test, "?", fmt.Sprintf("$%d", len(c.args)), 1)
	}
	c.tests = append(c.tests, test)
}

// addPage appends the time range and cursor tests of a page on the given
// time column.
func (c *conditions) addPage(column string, p Page) {
	if p.Start != nil {
		c.add(column+" >= ?", *p.Start)
	}
	if p.End != nil {
		c.add(column+" < ?", *p.End)
	}
	if p.After != nil {
		c.add("("+column+", id) < (?, ?)", p.After.At, p.After.ID)
	}
}

// where returns the clause, or nothing if there are no tests.
func (c *conditions) where() string {
	if len(c.tests) == 0 {
		return ""
	}
	return "WHERE " + strings.Join(c.tests, " AND ")
}

// ListSupplyReadings returns one page of supply readings, newest first, with
// each reading's inverters unless omitInverters is set.
func (s *Store) ListSupplyReadings(ctx context.Context, page Page, omitInverters bool) ([]*inventoryv1.SupplyReading, error) {
	var cond conditions
	cond.add("site_id = ?", SiteOf(ctx))
	cond.addPage("read_at", page)
	cond.args = append(cond.args, page.Limit)

	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, read_at, error, available_now_mw, pv_mw, battery_mw, load_mw, rated_ac_mw,
			max_discharge_mw, min_soc_pct, max_reserve_pct,
			site_time, usable_wh, battery_share_mw, budget_mw, budget_rule, recorded_at, night_need_wh,
			outside_budget_id, outside_budget_mw, other_load_mw, connection_limit_mw
		FROM supply_readings %s
		ORDER BY read_at DESC, id DESC LIMIT $%d`, cond.where(), len(cond.args)), cond.args...)
	if err != nil {
		return nil, fmt.Errorf("list supply readings: %w", err)
	}
	readings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*inventoryv1.SupplyReading, error) {
		var (
			r                        = &inventoryv1.SupplyReading{}
			readAt                   time.Time
			readErr                  *string
			avail, pv, battery, load *int64
			rated, maxDischarge      *int64
			minSoc, maxReserve       *float64
			siteTime                 *time.Time
			rule                     *string
			recordedAt               time.Time
		)
		if err := row.Scan(&r.Id, &readAt, &readErr, &avail, &pv, &battery, &load, &rated,
			&maxDischarge, &minSoc, &maxReserve,
			&siteTime, &r.UsableWh, &r.BatteryShareMw, &r.BudgetMw, &rule, &recordedAt, &r.NightNeedWh,
			&r.OutsideBudgetId, &r.OutsideBudgetMw, &r.OtherLoadMw, &r.ConnectionLimitMw); err != nil {
			return nil, err
		}
		r.RecordedAt = timestamppb.New(recordedAt)
		if siteTime != nil {
			r.SiteTime = timestamppb.New(*siteTime)
		}
		r.BudgetRule = deref(rule)
		r.ReadAt = timestamppb.New(readAt)
		r.Error = deref(readErr)
		r.AvailableNowMw = deref(avail)
		r.PvMw = deref(pv)
		r.BatteryMw = deref(battery)
		r.LoadMw = deref(load)
		r.RatedAcMw = deref(rated)
		r.MaxDischargeMw = deref(maxDischarge)
		r.MinSocPct = deref(minSoc)
		r.MaxReservePct = deref(maxReserve)
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list supply readings: %w", err)
	}
	if omitInverters || len(readings) == 0 {
		return readings, nil
	}

	byID := make(map[int64]*inventoryv1.SupplyReading, len(readings))
	ids := make([]int64, 0, len(readings))
	for _, r := range readings {
		byID[r.GetId()] = r
		ids = append(ids, r.GetId())
	}
	invRows, err := s.pool.Query(ctx, `
		SELECT supply_reading_id, inverter, read_at, battery_state, pv_mw, battery_mw, load_mw,
			soc_pct, reserve_pct, rated_ac_mw, capacity_wh, max_charge_mw, max_discharge_mw, site_time
		FROM inverter_readings
		WHERE supply_reading_id = ANY($1)
		ORDER BY supply_reading_id, position`, ids)
	if err != nil {
		return nil, fmt.Errorf("list inverter readings: %w", err)
	}
	defer invRows.Close()
	for invRows.Next() {
		var (
			inv       = &inventoryv1.InverterReading{}
			readingID int64
			readAt    time.Time
			state     int16
			siteTime  *time.Time
		)
		if err := invRows.Scan(&readingID, &inv.Inverter, &readAt, &state, &inv.PvMw, &inv.BatteryMw,
			&inv.LoadMw, &inv.SocPct, &inv.ReservePct, &inv.RatedAcMw, &inv.CapacityWh,
			&inv.MaxChargeMw, &inv.MaxDischargeMw, &siteTime); err != nil {
			return nil, fmt.Errorf("list inverter readings: %w", err)
		}
		if siteTime != nil {
			inv.SiteTime = timestamppb.New(*siteTime)
		}
		inv.ReadAt = timestamppb.New(readAt)
		inv.BatteryState = inventoryv1.BatteryState(state)
		// A reading deleted between the two queries has no entry; its
		// inverters went with it.
		if r, ok := byID[readingID]; ok {
			r.Inverters = append(r.Inverters, inv)
		}
	}
	if err := invRows.Err(); err != nil {
		return nil, fmt.Errorf("list inverter readings: %w", err)
	}
	return readings, nil
}

// DecisionFilter narrows ListDecisions. An empty field matches everything.
type DecisionFilter struct {
	Cluster  string
	NodeName string
	GPUUUID  string
}

// ListDecisions returns one page of decisions, newest first.
func (s *Store) ListDecisions(ctx context.Context, page Page, filter DecisionFilter) ([]*inventoryv1.Decision, error) {
	var cond conditions
	cond.add("site_id = ?", SiteOf(ctx))
	if filter.Cluster != "" {
		cond.add("cluster = ?", filter.Cluster)
	}
	if filter.NodeName != "" {
		cond.add("node_name = ?", filter.NodeName)
	}
	if filter.GPUUUID != "" {
		cond.add("gpu_uuid = ?", filter.GPUUUID)
	}
	cond.addPage("decided_at", page)
	cond.args = append(cond.args, page.Limit)

	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, decided_at, cluster, node_name, gpu_uuid, old_limit_mw, new_limit_mw, reason,
			available_site_mw, stale, supply_reading_id, workload_class
		FROM decisions %s
		ORDER BY decided_at DESC, id DESC LIMIT $%d`, cond.where(), len(cond.args)), cond.args...)
	if err != nil {
		return nil, fmt.Errorf("list decisions: %w", err)
	}
	decisions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*inventoryv1.Decision, error) {
		var (
			d         = &inventoryv1.Decision{}
			decidedAt time.Time
			readingID *int64
			class     *int16
		)
		if err := row.Scan(&d.Id, &decidedAt, &d.Cluster, &d.NodeName, &d.GpuUuid, &d.OldLimitMw,
			&d.NewLimitMw, &d.Reason, &d.AvailableSiteMw, &d.Stale, &readingID, &class); err != nil {
			return nil, err
		}
		d.WorkloadClass = inventoryv1.WorkloadClass(deref(class))
		d.DecidedAt = timestamppb.New(decidedAt)
		d.SupplyReadingId = deref(readingID)
		return d, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list decisions: %w", err)
	}
	return decisions, nil
}

// SampleFilter narrows ListSamples and ListNodePower. An empty field matches
// everything. ListNodePower takes no notice of GPUUUID.
type SampleFilter struct {
	Cluster  string
	NodeName string
	GPUUUID  string
}

// ListSamples returns one page of the history of GPU samples, newest first
// by the time each was stored.
func (s *Store) ListSamples(ctx context.Context, page Page, filter SampleFilter) ([]*inventoryv1.GpuSampleRecord, error) {
	var cond conditions
	cond.add("site_id = ?", SiteOf(ctx))
	if filter.Cluster != "" {
		cond.add("cluster = ?", filter.Cluster)
	}
	if filter.NodeName != "" {
		cond.add("node_name = ?", filter.NodeName)
	}
	if filter.GPUUUID != "" {
		cond.add("gpu_uuid = ?", filter.GPUUUID)
	}
	cond.addPage("recorded_at", page)
	cond.args = append(cond.args, page.Limit)

	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, cluster, node_name, gpu_uuid, sampled_at, recorded_at, power_draw_mw,
			enforced_limit_mw, desired_limit_mw, gpu_temp_c, utilization_pct, energy_mj::text,
			workload_class, pod_namespace, pod_name
		FROM (
			SELECT gs.*, n.cluster, n.name AS node_name
			FROM gpu_samples gs JOIN nodes n ON n.id = gs.node_id
		) AS samples %s
		ORDER BY recorded_at DESC, id DESC LIMIT $%d`, cond.where(), len(cond.args)), cond.args...)
	if err != nil {
		return nil, fmt.Errorf("list samples: %w", err)
	}
	samples, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*inventoryv1.GpuSampleRecord, error) {
		var (
			r           = &inventoryv1.GpuSampleRecord{}
			sampledAt   time.Time
			recordedAt  time.Time
			desired     *int64
			temp        *int32
			utilization *float64
			energy      *string
			class       *int16
			namespace   *string
			pod         *string
		)
		if err := row.Scan(&r.Id, &r.Cluster, &r.NodeName, &r.GpuUuid, &sampledAt, &recordedAt,
			&r.PowerDrawMw, &r.EnforcedLimitMw, &desired, &temp, &utilization, &energy, &class,
			&namespace, &pod); err != nil {
			return nil, err
		}
		r.SampledAt = timestamppb.New(sampledAt)
		r.RecordedAt = timestamppb.New(recordedAt)
		r.DesiredLimitMw = deref(desired)
		r.GpuTempC = deref(temp)
		r.UtilizationPct = deref(utilization)
		r.WorkloadClass = inventoryv1.WorkloadClass(deref(class))
		r.PodNamespace = deref(namespace)
		r.PodName = deref(pod)
		if energy != nil {
			var err error
			if r.EnergyMj, err = strconv.ParseUint(*energy, 10, 64); err != nil {
				return nil, fmt.Errorf("energy counter of sample %d: %w", r.GetId(), err)
			}
		}
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list samples: %w", err)
	}
	return samples, nil
}

// ListNodePower returns one page of the history of node power readings,
// newest first by the time each was stored.
func (s *Store) ListNodePower(ctx context.Context, page Page, filter SampleFilter) ([]*inventoryv1.NodePowerRecord, error) {
	var cond conditions
	cond.add("site_id = ?", SiteOf(ctx))
	if filter.Cluster != "" {
		cond.add("cluster = ?", filter.Cluster)
	}
	if filter.NodeName != "" {
		cond.add("node_name = ?", filter.NodeName)
	}
	cond.addPage("recorded_at", page)
	cond.args = append(cond.args, page.Limit)

	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, cluster, node_name, read_at, recorded_at, base_power_mw, total_power_mw, source
		FROM (
			SELECT ps.*, n.cluster, n.name AS node_name
			FROM node_power_samples ps JOIN nodes n ON n.id = ps.node_id
		) AS readings %s
		ORDER BY recorded_at DESC, id DESC LIMIT $%d`, cond.where(), len(cond.args)), cond.args...)
	if err != nil {
		return nil, fmt.Errorf("list node power: %w", err)
	}
	readings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*inventoryv1.NodePowerRecord, error) {
		var (
			r          = &inventoryv1.NodePowerRecord{}
			readAt     time.Time
			recordedAt time.Time
			source     int16
		)
		if err := row.Scan(&r.Id, &r.Cluster, &r.NodeName, &readAt, &recordedAt,
			&r.BasePowerMw, &r.TotalPowerMw, &source); err != nil {
			return nil, err
		}
		r.ReadAt = timestamppb.New(readAt)
		r.RecordedAt = timestamppb.New(recordedAt)
		r.Source = inventoryv1.BasePowerSource(source)
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list node power: %w", err)
	}
	return readings, nil
}
