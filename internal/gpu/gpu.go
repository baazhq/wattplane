// Package gpu defines how the node agent sees the GPUs of its node. A
// Backend hides where the numbers come from.
//
// Power is in milliwatts (mW) and energy in millijoules (mJ), matching NVML.
package gpu

import "context"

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
}

// Backend reads the GPUs of one node.
type Backend interface {
	// Discover lists every GPU on the node, in index order.
	Discover(ctx context.Context) ([]Info, error)
	// Sample reads every GPU on the node once.
	Sample(ctx context.Context) ([]Sample, error)
}
