// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

//go:build !cgo

package nvml

import (
	"context"
	"errors"

	"github.com/baazhq/wattplane/internal/gpu"
)

var _ gpu.Driver = (*Lib)(nil)

var errNoCgo = errors.New("NVML is not available: the program was built without cgo")

// Lib is NVML. Without cgo there is none.
type Lib struct{}

// Open returns an error: NVML needs cgo.
func Open(Options) (*Lib, error) { return nil, errNoCgo }

// Close does nothing.
func (*Lib) Close() error { return nil }

// Limits implements gpu.Driver.
func (*Lib) Limits(context.Context, gpu.ID) (gpu.Limits, error) { return gpu.Limits{}, errNoCgo }

// SetLimit implements gpu.Driver.
func (*Lib) SetLimit(context.Context, gpu.ID, int64) error { return errNoCgo }

// RestoreDefaults returns an error: NVML needs cgo.
func (*Lib) RestoreDefaults(context.Context) ([]Restored, error) { return nil, errNoCgo }
