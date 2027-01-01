// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager

import (
	"encoding/base64"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
)

// invalid returns an InvalidArgument status.
func invalid(format string, args ...any) error {
	return status.Errorf(codes.InvalidArgument, format, args...)
}

// checkTime rejects a timestamp that is set but out of range. An unset one
// passes: each caller says what unset means.
func checkTime(field string, ts *timestamppb.Timestamp) error {
	if ts != nil && !ts.IsValid() {
		return invalid("%s: not a valid timestamp", field)
	}
	return nil
}

// checkPercent rejects a percentage that is not a number.
func checkPercent(field string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return invalid("%s: not a number", field)
	}
	return nil
}

// _budgetRules is the words a supply reading's budget_rule takes.
var _budgetRules = []string{"supply", "battery_paced", "night_saving", "held", "outside", "outside_missing", "connection_limit_missing"}

// checkClass rejects a workload class this version does not know.
func checkClass(field string, c inventoryv1.WorkloadClass) error {
	if _, ok := inventoryv1.WorkloadClass_name[int32(c)]; !ok {
		return invalid("%s: unknown class %d", field, c)
	}
	return nil
}

func validateRegistration(req *inventoryv1.RegisterNodeRequest) error {
	node := req.GetNode()
	switch {
	case node == nil:
		return invalid("node: required")
	case node.GetCluster() == "":
		return invalid("node.cluster: required")
	case node.GetName() == "":
		return invalid("node.name: required")
	case node.GetBasePowerMw() < 0:
		return invalid("node.base_power_mw: must not be negative")
	case node.GetTotalPowerMw() < 0:
		return invalid("node.total_power_mw: must not be negative")
	}
	if _, ok := inventoryv1.BasePowerSource_name[int32(node.GetBasePowerSource())]; !ok {
		return invalid("node.base_power_source: unknown source %d", node.GetBasePowerSource())
	}
	if err := checkTime("node.base_power_read_at", node.GetBasePowerReadAt()); err != nil {
		return err
	}
	if _, ok := inventoryv1.LimitMode_name[int32(node.GetLimitMode())]; !ok {
		return invalid("node.limit_mode: unknown mode %d", node.GetLimitMode())
	}

	seen := make(map[string]struct{}, len(req.GetGpus()))
	for i, g := range req.GetGpus() {
		uuid := g.GetUuid()
		if uuid == "" {
			return invalid("gpus[%d].uuid: required", i)
		}
		if _, dup := seen[uuid]; dup {
			return invalid("gpu %s: listed twice", uuid)
		}
		seen[uuid] = struct{}{}

		switch {
		case g.GetModel() == "":
			return invalid("gpu %s: model: required", uuid)
		case g.GetIndex() < 0:
			return invalid("gpu %s: index: must not be negative", uuid)
		case g.GetMemoryBytes() < 0:
			return invalid("gpu %s: memory_bytes: must not be negative", uuid)
		case g.GetMinLimitMw() < 0:
			return invalid("gpu %s: min_limit_mw: must not be negative", uuid)
		case g.GetMaxLimitMw() < g.GetMinLimitMw():
			return invalid("gpu %s: max_limit_mw: must not be below min_limit_mw", uuid)
		case g.GetSafeLimitMw() < 0:
			return invalid("gpu %s: safe_limit_mw: must not be negative", uuid)
		case g.GetSafeLimitMw() != 0 &&
			(g.GetSafeLimitMw() < g.GetMinLimitMw() || g.GetSafeLimitMw() > g.GetMaxLimitMw()):
			return invalid("gpu %s: safe_limit_mw: must be zero or between min_limit_mw and max_limit_mw", uuid)
		}
		if _, ok := inventoryv1.LimitRangeSource_name[int32(g.GetLimitRangeSource())]; !ok {
			return invalid("gpu %s: limit_range_source: unknown source %d", uuid, g.GetLimitRangeSource())
		}
	}
	return nil
}

