// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package postgres is the inventory manager's database layer: the SQL behind
// each API method, and the schema migrations.
//
// Methods take and return the API's protobuf messages, so there is one set
// of types between the wire and the tables. Every method that stamps a row
// with the current time takes it as an argument: the inventory manager's
// clock is the only one used, never the database's.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// _foreignKeyViolation is the SQLSTATE Postgres returns when a row points at
// a row that does not exist.
const _foreignKeyViolation = "23503"

// NotFoundError says a request named a row that is not in the database.
type NotFoundError struct {
	// Kind is what was looked for, such as "gpu".
	Kind string
	// Key is the identifier that matched nothing.
	Key string
}

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("%s %q not found", e.Kind, e.Key)
}

// Store reads and writes the inventory database.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects to the database at url and checks that it answers.
func Open(ctx context.Context, url string) (*Store, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close releases every connection.
func (s *Store) Close() {
	s.pool.Close()
}

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

// inTx runs fn in a transaction, committing if it returns nil.
func (s *Store) inTx(ctx context.Context, fn func(pgx.Tx) error) (err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()

	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// HeldError says a registration was refused because one of its GPUs is on
// a server that still reports to another site.
type HeldError struct {
	// UUID is one GPU of the registration that the other site holds.
	UUID string
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("GPU %s is on a server that still reports to another site: remove the node agent there first", e.UUID)
}

// RegisterNode stores a node and its GPUs at the site of ctx, replacing
// the node's earlier registration there. A GPU the node had before and no
// longer lists is marked removed; a GPU that returns, or arrives from
// another node of the site, keeps its row.
//
// A GPU that is on a server of another site makes the registration fail
// with a *HeldError: see RegisterNodeFrom, which a caller that knows each
// site's stale window uses.
func (s *Store) RegisterNode(ctx context.Context, now time.Time, node *inventoryv1.NodeInfo, gpus []*inventoryv1.GpuInfo) error {
	return s.RegisterNodeFrom(ctx, now, node, gpus, nil)
}

// RegisterNodeFrom is RegisterNode for a server that may have moved from
// another site. staleAfter says, for a site, how long after its last
// report a server of that site counts as stale; nil means no server ever
// does.
//
// A GPU of the registration that is on a server of another site is held
// by that site for as long as the site has heard from that server within
// its stale window: the registration then fails with a *HeldError and
// changes nothing. Once the other site has not heard from the server for
// that long, the registration goes through, and in the same transaction
// the server and all its GPUs leave the other site: the server's row is
// marked as left, the wanted limit of each GPU is cleared, and the other
// site's pending recommendations for them are closed. The other site
// keeps its past samples, limits and reasons. The simulated side counts
// as a site here.
func (s *Store) RegisterNodeFrom(ctx context.Context, now time.Time, node *inventoryv1.NodeInfo, gpus []*inventoryv1.GpuInfo, staleAfter func(siteID int64) time.Duration) error {
	site := SiteOf(ctx)
	labels := node.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}

	// A registration carries a BMC reading only if the agent has one.
	var (
		totalPower *int64
		readAt     *time.Time
	)
	if node.GetBasePowerReadAt() != nil {
		mw, at := node.GetTotalPowerMw(), node.GetBasePowerReadAt().AsTime()
		totalPower, readAt = &mw, &at
	}

	uuids := make([]string, 0, len(gpus))
	for _, g := range gpus {
		uuids = append(uuids, g.GetUuid())
	}

	return s.inTx(ctx, func(tx pgx.Tx) error {
		if err := leaveOtherSites(ctx, tx, site, now, uuids, staleAfter); err != nil {
			return err
		}

		var nodeID int64
		err := tx.QueryRow(ctx, `
			INSERT INTO nodes (cluster, name, labels, kernel_version, driver_version, agent_version,
				base_power_mw, registered_at, last_seen_at, limit_mode,
				base_power_source, total_power_mw, base_power_read_at,
				simulated_power, can_set_limits, test_switch, site_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8, $9, $10, $11, $12, $13, $14, $15, $16)
			ON CONFLICT (site_id, cluster, name) WHERE left_at IS NULL DO UPDATE SET
				labels         = EXCLUDED.labels,
				kernel_version = EXCLUDED.kernel_version,
				driver_version = EXCLUDED.driver_version,
				agent_version  = EXCLUDED.agent_version,
				base_power_mw  = EXCLUDED.base_power_mw,
				registered_at  = EXCLUDED.registered_at,
				last_seen_at   = EXCLUDED.last_seen_at,
				limit_mode     = EXCLUDED.limit_mode,
				base_power_source  = EXCLUDED.base_power_source,
				total_power_mw     = EXCLUDED.total_power_mw,
				base_power_read_at = EXCLUDED.base_power_read_at,
				simulated_power    = EXCLUDED.simulated_power,
				can_set_limits     = EXCLUDED.can_set_limits,
				test_switch        = EXCLUDED.test_switch
			RETURNING id`,
			node.GetCluster(), node.GetName(), labels, node.GetKernelVersion(), node.GetDriverVersion(),
			node.GetAgentVersion(), node.GetBasePowerMw(), now, int16(node.GetLimitMode()),
			int16(node.GetBasePowerSource()), totalPower, readAt,
			node.GetSimulatedPower(), node.GetCanSetLimits(), node.GetTestSwitch(), site,
		).Scan(&nodeID)
		if err != nil {
			return fmt.Errorf("upsert node %s: %w", node.GetName(), err)
		}

		for _, g := range gpus {
			_, err := tx.Exec(ctx, `
				INSERT INTO gpus (uuid, node_id, gpu_index, model, pci_bus_id, memory_bytes,
					min_limit_mw, max_limit_mw, default_limit_mw, safe_limit_mw,
					slowdown_temp_c, first_seen_at, limit_range_source)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
				ON CONFLICT (uuid) DO UPDATE SET
					node_id          = EXCLUDED.node_id,
					gpu_index        = EXCLUDED.gpu_index,
					model            = EXCLUDED.model,
					pci_bus_id       = EXCLUDED.pci_bus_id,
					memory_bytes     = EXCLUDED.memory_bytes,
					min_limit_mw     = EXCLUDED.min_limit_mw,
					max_limit_mw     = EXCLUDED.max_limit_mw,
					default_limit_mw = EXCLUDED.default_limit_mw,
					safe_limit_mw    = EXCLUDED.safe_limit_mw,
					slowdown_temp_c  = EXCLUDED.slowdown_temp_c,
					limit_range_source = EXCLUDED.limit_range_source,
					removed_at       = NULL,
					-- A limit wanted by another site does not come along.
					desired_limit_mw = CASE WHEN (SELECT o.site_id FROM nodes o WHERE o.id = gpus.node_id) = $14
						THEN gpus.desired_limit_mw END,
					desired_limit_set_at = CASE WHEN (SELECT o.site_id FROM nodes o WHERE o.id = gpus.node_id) = $14
						THEN gpus.desired_limit_set_at END`,
				g.GetUuid(), nodeID, g.GetIndex(), g.GetModel(), g.GetPciBusId(), g.GetMemoryBytes(),
				g.GetMinLimitMw(), g.GetMaxLimitMw(), g.GetDefaultLimitMw(), g.GetSafeLimitMw(),
				g.GetSlowdownTempC(), now, int16(g.GetLimitRangeSource()), site,
			)
			if err != nil {
				return fmt.Errorf("upsert gpu %s: %w", g.GetUuid(), err)
			}
		}

		_, err = tx.Exec(ctx, `
			UPDATE gpus SET removed_at = $2
			WHERE node_id = $1 AND removed_at IS NULL AND NOT (uuid = ANY($3))`,
			nodeID, now, uuids)
		if err != nil {
			return fmt.Errorf("mark removed gpus of node %s: %w", node.GetName(), err)
		}
		return nil
	})
}

// leaveOtherSites looks for the GPUs of a registration at site that are on
// a server of another site. It returns a *HeldError when such a server
// reported within its site's stale window. Otherwise every such server
// leaves its site, with all its GPUs, at now.
//
// It first takes a lock on each GPU's UUID, held to the end of the
// transaction: two registrations that bring the same GPU, each with
// another site's token, are taken one after the other, so the second sees
// what the first stored.
func leaveOtherSites(ctx context.Context, tx pgx.Tx, site int64, now time.Time, uuids []string, staleAfter func(int64) time.Duration) error {
	if len(uuids) == 0 {
		return nil
	}
	sorted := slices.Clone(uuids)
	slices.Sort(sorted)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(u, 0)) FROM unnest($1::text[]) AS u`, sorted); err != nil {
		return fmt.Errorf("lock the GPUs of the registration: %w", err)
	}

	rows, err := tx.Query(ctx, `
		SELECT n.id, n.site_id, n.last_seen_at, g.uuid
		FROM gpus g JOIN nodes n ON n.id = g.node_id
		WHERE g.uuid = ANY($1) AND g.removed_at IS NULL AND n.left_at IS NULL AND n.site_id <> $2
		ORDER BY n.id, g.uuid
		FOR UPDATE OF n`, uuids, site)
	if err != nil {
		return fmt.Errorf("look for the GPUs at another site: %w", err)
	}
	type holder struct {
		id, site int64
		seen     time.Time
		uuid     string
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (holder, error) {
		var h holder
		return h, row.Scan(&h.id, &h.site, &h.seen, &h.uuid)
	})
	if err != nil {
		return fmt.Errorf("look for the GPUs at another site: %w", err)
	}
	// One entry for each server, with the first of its GPUs.
	var holders []holder
	for _, h := range found {
		if len(holders) == 0 || holders[len(holders)-1].id != h.id {
			holders = append(holders, h)
		}
	}
	for _, h := range holders {
		if staleAfter == nil || now.Sub(h.seen) <= staleAfter(h.site) {
			return &HeldError{UUID: h.uuid}
		}
	}
	for _, h := range holders {
		// The other site's pending recommendations for the server's GPUs
		// are over: the GPUs are no longer its own.
		if _, err := tx.Exec(ctx, `
			UPDATE recommendations r SET status = 'superseded', resolved_at = $2
			FROM gpus g
			WHERE r.gpu_uuid = g.uuid AND g.node_id = $1 AND r.status = 'pending'`, h.id, now); err != nil {
			return fmt.Errorf("close the other site's recommendations: %w", err)
		}
		// Every GPU of the server leaves with it. A limit the other site
		// wanted is never handed to this site's agents.
		if _, err := tx.Exec(ctx, `
			UPDATE gpus SET removed_at = coalesce(removed_at, $2), desired_limit_mw = NULL, desired_limit_set_at = NULL
			WHERE node_id = $1`, h.id, now); err != nil {
			return fmt.Errorf("take the GPUs off the other site's server: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE nodes SET left_at = $2 WHERE id = $1`, h.id, now); err != nil {
			return fmt.Errorf("take the server off the other site: %w", err)
		}
	}
	return nil
}

