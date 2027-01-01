// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package inventory is the site controller's view of the cluster inventory:
// the nodes and GPUs the inventory manager holds, and the three calls the
// control loop makes to it on every tick. Client makes them over gRPC.
//
// All power values are in milliwatts (mW) and energy values in millijoules (mJ),
// matching NVML. Convert to watts only for human-readable display.
package inventory

import (
	"context"
	"time"

	"github.com/baazhq/wattplane/internal/site"
)

// NodeStatus represents whether a node is actively reporting samples.
type NodeStatus string

// Node statuses.
const (
	// NodeLive means the node's agent is reporting.
	NodeLive NodeStatus = "live"
	// NodeStale means the node has stopped reporting; its last limits are
	// assumed still in force.
	NodeStale NodeStatus = "stale"
)

// ClusterSnapshot is the full cluster view read by the Decision loop on each tick.
type ClusterSnapshot struct {
	CapturedAt time.Time `json:"captured_at"`
	Nodes      []Node    `json:"nodes"`
	// Settings is the controller settings stored in the inventory, read
	// with every snapshot.
	Settings Settings `json:"-"`
	// OutsideBudget is the budget from outside in force when the snapshot
	// was taken. Nil if none is.
	OutsideBudget *OutsideBudget `json:"-"`
}

// OutsideBudget is a power budget a system outside WattPlane handed to the
// inventory manager: what all of compute may use, every server's base
// power plus its GPUs, until a time.
type OutsideBudget struct {
	ID         int64     `json:"id"`
	BudgetMW   int64     `json:"budget_mw"`
	ReceivedAt time.Time `json:"received_at"`
	ValidUntil time.Time `json:"valid_until"`
	Source     string    `json:"source,omitempty"`
}

// Settings is the controller's settings as stored in the inventory. A zero
// duration or a nil pointer means none is stored: the controller keeps the
// value it was started with.
type Settings struct {
	PollInterval     time.Duration
	SupplyStaleAfter time.Duration
	InverterTimeout  time.Duration
	RaiseCooldown    *time.Duration
	MarginMW         *int64
	MinRaiseMW       *int64
	// SafeLimitMW is the site's safe limit, fitted into the range each GPU
	// accepts. Zero means each GPU's own safe limit.
	SafeLimitMW int64
	// BatteryUntil is the time of day on the site's clock, written HH:MM,
	// from which the sun alone carries the fleet's full draw. Empty means
	// none is stored: the battery is not paced.
	BatteryUntil string
	// HoldLimitMW is one limit to hold on every GPU, fitted into the range
	// each accepts, whatever the supply is. Nil means none is stored:
	// limits follow the supply.
	HoldLimitMW *int64
	// ReserveMarginPct is how many points of charge above the reserve the
	// plan leaves in the batteries when it paces them.
	ReserveMarginPct *float64
	// ReadyBy is the time of day on the site's clock, written HH:MM, by
	// which the batteries should hold the energy for the coming night.
	// Empty means none is stored: there is no rule for the day.
	ReadyBy string
	// NightAllowancePct is extra energy counted for the night, in percent.
	NightAllowancePct *float64
	// IdleRelease says whether idle GPUs give up their power.
	IdleRelease *bool
	// IdleBelowPct is the use, in percent, below which a GPU is idle.
	IdleBelowPct *float64
	// IdleAfter is how long a GPU must stay idle before it gives up its
	// power.
	IdleAfter *time.Duration
	// OutsideBudgetRequired says whether every GPU goes to its safe limit
	// while no budget from outside is in force.
	OutsideBudgetRequired *bool
	// ConnectionLimitMW is the ceiling of the site's grid connection: the
	// most compute and the other load may draw together. Nil means none is
	// stored. It is used on a meter's reading only.
	ConnectionLimitMW *int64
	// SiteSource is what the open site follows: "simulation", "live", or
	// empty when none is stored, which is a simulation. SitePlace is a
	// live site's kind of place, empty when none is stored.
	SiteSource string
	SitePlace  string
	// What a person typed about a live site, laid over what evcc gives:
	// the inverter's rating, the battery's reserve, its size, used only
	// when evcc gives none, and the most it can give at once. Each is nil
	// when none is stored, and on a simulated site.
	SiteRatedACMW             *int64
	SiteBatteryReservePct     *float64
	SiteBatteryCapacityWh     *float64
	SiteBatteryMaxDischargeMW *int64
	// Where a real site's power is read, the address of its evcc
	// (site.evcc_url), and the time zone it keeps its clock in
	// (site.time_zone). Empty when none is stored, and on a simulated
	// site.
	SiteEvccURL  string
	SiteTimeZone string
}