func validateSamples(req *inventoryv1.ReportSamplesRequest) error {
	switch {
	case req.GetCluster() == "":
		return invalid("cluster: required")
	case req.GetNodeName() == "":
		return invalid("node_name: required")
	}
	if err := checkTime("sampled_at", req.GetSampledAt()); err != nil {
		return err
	}
	if p := req.GetNodePower(); p != nil {
		switch {
		case p.GetBasePowerMw() < 0:
			return invalid("node_power.base_power_mw: must not be negative")
		case p.GetTotalPowerMw() < 0:
			return invalid("node_power.total_power_mw: must not be negative")
		case p.GetReadAt() == nil:
			return invalid("node_power.read_at: required")
		}
		if err := checkTime("node_power.read_at", p.GetReadAt()); err != nil {
			return err
		}
	}

	seen := make(map[string]struct{}, len(req.GetSamples()))
	for i, sm := range req.GetSamples() {
		uuid := sm.GetUuid()
		if uuid == "" {
			return invalid("samples[%d].uuid: required", i)
		}
		if _, dup := seen[uuid]; dup {
			return invalid("gpu %s: sampled twice", uuid)
		}
		seen[uuid] = struct{}{}
		if err := checkPercent("gpu "+uuid+": utilization_pct", sm.GetUtilizationPct()); err != nil {
			return err
		}
		if err := checkClass("gpu "+uuid+": workload_class", sm.GetWorkloadClass()); err != nil {
			return err
		}
	}
	return nil
}

