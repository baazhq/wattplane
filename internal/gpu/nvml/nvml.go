// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

//go:build cgo

package nvml

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/NVIDIA/go-nvml/pkg/nvml"

	"github.com/baazhq/wattplane/internal/gpu"
)

var _ gpu.Driver = (*Lib)(nil)

// Lib is NVML, loaded and initialised.
type Lib struct {
	api  nvml.Interface
	opts Options
	// mu makes the calls for one GPU run together: NVML is safe to call
	// from several goroutines, but a read during a set is of no use.
	mu sync.Mutex
}

// Open loads NVML and initialises it. Close it when done.
func Open(opts Options) (*Lib, error) {
	var libOpts []nvml.LibraryOption
	if opts.LibraryPath != "" {
		libOpts = append(libOpts, nvml.WithLibraryPath(opts.LibraryPath))
	}
	return open(nvml.New(libOpts...), opts)
}

// open initialises api. Loading the library can panic inside go-nvml when
// the library is missing a symbol, so a panic becomes an error.
func open(api nvml.Interface, opts Options) (l *Lib, err error) {
	defer func() {
		if r := recover(); r != nil {
			l, err = nil, fmt.Errorf("load NVML: %v", r)
		}
	}()
	if ret := api.Init(); !errors.Is(ret, nvml.SUCCESS) {
		return nil, fmt.Errorf("initialise NVML: %w", ret)
	}
	return &Lib{api: api, opts: opts}, nil
}

// Close shuts NVML down.
func (l *Lib) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ret := l.api.Shutdown(); !errors.Is(ret, nvml.SUCCESS) {
		return fmt.Errorf("shut NVML down: %w", ret)
	}
	return nil
}

// device finds the NVML handle of a GPU.
func (l *Lib) device(id gpu.ID) (nvml.Device, error) {
	dev, ret := l.api.DeviceGetHandleByUUID(id.UUID)
	if errors.Is(ret, nvml.SUCCESS) {
		return dev, nil
	}
	if !l.opts.MatchByIndex || !errors.Is(ret, nvml.ERROR_NOT_FOUND) && !errors.Is(ret, nvml.ERROR_INVALID_ARGUMENT) {
		return nil, fmt.Errorf("NVML: find GPU %s: %w", id.UUID, ret)
	}
	dev, ret = l.api.DeviceGetHandleByIndex(id.Index)
	if !errors.Is(ret, nvml.SUCCESS) {
		return nil, fmt.Errorf("NVML: find GPU %s by index %d: %w", id.UUID, id.Index, ret)
	}
	return dev, nil
}

// Limits implements gpu.Driver.
func (l *Lib) Limits(_ context.Context, id gpu.ID) (gpu.Limits, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	dev, err := l.device(id)
	if err != nil {
		return gpu.Limits{}, err
	}

	lowest, highest, ret := dev.GetPowerManagementLimitConstraints()
	if err := check(ret, id, "read the limit range"); err != nil {
		return gpu.Limits{}, err
	}
	def, ret := dev.GetPowerManagementDefaultLimit()
	if err := check(ret, id, "read the default limit"); err != nil {
		return gpu.Limits{}, err
	}
	// The enforced limit is the lowest of every limiter on the GPU, the
	// power management limit among them. Older drivers have only the
	// latter.
	enforced, ret := dev.GetEnforcedPowerLimit()
	if errors.Is(ret, nvml.ERROR_NOT_SUPPORTED) || errors.Is(ret, nvml.ERROR_FUNCTION_NOT_FOUND) {
		enforced, ret = dev.GetPowerManagementLimit()
	}
	if err := check(ret, id, "read the enforced limit"); err != nil {
		return gpu.Limits{}, err
	}

	return gpu.Limits{
		MinMW:      int64(lowest),
		MaxMW:      int64(highest),
		DefaultMW:  int64(def),
		EnforcedMW: int64(enforced),
	}, nil
}

// SetLimit implements gpu.Driver. The driver refuses a limit outside the
// GPU's range, and refuses any limit to a process that is not root.
func (l *Lib) SetLimit(_ context.Context, id gpu.ID, limitMW int64) error {
	if limitMW <= 0 || limitMW > math.MaxUint32 {
		return fmt.Errorf("NVML: set GPU %s to %d mW: not a power limit", id.UUID, limitMW)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	dev, err := l.device(id)
	if err != nil {
		return err
	}
	return check(dev.SetPowerManagementLimit(uint32(limitMW)), id, fmt.Sprintf("set the limit to %d mW", limitMW))
}

// RestoreDefaults sets every GPU NVML knows on this server to its default
// limit, the one NVML reports as the default, and says what it did with
// each. It asks nothing but NVML, so it works when nothing else does. The
// error is for NVML not listing its GPUs at all; one GPU's failure is in
// its Restored.
func (l *Lib) RestoreDefaults(_ context.Context) ([]Restored, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	count, ret := l.api.DeviceGetCount()
	if !errors.Is(ret, nvml.SUCCESS) {
		return nil, fmt.Errorf("NVML: count the GPUs: %w", ret)
	}
	out := make([]Restored, count)
	for i := range out {
		out[i] = l.restoreDefault(i)
	}
	return out, nil
}

// restoreDefault sets the GPU at index to its default limit.
func (l *Lib) restoreDefault(index int) Restored {
	r := Restored{Index: index}
	dev, ret := l.api.DeviceGetHandleByIndex(index)
	if !errors.Is(ret, nvml.SUCCESS) {
		r.Err = fmt.Errorf("NVML: find GPU %d: %w", index, ret)
		return r
	}
	if uuid, ret := dev.GetUUID(); errors.Is(ret, nvml.SUCCESS) {
		r.UUID = uuid
	}
	id := gpu.ID{UUID: r.UUID, Index: index}

	def, ret := dev.GetPowerManagementDefaultLimit()
	if r.Err = check(ret, id, "read the default limit"); r.Err != nil {
		return r
	}
	r.DefaultMW = int64(def)
	// Without the limit in force the GPU is set all the same.
	was, ret := dev.GetPowerManagementLimit()
	if errors.Is(ret, nvml.SUCCESS) {
		r.WasMW = int64(was)
		if was == def {
			return r
		}
	}
	r.Err = check(dev.SetPowerManagementLimit(def), id, fmt.Sprintf("set the limit to the default of %d mW", def))
	r.Changed = r.Err == nil
	return r
}

// check turns an NVML return code into an error that says what failed.
func check(ret nvml.Return, id gpu.ID, what string) error {
	switch {
	case errors.Is(ret, nvml.SUCCESS):
		return nil
	case errors.Is(ret, nvml.ERROR_NOT_SUPPORTED):
		return fmt.Errorf("NVML: GPU %s: %s: %w", id.UUID, what, gpu.ErrLimitNotSupported)
	case errors.Is(ret, nvml.ERROR_NO_PERMISSION):
		return fmt.Errorf("NVML: GPU %s: %s: %w (setting a limit needs root)", id.UUID, what, ret)
	default:
		return fmt.Errorf("NVML: GPU %s: %s: %w", id.UUID, what, ret)
	}
}