// ReportResult is what ReportSamples found.
type ReportResult struct {
	// NodeKnown is false when no such node is registered. Nothing
	// was stored and the other fields are empty.
	NodeKnown bool
	// UnknownGPUs are the sampled UUIDs that are not present GPUs of the
	// node. Their samples were dropped.
	UnknownGPUs []string
	// Limits is the wanted limit of each present GPU of the node that has
	// one.
	Limits []*inventoryv1.GpuLimit
	// ControllerSeenAt is when the site controller last recorded a supply
	// reading. Zero if it never has.
	ControllerSeenAt time.Time
}

// ReportSamples overwrites the latest sample of each GPU on a node, marks
// the node as seen, and returns the limits wanted for the node's GPUs. It
// then brings the node's recommendations up to date, as rule says.
//
// power is the node's power as its BMC last reported it; it replaces the
// node's base power. Nil leaves the base power as it is.
func (s *Store) ReportSamples(ctx context.Context, now time.Time, cluster, nodeName string, sampledAt time.Time, samples []*inventoryv1.GpuSample, power *inventoryv1.NodePower, rule RecommendationRule) (ReportResult, error) {
	var res ReportResult
	site := SiteOf(ctx)

	err := s.inTx(ctx, func(tx pgx.Tx) error {
		// The update locks the node's row, so two reports of one node
		// never bring its recommendations up to date at the same time.
		var (
			nodeID    int64
			limitMode int16
		)
		err := tx.QueryRow(ctx,
			`UPDATE nodes SET last_seen_at = $3 WHERE site_id = $4 AND cluster = $1 AND name = $2 AND left_at IS NULL RETURNING id, limit_mode`,
			cluster, nodeName, now, site,
		).Scan(&nodeID, &limitMode)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mark node %s seen: %w", nodeName, err)
		}
		res.NodeKnown = true

		if power != nil {
			_, err := tx.Exec(ctx, `
				UPDATE nodes SET base_power_mw = $2, total_power_mw = $3, base_power_read_at = $4, base_power_source = $5
				WHERE id = $1`,
				nodeID, power.GetBasePowerMw(), power.GetTotalPowerMw(), power.GetReadAt().AsTime(),
				int16(inventoryv1.BasePowerSource_BASE_POWER_SOURCE_BMC))
			if err != nil {
				return fmt.Errorf("store power of node %s: %w", nodeName, err)
			}
			// The history: one row for every report that carries a BMC
			// reading, stamped with the clock supply readings are.
			_, err = tx.Exec(ctx, `
				INSERT INTO node_power_samples (node_id, read_at, recorded_at, base_power_mw, total_power_mw, source, site_id)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				nodeID, power.GetReadAt().AsTime(), now, power.GetBasePowerMw(), power.GetTotalPowerMw(),
				int16(inventoryv1.BasePowerSource_BASE_POWER_SOURCE_BMC), site)
			if err != nil {
				return fmt.Errorf("store power history of node %s: %w", nodeName, err)
			}
		}

		if len(samples) > 0 {
			unknown, err := storeSamples(ctx, tx, site, nodeID, sampledAt, now, samples)
			if err != nil {
				return fmt.Errorf("store samples of node %s: %w", nodeName, err)
			}
			res.UnknownGPUs = unknown
		}

		rows, err := tx.Query(ctx, `
			SELECT uuid, desired_limit_mw FROM gpus
			WHERE node_id = $1 AND removed_at IS NULL AND desired_limit_mw IS NOT NULL
			ORDER BY gpu_index, uuid`, nodeID)
		if err != nil {
			return fmt.Errorf("read limits of node %s: %w", nodeName, err)
		}
		res.Limits, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*inventoryv1.GpuLimit, error) {
			l := &inventoryv1.GpuLimit{}
			return l, row.Scan(&l.Uuid, &l.LimitMw)
		})
		if err != nil {
			return fmt.Errorf("read limits of node %s: %w", nodeName, err)
		}

		var seen *time.Time
		err = tx.QueryRow(ctx, `SELECT controller_seen_at FROM control_state WHERE site_id = $1`, site).Scan(&seen)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read control state: %w", err)
		}
		if seen != nil {
			res.ControllerSeenAt = *seen
		}

		// An agent in restore mode acts on no wanted limit, as one in
		// recommend mode: what is wanted is kept for a person too.
		mode := inventoryv1.LimitMode(limitMode)
		recommend := mode == inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND || mode == inventoryv1.LimitMode_LIMIT_MODE_RESTORE
		limitsValid := seen != nil && seen.After(rule.LimitsValidSince)
		if err := syncRecommendations(ctx, tx, site, nodeID, now, recommend, limitsValid, rule.ToleranceMw); err != nil {
			return fmt.Errorf("update recommendations of node %s: %w", nodeName, err)
		}
		return nil
	})
	return res, err
}

// storeSamples writes all of a node's samples in one statement: each
// becomes its GPU's latest sample and a row of the history, gpu_samples,
// stamped now. It returns the UUIDs that matched no present GPU of the
// node; those are stored nowhere.
func storeSamples(ctx context.Context, tx pgx.Tx, site, nodeID int64, sampledAt, now time.Time, samples []*inventoryv1.GpuSample) ([]string, error) {
	n := len(samples)
	var (
		uuids    = make([]string, n)
		power    = make([]int64, n)
		enforced = make([]int64, n)
		gpuTemp  = make([]int32, n)
		memTemp  = make([]int32, n)
		util     = make([]float64, n)
		// The energy counter is an unsigned 64-bit number, which no
		// Postgres integer holds. It travels as text into numeric(20,0).
		energy    = make([]string, n)
		class     = make([]int16, n)
		namespace = make([]string, n)
		pod       = make([]string, n)
		limitErr  = make([]string, n)
	)
	for i, sm := range samples {
		uuids[i] = sm.GetUuid()
		power[i] = sm.GetPowerDrawMw()
		enforced[i] = sm.GetEnforcedLimitMw()
		gpuTemp[i] = sm.GetGpuTempC()
		memTemp[i] = sm.GetMemTempC()
		util[i] = sm.GetUtilizationPct()
		energy[i] = strconv.FormatUint(sm.GetEnergyMj(), 10)
		class[i] = int16(sm.GetWorkloadClass())
		namespace[i] = sm.GetPodNamespace()
		pod[i] = sm.GetPodName()
		limitErr[i] = sm.GetLimitError()
	}

	rows, err := tx.Query(ctx, `
		WITH latest AS (
		UPDATE gpus g SET
			sampled_at        = $2,
			power_draw_mw     = s.power,
			enforced_limit_mw = s.enforced,
			gpu_temp_c        = s.gpu_temp,
			mem_temp_c        = s.mem_temp,
			utilization_pct   = s.util,
			energy_mj         = s.energy::numeric,
			workload_class    = s.class,
			pod_namespace     = nullif(s.namespace, ''),
			pod_name          = nullif(s.pod, ''),
			limit_error       = nullif(s.limit_error, '')
		FROM unnest($3::text[], $4::bigint[], $5::bigint[], $6::integer[], $7::integer[],
				$8::double precision[], $9::text[], $10::smallint[], $11::text[], $12::text[], $14::text[])
			AS s (uuid, power, enforced, gpu_temp, mem_temp, util, energy, class, namespace, pod, limit_error)
		WHERE g.uuid = s.uuid AND g.node_id = $1 AND g.removed_at IS NULL
		RETURNING g.uuid, g.power_draw_mw, g.enforced_limit_mw, g.desired_limit_mw, g.gpu_temp_c,
			g.utilization_pct, g.energy_mj, g.workload_class, g.pod_namespace, g.pod_name
		), history AS (
		INSERT INTO gpu_samples (gpu_uuid, node_id, sampled_at, recorded_at, power_draw_mw, enforced_limit_mw,
			desired_limit_mw, gpu_temp_c, utilization_pct, energy_mj, workload_class, pod_namespace, pod_name, site_id)
		SELECT uuid, $1, $2, $13, power_draw_mw, enforced_limit_mw, desired_limit_mw, gpu_temp_c,
			utilization_pct, energy_mj, workload_class, pod_namespace, pod_name, $15
		FROM latest
		)
		SELECT uuid FROM latest`,
		nodeID, sampledAt, uuids, power, enforced, gpuTemp, memTemp, util, energy, class, namespace, pod, now, limitErr, site)
	if err != nil {
		return nil, err
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}

	known := make(map[string]struct{}, len(stored))
	for _, u := range stored {
		known[u] = struct{}{}
	}
	var unknown []string
	for _, u := range uuids {
		if _, ok := known[u]; !ok {
			unknown = append(unknown, u)
		}
	}
	return unknown, nil
}

// RecordSupplyReading stores one tick's supply reading with its inverters,
// or only the error if the read failed, and notes that the site controller
// is alive. It returns the id given to the reading. The id of a budget from
// outside that is not stored is left out, not refused: a reading that is
// turned down renews no limits.
func (s *Store) RecordSupplyReading(ctx context.Context, now time.Time, r *inventoryv1.SupplyReading) (int64, error) {
	var id int64
	site := SiteOf(ctx)

	err := s.inTx(ctx, func(tx pgx.Tx) error {
		readAt := r.GetReadAt().AsTime()

		if r.GetError() != "" {
			err := tx.QueryRow(ctx, `
				INSERT INTO supply_readings (read_at, recorded_at, error, site_time, outside_budget_id, outside_budget_mw, site_id)
				VALUES ($1, $2, $3, $4, (SELECT id FROM outside_budgets WHERE id = $5 AND site_id = $7), $6, $7) RETURNING id`,
				readAt, now, r.GetError(), timeOrNull(r.GetSiteTime()), r.OutsideBudgetId, r.OutsideBudgetMw, site).Scan(&id)
			if err != nil {
				return fmt.Errorf("insert failed supply reading: %w", err)
			}
		} else {
			err := tx.QueryRow(ctx, `
				INSERT INTO supply_readings (read_at, recorded_at, available_now_mw, pv_mw,
					battery_mw, load_mw, rated_ac_mw, max_discharge_mw, min_soc_pct, max_reserve_pct,
					site_time, usable_wh, battery_share_mw, budget_mw, budget_rule, night_need_wh,
					outside_budget_id, outside_budget_mw, other_load_mw, connection_limit_mw, site_id)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, nullif($15, ''), $16,
					(SELECT id FROM outside_budgets WHERE id = $17 AND site_id = $21), $18, $19, $20, $21) RETURNING id`,
				readAt, now, r.GetAvailableNowMw(), r.GetPvMw(), r.GetBatteryMw(), r.GetLoadMw(),
				r.GetRatedAcMw(), r.GetMaxDischargeMw(), r.GetMinSocPct(), r.GetMaxReservePct(),
				timeOrNull(r.GetSiteTime()), r.UsableWh, r.BatteryShareMw, r.BudgetMw, r.GetBudgetRule(),
				r.NightNeedWh, r.OutsideBudgetId, r.OutsideBudgetMw, r.OtherLoadMw, r.ConnectionLimitMw, site,
			).Scan(&id)
			if err != nil {
				return fmt.Errorf("insert supply reading: %w", err)
			}

			for pos, inv := range r.GetInverters() {
				invReadAt := readAt
				if inv.GetReadAt() != nil {
					invReadAt = inv.GetReadAt().AsTime()
				}
				_, err := tx.Exec(ctx, `
					INSERT INTO inverter_readings (supply_reading_id, position, inverter, read_at,
						battery_state, pv_mw, battery_mw, load_mw, soc_pct, reserve_pct,
						rated_ac_mw, capacity_wh, max_charge_mw, max_discharge_mw, site_time)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
					id, pos, inv.GetInverter(), invReadAt, int16(inv.GetBatteryState()),
					inv.GetPvMw(), inv.GetBatteryMw(), inv.GetLoadMw(), inv.GetSocPct(),
					inv.GetReservePct(), inv.GetRatedAcMw(), inv.GetCapacityWh(),
					inv.GetMaxChargeMw(), inv.GetMaxDischargeMw(), timeOrNull(inv.GetSiteTime()))
				if err != nil {
					return fmt.Errorf("insert reading of inverter %s: %w", inv.GetInverter(), err)
				}
			}
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO control_state (site_id, controller_seen_at) VALUES ($2, $1)
			ON CONFLICT (site_id) DO UPDATE SET controller_seen_at = EXCLUDED.controller_seen_at`, now, site); err != nil {
			return fmt.Errorf("update control state: %w", err)
		}
		return nil
	})
	return id, err
}

// RecordDecisions stores limit changes and sets each GPU's wanted limit, all
// in one transaction. A decision with no cluster and node name gets those of
// the node the GPU is on. It returns a *NotFoundError if a decision names a GPU or a
// supply reading that does not exist; nothing is stored then.
func (s *Store) RecordDecisions(ctx context.Context, decisions []*inventoryv1.Decision) error {
	if len(decisions) == 0 {
		return nil
	}

	site := SiteOf(ctx)
	return s.inTx(ctx, func(tx pgx.Tx) error {
		for _, d := range decisions {
			decidedAt := d.GetDecidedAt().AsTime()

			var (
				cluster, nodeName string
				class             *int16
			)
			err := tx.QueryRow(ctx, `
				UPDATE gpus g SET desired_limit_mw = $2, desired_limit_set_at = $3
				FROM nodes n
				WHERE g.uuid = $1 AND n.id = g.node_id AND n.site_id = $4 AND n.left_at IS NULL
				RETURNING n.cluster, n.name, g.workload_class`,
				d.GetGpuUuid(), d.GetNewLimitMw(), decidedAt, site).Scan(&cluster, &nodeName, &class)
			if errors.Is(err, pgx.ErrNoRows) {
				return &NotFoundError{Kind: "gpu", Key: d.GetGpuUuid()}
			}
			if err != nil {
				return fmt.Errorf("set wanted limit of gpu %s: %w", d.GetGpuUuid(), err)
			}
			if d.GetCluster() != "" || d.GetNodeName() != "" {
				cluster, nodeName = d.GetCluster(), d.GetNodeName()
			}
			// The class the controller decided on wins. Without one, the
			// decision gets the class in the GPU's latest sample.
			if c := d.GetWorkloadClass(); c != inventoryv1.WorkloadClass_WORKLOAD_CLASS_UNSPECIFIED {
				v := int16(c)
				class = &v
			}

			var readingID *int64
			if id := d.GetSupplyReadingId(); id != 0 {
				// A reading of another site is no reading of this one.
				var own bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM supply_readings WHERE id = $1 AND site_id = $2)`, id, site).Scan(&own); err != nil {
					return fmt.Errorf("look up supply reading %d: %w", id, err)
				}
				if !own {
					return &NotFoundError{Kind: "supply reading", Key: strconv.FormatInt(id, 10)}
				}
				readingID = &id
			}
			_, err = tx.Exec(ctx, `
				INSERT INTO decisions (decided_at, gpu_uuid, cluster, node_name, old_limit_mw,
					new_limit_mw, reason, available_site_mw, stale, supply_reading_id, workload_class, site_id)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
				decidedAt, d.GetGpuUuid(), cluster, nodeName, d.GetOldLimitMw(), d.GetNewLimitMw(),
				d.GetReason(), d.GetAvailableSiteMw(), d.GetStale(), readingID, class, site)
			if err != nil {
				var pgErr *pgconn.PgError
				// The GPU exists, or the update above would have found
				// nothing, so the missing row is the supply reading.
				if errors.As(err, &pgErr) && pgErr.Code == _foreignKeyViolation && readingID != nil {
					return &NotFoundError{Kind: "supply reading", Key: strconv.FormatInt(*readingID, 10)}
				}
				return fmt.Errorf("insert decision for gpu %s: %w", d.GetGpuUuid(), err)
			}
		}
		return nil
	})
}

// ListNodes returns every node with its GPUs, ordered by cluster, node name
// and then GPU index. Removed GPUs are returned only if includeRemoved is set. The
// nodes' status is left unset: it depends on the caller's clock and stale
// window.
func (s *Store) ListNodes(ctx context.Context, includeRemoved bool) ([]*inventoryv1.Node, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT n.id, n.cluster, n.name, n.labels, n.kernel_version, n.driver_version, n.agent_version,
			n.base_power_mw, n.registered_at, n.last_seen_at, n.limit_mode,
			n.base_power_source, n.total_power_mw, n.base_power_read_at,
			coalesce(n.simulated_power, false), coalesce(n.can_set_limits, false), coalesce(n.test_switch, false),
			g.uuid, g.gpu_index, g.model, g.pci_bus_id, g.memory_bytes, g.min_limit_mw,
			g.max_limit_mw, g.default_limit_mw, g.safe_limit_mw, g.slowdown_temp_c, g.removed_at,
			g.sampled_at, g.power_draw_mw, g.enforced_limit_mw, g.gpu_temp_c, g.mem_temp_c,
			g.utilization_pct, g.energy_mj::text, g.workload_class, g.pod_namespace, g.pod_name,
			g.desired_limit_mw, g.desired_limit_set_at, g.limit_range_source, g.limit_error
		FROM nodes n
		LEFT JOIN gpus g ON g.node_id = n.id AND ($1 OR g.removed_at IS NULL)
		WHERE n.site_id = $2 AND n.left_at IS NULL
		ORDER BY n.cluster, n.name, g.gpu_index, g.uuid`, includeRemoved, SiteOf(ctx))
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	defer rows.Close()

	var nodes []*inventoryv1.Node
	var cur *inventoryv1.Node
	var curID int64
	for rows.Next() {
		var (
			nodeID       int64
			info         = &inventoryv1.NodeInfo{}
			registeredAt time.Time
			lastSeenAt   time.Time
			limitMode    int16
			powerSource  int16
			totalPower   *int64
			powerReadAt  *time.Time
			g            gpuRow
		)
		err := rows.Scan(&nodeID, &info.Cluster, &info.Name, &info.Labels, &info.KernelVersion, &info.DriverVersion,
			&info.AgentVersion, &info.BasePowerMw, &registeredAt, &lastSeenAt, &limitMode,
			&powerSource, &totalPower, &powerReadAt,
			&info.SimulatedPower, &info.CanSetLimits, &info.TestSwitch,
			&g.uuid, &g.index, &g.model, &g.pciBusID, &g.memoryBytes, &g.minLimit,
			&g.maxLimit, &g.defaultLimit, &g.safeLimit, &g.slowdownTemp, &g.removedAt,
			&g.sampledAt, &g.powerDraw, &g.enforcedLimit, &g.gpuTemp, &g.memTemp,
			&g.utilization, &g.energy, &g.class, &g.podNamespace, &g.podName,
			&g.desiredLimit, &g.desiredLimitSetAt, &g.rangeSource, &g.limitError)
		if err != nil {
			return nil, fmt.Errorf("list nodes: %w", err)
		}

		if cur == nil || curID != nodeID {
			curID = nodeID
			info.LimitMode = inventoryv1.LimitMode(limitMode)
			info.BasePowerSource = inventoryv1.BasePowerSource(powerSource)
			if totalPower != nil && powerReadAt != nil {
				info.TotalPowerMw = *totalPower
				info.BasePowerReadAt = timestamppb.New(*powerReadAt)
			}
			if len(info.GetLabels()) == 0 {
				info.Labels = nil
			}
			cur = &inventoryv1.Node{
				Info:         info,
				RegisteredAt: timestamppb.New(registeredAt),
				LastSeenAt:   timestamppb.New(lastSeenAt),
			}
			nodes = append(nodes, cur)
		}
		if g.uuid == nil {
			continue // a node with no GPUs
		}
		gpu, err := g.toProto()
		if err != nil {
			return nil, fmt.Errorf("list nodes: %w", err)
		}
		cur.Gpus = append(cur.Gpus, gpu)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	return nodes, nil
}