// Budget is what the controller worked out it can hand out on one tick
// when it paces the battery or a budget from outside caps the supply,
// stored with the tick's supply reading.
type Budget struct {
	// UsableWh is the batteries' energy above their reserve and the
	// reserve margin.
	UsableWh float64 `json:"usable_wh"`
	// BatteryShareMW is the battery power counted on this tick.
	BatteryShareMW int64 `json:"battery_share_mw"`
	// BudgetMW is what the plan hands out, before the margin comes off.
	BudgetMW int64 `json:"budget_mw"`
	// Rule names what set the budget: RuleSupply, RuleBatteryPaced,
	// RuleNightSaving, RuleHeld, RuleOutside, RuleOutsideMissing or
	// RuleConnectionLimitMissing. Under RuleHeld, RuleOutsideMissing and
	// RuleConnectionLimitMissing no budget is worked out, and the numbers
	// above are not stored.
	Rule string `json:"budget_rule"`
	// SiteRule is, under RuleOutside, the rule of the site's own budget
	// that the budget from outside was lower than, or that ran with it
	// while a held limit was set aside. Empty if the site
	// worked none out, because the battery is not paced: UsableWh and
	// BatteryShareMW are not stored then.
	SiteRule string `json:"site_rule,omitempty"`
	// NightNeedWh is the energy the batteries should hold for the night
	// the plan was looking at. Nil unless a time to be ready by is stored.
	NightNeedWh *float64 `json:"night_need_wh,omitempty"`
}

// The rules that set a budget.
const (
	// RuleSupply means the battery's whole discharge power was counted.
	RuleSupply = "supply"
	// RuleBatteryPaced means the battery's share was held below its
	// discharge power to make its energy last.
	RuleBatteryPaced = "battery_paced"
	// RuleNightSaving means the batteries held less than the coming night
	// needs, so part of the sun was left for them, or the night's share
	// was cut.
	RuleNightSaving = "night_saving"
	// RuleHeld means one limit was held on every GPU: nothing was handed
	// out, so there is no budget.
	RuleHeld = "held"
	// RuleOutside means a budget from outside was lower than what the
	// site's own supply allowed: the budget is that one.
	RuleOutside = "outside"
	// RuleOutsideMissing means a budget from outside is required and none
	// was in force: nothing was handed out, so there is no budget.
	RuleOutsideMissing = "outside_missing"
	// RuleConnectionLimitMissing means the reading is a meter's and no
	// connection limit is stored: what the connection can carry is not
	// known, so nothing was handed out and there is no budget.
	RuleConnectionLimitMissing = "connection_limit_missing"
)

// Class says how the work on a GPU takes a lower power limit.
type Class string

// Workload classes. The zero value means no agent has reported one.
const (
	// ClassFirm work keeps its power: its GPU is lowered last and raised
	// first.
	ClassFirm Class = "firm"
	// ClassFlexible work gives way: its GPU is lowered first and raised
	// last.
	ClassFlexible Class = "flexible"
)

// Node represents one GPU server in the cluster.
type Node struct {
	// Cluster and Name together identify the node.
	Cluster     string     `json:"cluster"`
	Name        string     `json:"name"`
	Status      NodeStatus `json:"status"`
	LastSeen    time.Time  `json:"last_seen,omitempty"`
	BasePowerMW int64      `json:"base_power_mw"`
	GPUs        []GPU      `json:"gpus"`
}