func validateSupplyReading(r *inventoryv1.SupplyReading) error {
	if r == nil {
		return invalid("reading: required")
	}
	if err := checkTime("reading.read_at", r.GetReadAt()); err != nil {
		return err
	}
	if err := checkTime("reading.site_time", r.GetSiteTime()); err != nil {
		return err
	}
	switch {
	case r.GetOutsideBudgetMw() < 0:
		return invalid("reading.outside_budget_mw: must not be negative")
	case (r.OutsideBudgetId == nil) != (r.OutsideBudgetMw == nil):
		return invalid("reading.outside_budget_id and reading.outside_budget_mw: both or neither")
	}
	if r.GetError() != "" {
		// A failed read has no numbers but the budget from outside; any
		// others that were sent are not stored.
		return nil
	}

	switch {
	case math.IsNaN(r.GetUsableWh()) || math.IsInf(r.GetUsableWh(), 0) || r.GetUsableWh() < 0:
		return invalid("reading.usable_wh: must be a number, and not negative")
	case math.IsNaN(r.GetNightNeedWh()) || math.IsInf(r.GetNightNeedWh(), 0) || r.GetNightNeedWh() < 0:
		return invalid("reading.night_need_wh: must be a number, and not negative")
	case r.GetBatteryShareMw() < 0:
		return invalid("reading.battery_share_mw: must not be negative")
	case r.GetBudgetMw() < 0:
		return invalid("reading.budget_mw: must not be negative")
	case r.ConnectionLimitMw != nil && r.GetConnectionLimitMw() <= 0:
		return invalid("reading.connection_limit_mw: must be above zero")
	case r.ConnectionLimitMw != nil && r.OtherLoadMw == nil:
		return invalid("reading.connection_limit_mw: only a meter's reading, one with other_load_mw, has a connection limit")
	case r.GetBudgetRule() != "" && !slices.Contains(_budgetRules, r.GetBudgetRule()):
		return invalid("reading.budget_rule: %q is not one of %q", r.GetBudgetRule(), _budgetRules)
	}

	if err := checkPercent("reading.min_soc_pct", r.GetMinSocPct()); err != nil {
		return err
	}
	if err := checkPercent("reading.max_reserve_pct", r.GetMaxReservePct()); err != nil {
		return err
	}
	for i, inv := range r.GetInverters() {
		field := "reading.inverters[" + strconv.Itoa(i) + "]"
		if inv.GetInverter() == "" {
			return invalid("%s.inverter: required", field)
		}
		if err := checkTime(field+".read_at", inv.GetReadAt()); err != nil {
			return err
		}
		if err := checkTime(field+".site_time", inv.GetSiteTime()); err != nil {
			return err
		}
		if _, ok := inventoryv1.BatteryState_name[int32(inv.GetBatteryState())]; !ok {
			return invalid("%s.battery_state: unknown value %d", field, inv.GetBatteryState())
		}
		for name, v := range map[string]float64{
			"soc_pct":     inv.GetSocPct(),
			"reserve_pct": inv.GetReservePct(),
			"capacity_wh": inv.GetCapacityWh(),
		} {
			if err := checkPercent(field+"."+name, v); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateDecisions(decisions []*inventoryv1.Decision) error {
	for i, d := range decisions {
		field := "decisions[" + strconv.Itoa(i) + "]"
		switch {
		case d.GetGpuUuid() == "":
			return invalid("%s.gpu_uuid: required", field)
		case d.GetReason() == "":
			return invalid("%s.reason: required", field)
		case d.GetNewLimitMw() < 0:
			return invalid("%s.new_limit_mw: must not be negative", field)
		case d.GetSupplyReadingId() < 0:
			return invalid("%s.supply_reading_id: must not be negative", field)
		case (d.GetCluster() == "") != (d.GetNodeName() == ""):
			return invalid("%s: set both cluster and node_name, or neither", field)
		}
		if err := checkTime(field+".decided_at", d.GetDecidedAt()); err != nil {
			return err
		}
		if err := checkClass(field+".workload_class", d.GetWorkloadClass()); err != nil {
			return err
		}
	}
	return nil
}

// validateStatuses rejects a status filter that names no real status.
func validateStatuses(statuses []inventoryv1.RecommendationStatus) error {
	for i, st := range statuses {
		_, known := inventoryv1.RecommendationStatus_name[int32(st)]
		if !known || st == inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_UNSPECIFIED {
			return invalid("statuses[%d]: not a status", i)
		}
	}
	return nil
}

// pageOf checks the paging fields shared by the list methods and turns them
// into a store page of the requested size.
func pageOf(start, end *timestamppb.Timestamp, size int32, token string) (postgres.Page, error) {
	var page postgres.Page

	if err := checkTime("start_time", start); err != nil {
		return page, err
	}
	if err := checkTime("end_time", end); err != nil {
		return page, err
	}
	if start != nil {
		t := start.AsTime()
		page.Start = &t
	}
	if end != nil {
		t := end.AsTime()
		page.End = &t
	}

	switch {
	case size < 0:
		return page, invalid("page_size: must not be negative")
	case size == 0:
		page.Limit = _defaultPageSize
	case size > _maxPageSize:
		page.Limit = _maxPageSize
	default:
		page.Limit = int(size)
	}

	if token != "" {
		cursor, ok := decodePageToken(token)
		if !ok {
			return page, invalid("page_token: not a token from an earlier response")
		}
		page.After = &cursor
	}
	return page, nil
}

// A page token is the time (in microseconds, the precision Postgres keeps)
// and id of the last row of the page before, so a list continues correctly
// while new rows arrive at its head.

func encodePageToken(c postgres.Cursor) string {
	raw := strconv.FormatInt(c.At.UnixMicro(), 10) + "." + strconv.FormatInt(c.ID, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodePageToken(token string) (postgres.Cursor, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return postgres.Cursor{}, false
	}
	microStr, idStr, ok := strings.Cut(string(raw), ".")
	if !ok {
		return postgres.Cursor{}, false
	}
	micro, err := strconv.ParseInt(microStr, 10, 64)
	if err != nil {
		return postgres.Cursor{}, false
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return postgres.Cursor{}, false
	}
	return postgres.Cursor{At: time.UnixMicro(micro), ID: id}, true
}
