// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres_test

import (
	"context"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres/postgrestest"
)

// _t0 is a time with nothing finer than Postgres keeps.
var _t0 = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

func exec(t *testing.T, store *postgres.Store, sql string, args ...any) {
	t.Helper()
	if err := store.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// A database made before migration 5 holds rows of every kind. They stay
// valid, and read back with the new fields unset.
func TestMigration5KeepsTheRowsStoredBefore(t *testing.T) {
	store := postgrestest.OpenEmpty(t)
	ctx := context.Background()
	if err := store.MigrateTo(ctx, 4); err != nil {
		t.Fatalf("migrate to version 4: %v", err)
	}

	// The rows a running site has, written as version 4 wrote them.
	exec(t, store, `INSERT INTO nodes (cluster, name, base_power_mw, base_power_source, total_power_mw, base_power_read_at)
		VALUES ('c1', 'node-1', 250000, 2, 250000, $1)`, _t0)
	exec(t, store, `INSERT INTO gpus (uuid, node_id, gpu_index, model, min_limit_mw, max_limit_mw, default_limit_mw,
			sampled_at, power_draw_mw, enforced_limit_mw, gpu_temp_c, mem_temp_c, utilization_pct, energy_mj,
			desired_limit_mw, desired_limit_set_at)
		SELECT 'GPU-a', id, 0, 'NVIDIA-L40S', 100000, 350000, 350000, $1, 225000, 225000, 0, 0, 100, 42, 225000, $1
		FROM nodes`, _t0)
	exec(t, store, `INSERT INTO supply_readings (read_at, available_now_mw, pv_mw, battery_mw, load_mw, rated_ac_mw,
			max_discharge_mw, min_soc_pct, max_reserve_pct)
		VALUES ($1, 10000000, 8000000, 0, 2300000, 10000000, 5000000, 80, 20)`, _t0)
	exec(t, store, `INSERT INTO supply_readings (read_at, error) VALUES ($1, 'modbus: timeout')`, _t0.Add(time.Second))
	exec(t, store, `INSERT INTO inverter_readings (supply_reading_id, position, inverter, read_at, battery_state, pv_mw,
			battery_mw, load_mw, soc_pct, reserve_pct, rated_ac_mw, capacity_wh, max_charge_mw, max_discharge_mw)
		SELECT min(id), 0, 'inverter-a:502', $1, 5, 8000000, 0, 2300000, 80, 20, 10000000, 13500, 5000000, 5000000
		FROM supply_readings`, _t0)
	exec(t, store, `INSERT INTO decisions (decided_at, gpu_uuid, cluster, node_name, old_limit_mw, new_limit_mw, reason,
			available_site_mw, supply_reading_id)
		SELECT $1, 'GPU-a', 'c1', 'node-1', 350000, 225000, 'supply_follow', 2300000, min(id) FROM supply_readings`, _t0)
	exec(t, store, `INSERT INTO settings (key, value, updated_at) VALUES ('controller.margin', '7700', $1)`, _t0)

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate a version 4 database: %v", err)
	}

	nodes, err := store.ListNodes(ctx, true)
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if len(nodes) != 1 || len(nodes[0].GetGpus()) != 1 {
		t.Fatalf("got %v, want one node with one GPU", nodes)
	}
	sample := nodes[0].GetGpus()[0].GetSample()
	if sample.GetPowerDrawMw() != 225_000 || sample.GetEnergyMj() != 42 {
		t.Errorf("sample = %v, want the draw and energy stored before", sample)
	}
	if sample.GetWorkloadClass() != inventoryv1.WorkloadClass_WORKLOAD_CLASS_UNSPECIFIED ||
		sample.GetPodNamespace() != "" || sample.GetPodName() != "" {
		t.Errorf("sample = %v, want no class and no pod", sample)
	}

	readings, err := store.ListSupplyReadings(ctx, postgres.Page{Limit: 10}, false)
	if err != nil {
		t.Fatalf("list supply readings: %v", err)
	}
	if len(readings) != 2 {
		t.Fatalf("got %d supply readings, want 2", len(readings))
	}
	for _, r := range readings {
		if r.GetSiteTime() != nil || r.UsableWh != nil || r.BatteryShareMw != nil || r.BudgetMw != nil || r.GetBudgetRule() != "" {
			t.Errorf("reading %d = %v, want every new field unset", r.GetId(), r)
		}
	}
	good := readings[1]
	if good.GetAvailableNowMw() != 10_000_000 || len(good.GetInverters()) != 1 || good.GetInverters()[0].GetSiteTime() != nil {
		t.Errorf("good reading = %v, want what was stored before, with no site time", good)
	}

	decisions, err := store.ListDecisions(ctx, postgres.Page{Limit: 10}, postgres.DecisionFilter{})
	if err != nil {
		t.Fatalf("list decisions: %v", err)
	}
	if len(decisions) != 1 || decisions[0].GetNewLimitMw() != 225_000 ||
		decisions[0].GetWorkloadClass() != inventoryv1.WorkloadClass_WORKLOAD_CLASS_UNSPECIFIED {
		t.Errorf("decisions = %v, want the one stored before, with no class", decisions)
	}

	samples, err := store.ListSamples(ctx, postgres.Page{Limit: 10}, postgres.SampleFilter{})
	if err != nil {
		t.Fatalf("list samples: %v", err)
	}
	power, err := store.ListNodePower(ctx, postgres.Page{Limit: 10}, postgres.SampleFilter{})
	if err != nil {
		t.Fatalf("list node power: %v", err)
	}
	if len(samples) != 0 || len(power) != 0 {
		t.Errorf("got %d samples and %d node power readings in the new tables, want none", len(samples), len(power))
	}

	// The upgraded database takes new rows.
	if _, err := store.RecordSupplyReading(ctx, _t0.Add(2*time.Second), &inventoryv1.SupplyReading{
		ReadAt:   timestamppb.New(_t0.Add(2 * time.Second)),
		SiteTime: timestamppb.New(_t0),
	}); err != nil {
		t.Errorf("record a supply reading after the upgrade: %v", err)
	}
}