// GPU represents one physical GPU and its static bounds + live state.
type GPU struct {
	// Identity
	UUID     string `json:"uuid"`
	Model    string `json:"model"`
	PCIBusID string `json:"pci_bus_id,omitempty"`

	// Power bounds (static, from Register)
	MinLimitMW     int64 `json:"min_limit_mw"`
	MaxLimitMW     int64 `json:"max_limit_mw"`
	DefaultLimitMW int64 `json:"default_limit_mw"`
	SafeLimitMW    int64 `json:"safe_limit_mw"`

	// Power state (live, from Sample/Change)
	EnforcedLimitMW int64 `json:"enforced_limit_mw"`
	// DesiredLimitMW is the limit the controller last decided for the GPU.
	// Zero if it has decided none yet.
	DesiredLimitMW int64  `json:"desired_limit_mw"`
	LimitOwner     string `json:"limit_owner,omitempty"`
	PowerDrawMW    int64  `json:"power_draw_mw"`

	// Thermal and telemetry
	SlowdownTempC  int     `json:"slowdown_temp_c,omitempty"`
	GPUTempC       int     `json:"gpu_temp_c,omitempty"`
	MemTempC       int     `json:"mem_temp_c,omitempty"`
	UtilizationPct float64 `json:"utilization_pct,omitempty"`
	EnergyMJ       uint64  `json:"energy_mj,omitempty"`

	// Workload metadata
	// Class is the class of the work on the GPU, from its latest sample.
	Class  Class  `json:"class,omitempty"`
	PodUID string `json:"pod_uid,omitempty"`
	// Namespace and Pod are the pod using the GPU, from its latest
	// sample. Both empty if no pod is.
	Namespace string `json:"namespace,omitempty"`
	Pod       string `json:"pod,omitempty"`
}

// EffectiveSafeLimitMW returns SafeLimitMW if set, otherwise MinLimitMW.
func (g GPU) EffectiveSafeLimitMW() int64 {
	if g.SafeLimitMW > 0 {
		return g.SafeLimitMW
	}
	return g.MinLimitMW
}

// CurrentLimitMW is the limit the GPU has as far as the controller is
// concerned: the one it last decided, or, if it has decided none, the one
// the GPU enforces. The agent takes up to a report interval to set a
// decided limit, and in recommend mode never sets it, so the enforced limit
// alone would make the controller decide the same change on every tick.
func (g GPU) CurrentLimitMW() int64 {
	if g.DesiredLimitMW > 0 {
		return g.DesiredLimitMW
	}
	return g.EnforcedLimitMW
}

// Decision records one per-GPU power limit change chosen by the Decision loop.
type Decision struct {
	Time    time.Time `json:"time"`
	Cluster string    `json:"cluster"`
	Node    string    `json:"node"`
	GPUUUID string    `json:"gpu_uuid"`
	// Class is the class of the work on the GPU when the decision was made.
	Class           Class  `json:"class,omitempty"`
	OldLimitMW      int64  `json:"old_limit_mw"`
	NewLimitMW      int64  `json:"new_limit_mw"`
	Reason          string `json:"reason"`
	AvailableSiteMW int64  `json:"available_site_mw"`
	Stale           bool   `json:"stale"`
}

// Store is what the control loop needs from the cluster inventory, once per
// tick: the snapshot first, then the reading, then the decisions.
type Store interface {
	// RecordSupply stores the tick's supply reading, or readErr if the
	// read failed, and tells the inventory that the controller is alive,
	// which keeps the limits handed to agents in force. It returns the id
	// given to the reading. budget is what the controller worked out from
	// the reading, or nil if it worked nothing out: the battery is not
	// paced and no budget from outside is the lower figure. A meter's
	// reading always has one: under RuleSupply it is the connection limit
	// less the other load. outside is
	// the budget from outside in force on the tick, or nil; it is stored
	// with a failed read too.
	RecordSupply(ctx context.Context, at time.Time, supply site.Supply, budget *Budget, outside *OutsideBudget, readErr error) (int64, error)
	// Snapshot returns every node and GPU, with the controller's settings
	// and the budget from outside in force.
	Snapshot(ctx context.Context) (ClusterSnapshot, error)
	// RecordDecisions stores limit changes and makes each one the limit
	// wanted for its GPU. readingID is the supply reading that caused them.
	RecordDecisions(ctx context.Context, readingID int64, decisions []Decision) error
}

// RunningSettingsReporter is a Store that can also be told the settings
// the controller is running with. The controller reports them when it
// starts and when one changes; a Store without it is told nothing.
type RunningSettingsReporter interface {
	// ReportRunningSettings hands over the value of every controller
	// setting in force, by its key, written the way the settings are
	// stored. It takes the place of the report before it.
	ReportRunningSettings(ctx context.Context, values map[string]string) error
}
