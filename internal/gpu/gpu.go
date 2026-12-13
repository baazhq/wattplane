// Package gpu defines how the node agent sees the GPUs of its node. A
// Backend hides where the numbers come from.
//
// Power is in milliwatts (mW) and energy in millijoules (mJ), matching NVML.
package gpu

import (
	"context"
	"errors"
)

// Info is what discovery finds out about one GPU. It changes rarely.
type Info struct {
	// UUID is the NVML UUID, unique across all sites.
	UUID string
	// Index is the NVML index on the node.
	Index       int
	Model       string
	PCIBusID    string
	MemoryBytes int64

	// MinLimitMW and MaxLimitMW are the lowest and highest power limit the
	// GPU accepts.
	MinLimitMW int64
	MaxLimitMW int64
	// DefaultLimitMW is the limit the GPU has after a reboot or driver
	// reload.
	DefaultLimitMW int64
	// SafeLimitMW is the limit the GPU falls to when wattplane cannot see
	// the supply. Zero means MinLimitMW.
	SafeLimitMW int64
}

// Sample is one live reading of one GPU. It carries no temperature: that
// comes from the DCGM exporter, not from the agent.
type Sample struct {
	UUID        string
	PowerDrawMW int64
	// EnforcedLimitMW is the limit the GPU is enforcing now, read back from
	// the GPU.
	EnforcedLimitMW int64
	UtilizationPct  float64
	// EnergyMJ is the GPU's lifetime energy counter.
	EnergyMJ uint64
	// PodNamespace and PodName name the pod using the GPU. Both are empty
	// if no pod is, or if the backend cannot tell.
	PodNamespace string
	PodName      string
}

// Backend reads the GPUs of one node.
type Backend interface {
	// Discover lists every GPU on the node, in index order.
	Discover(ctx context.Context) ([]Info, error)
	// Sample reads every GPU on the node once.
	Sample(ctx context.Context) ([]Sample, error)
}

// LimitSetter is a Backend that can also set the power limit of a GPU.
type LimitSetter interface {
	// SetLimit sets the power limit of one GPU on the node. The next Sample
	// reads back what the GPU then enforces.
	SetLimit(ctx context.Context, uuid string, limitMW int64) error
}

// ErrLimitNotSupported means a GPU's driver neither reports nor accepts a
// power limit for it.
var ErrLimitNotSupported = errors.New("the GPU does not support power limits")

// ID names one GPU to its driver.
type ID struct {
	UUID  string
	Index int
}

// Limits is the power limits of one GPU as its driver reports them.
type Limits struct {
	// MinMW and MaxMW are the lowest and highest limit the GPU accepts.
	MinMW int64
	MaxMW int64
	// DefaultMW is the limit after a reboot or driver reload.
	DefaultMW int64
	// EnforcedMW is the limit the GPU is enforcing now.
	EnforcedMW int64
}

// Driver reads and sets power limits through the GPU driver on the node,
// which is NVML. An error that wraps ErrLimitNotSupported means the GPU has
// no power limit to read or set.
type Driver interface {
	Limits(ctx context.Context, id ID) (Limits, error)
	SetLimit(ctx context.Context, id ID, limitMW int64) error
}
