package postgres

import (
	"context"
	"fmt"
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
	cond.addPage("read_at", page)
	cond.args = append(cond.args, page.Limit)

	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, read_at, error, available_now_mw, pv_mw, battery_mw, load_mw, rated_ac_mw,
			max_discharge_mw, min_soc_pct, max_reserve_pct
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
		)
		if err := row.Scan(&r.Id, &readAt, &readErr, &avail, &pv, &battery, &load, &rated,
			&maxDischarge, &minSoc, &maxReserve); err != nil {
			return nil, err
		}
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
			soc_pct, reserve_pct, rated_ac_mw, capacity_wh, max_charge_mw, max_discharge_mw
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
		)
		if err := invRows.Scan(&readingID, &inv.Inverter, &readAt, &state, &inv.PvMw, &inv.BatteryMw,
			&inv.LoadMw, &inv.SocPct, &inv.ReservePct, &inv.RatedAcMw, &inv.CapacityWh,
			&inv.MaxChargeMw, &inv.MaxDischargeMw); err != nil {
			return nil, fmt.Errorf("list inverter readings: %w", err)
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
			available_site_mw, stale, supply_reading_id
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
		)
		if err := row.Scan(&d.Id, &decidedAt, &d.Cluster, &d.NodeName, &d.GpuUuid, &d.OldLimitMw,
			&d.NewLimitMw, &d.Reason, &d.AvailableSiteMw, &d.Stale, &readingID); err != nil {
			return nil, err
		}
		d.DecidedAt = timestamppb.New(decidedAt)
		d.SupplyReadingId = deref(readingID)
		return d, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list decisions: %w", err)
	}
	return decisions, nil
}