// history stores two nodes with one GPU each and three rounds of history
// for both, one second apart, the way ReportSamples will append them.
func history(t *testing.T, store *postgres.Store) {
	t.Helper()
	exec(t, store, `INSERT INTO nodes (cluster, name) VALUES ('c1', 'node-1'), ('c2', 'node-2')`)
	exec(t, store, `INSERT INTO gpus (uuid, node_id, gpu_index, model, min_limit_mw, max_limit_mw, default_limit_mw)
		SELECT 'GPU-' || name, id, 0, 'NVIDIA-L40S', 100000, 350000, 350000 FROM nodes`)
	for i := range 3 {
		at := _t0.Add(time.Duration(i) * time.Second)
		exec(t, store, `INSERT INTO gpu_samples (gpu_uuid, node_id, sampled_at, recorded_at, power_draw_mw,
				enforced_limit_mw, desired_limit_mw, gpu_temp_c, utilization_pct, energy_mj, workload_class)
			SELECT 'GPU-' || name, id, $1::timestamptz - interval '50 milliseconds', $1, 200000 + $2, 225000, 225000,
				61, 100, 18446744073709551615, 1 FROM nodes ORDER BY name`, at, i)
		exec(t, store, `INSERT INTO node_power_samples (node_id, read_at, recorded_at, base_power_mw, total_power_mw, source)
			SELECT id, $1::timestamptz - interval '1 second', $1, 250000 + $2, 900000, 2 FROM nodes ORDER BY name`, at, i)
	}
}

func TestListSamplesFiltersAndPages(t *testing.T) {
	store := postgrestest.Open(t)
	ctx := context.Background()
	history(t, store)

	all, err := store.ListSamples(ctx, postgres.Page{Limit: 10}, postgres.SampleFilter{})
	if err != nil {
		t.Fatalf("list samples: %v", err)
	}
	if len(all) != 6 {
		t.Fatalf("got %d samples, want 6", len(all))
	}
	// Newest first; within one moment, the row stored last comes first.
	newest := _t0.Add(2 * time.Second)
	want := &inventoryv1.GpuSampleRecord{
		Id:              all[0].GetId(),
		Cluster:         "c2",
		NodeName:        "node-2",
		GpuUuid:         "GPU-node-2",
		SampledAt:       timestamppb.New(newest.Add(-50 * time.Millisecond)),
		RecordedAt:      timestamppb.New(newest),
		PowerDrawMw:     200_002,
		EnforcedLimitMw: 225_000,
		DesiredLimitMw:  225_000,
		GpuTempC:        61,
		UtilizationPct:  100,
		EnergyMj:        18446744073709551615,
		WorkloadClass:   inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM,
	}
	if !proto.Equal(all[0], want) {
		t.Errorf("newest sample = %v, want %v", all[0], want)
	}
	for i := 1; i < len(all); i++ {
		if all[i].GetId() >= all[i-1].GetId() {
			t.Errorf("sample %d has id %d after id %d, want newest first", i, all[i].GetId(), all[i-1].GetId())
		}
	}

	for name, tc := range map[string]struct {
		filter postgres.SampleFilter
		want   int
	}{
		"cluster":       {postgres.SampleFilter{Cluster: "c1"}, 3},
		"node":          {postgres.SampleFilter{NodeName: "node-2"}, 3},
		"gpu":           {postgres.SampleFilter{GPUUUID: "GPU-node-1"}, 3},
		"no such gpu":   {postgres.SampleFilter{GPUUUID: "GPU-none"}, 0},
		"node of other": {postgres.SampleFilter{Cluster: "c1", NodeName: "node-2"}, 0},
	} {
		got, err := store.ListSamples(ctx, postgres.Page{Limit: 10}, tc.filter)
		if err != nil {
			t.Fatalf("%s: list samples: %v", name, err)
		}
		if len(got) != tc.want {
			t.Errorf("%s: got %d samples, want %d", name, len(got), tc.want)
		}
	}

	// A range is on the time each sample was stored.
	start, end := _t0.Add(time.Second), _t0.Add(2*time.Second)
	ranged, err := store.ListSamples(ctx, postgres.Page{Limit: 10, Start: &start, End: &end}, postgres.SampleFilter{})
	if err != nil {
		t.Fatalf("list samples in a range: %v", err)
	}
	if len(ranged) != 2 || ranged[0].GetPowerDrawMw() != 200_001 {
		t.Errorf("samples in the second second = %v, want its two", ranged)
	}

	// The next page starts strictly after the cursor.
	after := &postgres.Cursor{At: all[1].GetRecordedAt().AsTime(), ID: all[1].GetId()}
	rest, err := store.ListSamples(ctx, postgres.Page{Limit: 10, After: after}, postgres.SampleFilter{})
	if err != nil {
		t.Fatalf("list samples after a cursor: %v", err)
	}
	if len(rest) != 4 || rest[0].GetId() != all[2].GetId() {
		t.Errorf("page after the second sample = %v, want the last four", rest)
	}
}

