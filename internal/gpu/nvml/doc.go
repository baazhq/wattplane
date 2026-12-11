// Package nvml reads and sets GPU power limits through NVML, the library of
// the NVIDIA driver (libnvidia-ml.so.1). It is the node agent's write path:
// the DCGM exporter the agent reads from cannot set anything.
//
// NVML is loaded at run time and needs cgo. A program built without cgo
// still compiles, and Open then returns an error.
package nvml

// Options says how to load and address NVML.
type Options struct {
	// LibraryPath is the path of libnvidia-ml.so.1. Empty means the dynamic
	// loader's search path.
	LibraryPath string
	// MatchByIndex addresses a GPU by its index when NVML does not know its
	// UUID. It is for a development cluster whose mock NVML and fake DCGM
	// exporter give the same GPU different UUIDs. Never set it on a real
	// node: there the UUIDs agree, and a mismatch means the wrong GPU.
	MatchByIndex bool
}
