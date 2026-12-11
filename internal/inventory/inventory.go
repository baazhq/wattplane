// Package inventory defines the cluster-level inventory contract between the
// Site Controller's Decision loop and the external Inventory/Node Agent layer.
//
// All power values are in milliwatts (mW) and energy values in millijoules (mJ),
// matching NVML. Convert to watts only for human-readable display.
package inventory

import (
	"context"
	"time"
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
	CapturedAt time.Time `json:"captured_at" yaml:"-"`
	Nodes      []Node    `json:"nodes" yaml:"nodes"`
}

// Node represents one GPU server in the cluster.
type Node struct {
	Name        string     `json:"name" yaml:"name"`
	Status      NodeStatus `json:"status" yaml:"status"`
	LastSeen    time.Time  `json:"last_seen,omitempty" yaml:"last_seen,omitempty"`
	BasePowerMW int64      `json:"base_power_mw" yaml:"base_power_mw"`
	GPUs        []GPU      `json:"gpus" yaml:"gpus"`
}

// GPU represents one physical GPU and its static bounds + live state.
type GPU struct {
	// Identity
	UUID     string `json:"uuid" yaml:"uuid"`
	Model    string `json:"model" yaml:"model"`
	PCIBusID string `json:"pci_bus_id,omitempty" yaml:"pci_bus_id,omitempty"`

	// Power bounds (static, from Register)
	MinLimitMW     int64 `json:"min_limit_mw" yaml:"min_limit_mw"`
	MaxLimitMW     int64 `json:"max_limit_mw" yaml:"max_limit_mw"`
	DefaultLimitMW int64 `json:"default_limit_mw" yaml:"default_limit_mw"`
	SafeLimitMW    int64 `json:"safe_limit_mw" yaml:"safe_limit_mw"`

	// Power state (live, from Sample/Change)
	EnforcedLimitMW int64  `json:"enforced_limit_mw" yaml:"enforced_limit_mw"`
	LimitOwner      string `json:"limit_owner,omitempty" yaml:"limit_owner,omitempty"`
	PowerDrawMW     int64  `json:"power_draw_mw" yaml:"power_draw_mw"`

	// Thermal & telemetry (for Phase 1 / later use cases)
	SlowdownTempC  int     `json:"slowdown_temp_c,omitempty" yaml:"slowdown_temp_c,omitempty"`
	GPUTempC       int     `json:"gpu_temp_c,omitempty" yaml:"gpu_temp_c,omitempty"`
	MemTempC       int     `json:"mem_temp_c,omitempty" yaml:"mem_temp_c,omitempty"`
	UtilizationPct float64 `json:"utilization_pct,omitempty" yaml:"utilization_pct,omitempty"`
	EnergyMJ       uint64  `json:"energy_mj,omitempty" yaml:"energy_mj,omitempty"`

	// Workload metadata (from kubelet PodResources + labels)
	WorkloadType string `json:"workload_type,omitempty" yaml:"workload_type,omitempty"`
	Priority     string `json:"priority,omitempty" yaml:"priority,omitempty"`
	PodUID       string `json:"pod_uid,omitempty" yaml:"pod_uid,omitempty"`
	Namespace    string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
}

// EffectiveSafeLimitMW returns SafeLimitMW if set, otherwise MinLimitMW.
func (g GPU) EffectiveSafeLimitMW() int64 {
	if g.SafeLimitMW > 0 {
		return g.SafeLimitMW
	}
	return g.MinLimitMW
}

// Decision records one per-GPU power limit change chosen by the Decision loop.
type Decision struct {
	Time            time.Time `json:"time"`
	Node            string    `json:"node"`
	GPUUUID         string    `json:"gpu_uuid"`
	OldLimitMW      int64     `json:"old_limit_mw"`
	NewLimitMW      int64     `json:"new_limit_mw"`
	Reason          string    `json:"reason"`
	AvailableSiteMW int64     `json:"available_site_mw"`
	Stale           bool      `json:"stale"`
}

// Store is the boundary between the Decision loop and the cluster Inventory.
type Store interface {
	Snapshot(ctx context.Context) (ClusterSnapshot, error)
	ApplyDecisions(ctx context.Context, decisions []Decision) error
}