func TestListNodePowerFiltersAndPages(t *testing.T) {
	store := postgrestest.Open(t)
	ctx := context.Background()
	history(t, store)

	all, err := store.ListNodePower(ctx, postgres.Page{Limit: 10}, postgres.SampleFilter{})
	if err != nil {
		t.Fatalf("list node power: %v", err)
	}
	if len(all) != 6 {
		t.Fatalf("got %d readings, want 6", len(all))
	}
	newest := _t0.Add(2 * time.Second)
	want := &inventoryv1.NodePowerRecord{
		Id:           all[0].GetId(),
		Cluster:      "c2",
		NodeName:     "node-2",
		ReadAt:       timestamppb.New(newest.Add(-time.Second)),
		RecordedAt:   timestamppb.New(newest),
		BasePowerMw:  250_002,
		TotalPowerMw: 900_000,
		Source:       inventoryv1.BasePowerSource_BASE_POWER_SOURCE_BMC,
	}
	if !proto.Equal(all[0], want) {
		t.Errorf("newest reading = %v, want %v", all[0], want)
	}

	one, err := store.ListNodePower(ctx, postgres.Page{Limit: 10}, postgres.SampleFilter{Cluster: "c1", NodeName: "node-1"})
	if err != nil {
		t.Fatalf("list node power of one node: %v", err)
	}
	if len(one) != 3 || one[0].GetNodeName() != "node-1" {
		t.Errorf("readings of node-1 = %v, want its three", one)
	}

	after := &postgres.Cursor{At: all[3].GetRecordedAt().AsTime(), ID: all[3].GetId()}
	rest, err := store.ListNodePower(ctx, postgres.Page{Limit: 1, After: after}, postgres.SampleFilter{})
	if err != nil {
		t.Fatalf("list node power after a cursor: %v", err)
	}
	if len(rest) != 1 || rest[0].GetId() != all[4].GetId() {
		t.Errorf("page after the fourth reading = %v, want the fifth", rest)
	}
}

// A stored sample comes back with the pod that was using the GPU, and one
// with no pod comes back with both fields empty.
func TestListSamplesGivesThePod(t *testing.T) {
	store := postgrestest.Open(t)
	ctx := context.Background()
	exec(t, store, `INSERT INTO nodes (cluster, name) VALUES ('c1', 'node-1')`)
	exec(t, store, `INSERT INTO gpus (uuid, node_id, gpu_index, model, min_limit_mw, max_limit_mw, default_limit_mw)
		SELECT uuid, id, 0, 'NVIDIA-L40S', 100000, 350000, 350000 FROM nodes, (VALUES ('GPU-used'), ('GPU-empty')) AS g (uuid)`)
	exec(t, store, `INSERT INTO gpu_samples (gpu_uuid, node_id, sampled_at, recorded_at, power_draw_mw, enforced_limit_mw,
			workload_class, pod_namespace, pod_name)
		SELECT 'GPU-used', id, $1, $1, 300000, 350000, 1, 'demo', 'work-1' FROM nodes`, _t0)
	exec(t, store, `INSERT INTO gpu_samples (gpu_uuid, node_id, sampled_at, recorded_at, power_draw_mw, enforced_limit_mw)
		SELECT 'GPU-empty', id, $1, $1, 30000, 350000 FROM nodes`, _t0)

	used, err := store.ListSamples(ctx, postgres.Page{Limit: 10}, postgres.SampleFilter{GPUUUID: "GPU-used"})
	if err != nil {
		t.Fatalf("list samples: %v", err)
	}
	if len(used) != 1 || used[0].GetPodNamespace() != "demo" || used[0].GetPodName() != "work-1" {
		t.Errorf("sample of the GPU in use = %v, want the pod demo/work-1", used)
	}
	empty, err := store.ListSamples(ctx, postgres.Page{Limit: 10}, postgres.SampleFilter{GPUUUID: "GPU-empty"})
	if err != nil {
		t.Fatalf("list samples: %v", err)
	}
	if len(empty) != 1 || empty[0].GetPodNamespace() != "" || empty[0].GetPodName() != "" {
		t.Errorf("sample of the GPU with no pod = %v, want no pod", empty)
	}
}