// gpuRow is one gpus row as the left join in ListNodes returns it: every
// column is NULL for a node that has no GPUs.
type gpuRow struct {
	uuid              *string
	index             *int32
	model             *string
	pciBusID          *string
	memoryBytes       *int64
	minLimit          *int64
	maxLimit          *int64
	defaultLimit      *int64
	safeLimit         *int64
	slowdownTemp      *int32
	removedAt         *time.Time
	sampledAt         *time.Time
	powerDraw         *int64
	enforcedLimit     *int64
	gpuTemp           *int32
	memTemp           *int32
	utilization       *float64
	energy            *string
	class             *int16
	podNamespace      *string
	podName           *string
	desiredLimit      *int64
	desiredLimitSetAt *time.Time
	rangeSource       *int16
	limitError        *string
}

func (g *gpuRow) toProto() (*inventoryv1.Gpu, error) {
	gpu := &inventoryv1.Gpu{
		Info: &inventoryv1.GpuInfo{
			Uuid:             *g.uuid,
			Index:            deref(g.index),
			Model:            deref(g.model),
			PciBusId:         deref(g.pciBusID),
			MemoryBytes:      deref(g.memoryBytes),
			MinLimitMw:       deref(g.minLimit),
			MaxLimitMw:       deref(g.maxLimit),
			DefaultLimitMw:   deref(g.defaultLimit),
			SafeLimitMw:      deref(g.safeLimit),
			SlowdownTempC:    deref(g.slowdownTemp),
			LimitRangeSource: inventoryv1.LimitRangeSource(deref(g.rangeSource)),
		},
		DesiredLimitMw: deref(g.desiredLimit),
	}
	if g.removedAt != nil {
		gpu.RemovedAt = timestamppb.New(*g.removedAt)
	}
	if g.desiredLimitSetAt != nil {
		gpu.DesiredLimitSetAt = timestamppb.New(*g.desiredLimitSetAt)
	}
	if g.sampledAt != nil {
		var energy uint64
		if g.energy != nil {
			var err error
			energy, err = strconv.ParseUint(*g.energy, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("energy counter of gpu %s: %w", *g.uuid, err)
			}
		}
		gpu.SampledAt = timestamppb.New(*g.sampledAt)
		gpu.Sample = &inventoryv1.GpuSample{
			Uuid:            *g.uuid,
			PowerDrawMw:     deref(g.powerDraw),
			EnforcedLimitMw: deref(g.enforcedLimit),
			GpuTempC:        deref(g.gpuTemp),
			MemTempC:        deref(g.memTemp),
			UtilizationPct:  deref(g.utilization),
			EnergyMj:        energy,
			WorkloadClass:   inventoryv1.WorkloadClass(deref(g.class)),
			PodNamespace:    deref(g.podNamespace),
			PodName:         deref(g.podName),
			LimitError:      deref(g.limitError),
		}
	}
	return gpu, nil
}

// deref returns what p points at, or the zero value for a NULL column.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// timeOrNull returns the time of ts, or nil, which is stored as NULL, when
// ts is unset.
func timeOrNull(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil {
		return nil
	}
	t := ts.AsTime()
	return &t
}
