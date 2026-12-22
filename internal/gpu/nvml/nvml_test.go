// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

//go:build cgo

package nvml

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock"

	"github.com/baazhq/wattplane/internal/gpu"
)

// fakeGPU is an NVML device with a power limit that can be set.
func fakeGPU(enforcedMW *uint32) *mock.Device {
	return &mock.Device{
		GetPowerManagementLimitConstraintsFunc: func() (uint32, uint32, nvml.Return) {
			return 100_000, 350_000, nvml.SUCCESS
		},
		GetPowerManagementDefaultLimitFunc: func() (uint32, nvml.Return) { return 350_000, nvml.SUCCESS },
		GetEnforcedPowerLimitFunc:          func() (uint32, nvml.Return) { return *enforcedMW, nvml.SUCCESS },
		SetPowerManagementLimitFunc: func(mw uint32) nvml.Return {
			if mw < 100_000 || mw > 350_000 {
				return nvml.ERROR_INVALID_ARGUMENT
			}
			*enforcedMW = mw
			return nvml.SUCCESS
		},
	}
}

// fakeNVML is NVML with one GPU, known by UUID "GPU-real" and index 0.
func fakeNVML(dev nvml.Device) *mock.Interface {
	return &mock.Interface{
		InitFunc:     func() nvml.Return { return nvml.SUCCESS },
		ShutdownFunc: func() nvml.Return { return nvml.SUCCESS },
		DeviceGetHandleByUUIDFunc: func(uuid string) (nvml.Device, nvml.Return) {
			if uuid != "GPU-real" {
				return nil, nvml.ERROR_NOT_FOUND
			}
			return dev, nvml.SUCCESS
		},
		DeviceGetHandleByIndexFunc: func(index int) (nvml.Device, nvml.Return) {
			if index != 0 {
				return nil, nvml.ERROR_INVALID_ARGUMENT
			}
			return dev, nvml.SUCCESS
		},
	}
}

func TestLimitsAndSetLimit(t *testing.T) {
	enforced := uint32(350_000)
	lib, err := open(fakeNVML(fakeGPU(&enforced)), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	ctx := context.Background()
	id := gpu.ID{UUID: "GPU-real", Index: 0}

	got, err := lib.Limits(ctx, id)
	if err != nil {
		t.Fatalf("limits: %v", err)
	}
	if want := (gpu.Limits{MinMW: 100_000, MaxMW: 350_000, DefaultMW: 350_000, EnforcedMW: 350_000}); got != want {
		t.Errorf("limits: got %+v, want %+v", got, want)
	}

	if err := lib.SetLimit(ctx, id, 200_000); err != nil {
		t.Fatalf("set: %v", err)
	}
	if got, _ := lib.Limits(ctx, id); got.EnforcedMW != 200_000 {
		t.Errorf("enforced after the set: got %d, want 200000", got.EnforcedMW)
	}

	if err := lib.SetLimit(ctx, id, 50_000); !errors.Is(err, nvml.ERROR_INVALID_ARGUMENT) {
		t.Errorf("set below the range: got %v, want the driver's refusal", err)
	}
	if err := lib.SetLimit(ctx, id, 0); err == nil {
		t.Error("set to zero: got no error")
	}
	if err := lib.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
}

func TestUnknownUUIDFallsBackToIndexOnlyWhenAsked(t *testing.T) {
	enforced := uint32(350_000)
	ctx := context.Background()
	fake := gpu.ID{UUID: "GPU-fake", Index: 0}

	strict, err := open(fakeNVML(fakeGPU(&enforced)), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := strict.SetLimit(ctx, fake, 200_000); !errors.Is(err, nvml.ERROR_NOT_FOUND) {
		t.Errorf("without MatchByIndex: got %v, want not found", err)
	}
	if enforced != 350_000 {
		t.Errorf("the limit changed to %d on a GPU that was not found", enforced)
	}

	loose, err := open(fakeNVML(fakeGPU(&enforced)), Options{MatchByIndex: true})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := loose.SetLimit(ctx, fake, 200_000); err != nil {
		t.Fatalf("with MatchByIndex: %v", err)
	}
	if enforced != 200_000 {
		t.Errorf("enforced: got %d, want 200000", enforced)
	}
	if err := loose.SetLimit(ctx, gpu.ID{UUID: "GPU-fake", Index: 7}, 200_000); err == nil {
		t.Error("an index NVML does not have: got no error")
	}
}

func TestReturnCodesBecomeErrors(t *testing.T) {
	ctx := context.Background()
	id := gpu.ID{UUID: "GPU-real"}

	enforced := uint32(350_000)
	noLimits := fakeGPU(&enforced)
	noLimits.GetPowerManagementLimitConstraintsFunc = func() (uint32, uint32, nvml.Return) {
		return 0, 0, nvml.ERROR_NOT_SUPPORTED
	}
	lib, err := open(fakeNVML(noLimits), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := lib.Limits(ctx, id); !errors.Is(err, gpu.ErrLimitNotSupported) {
		t.Errorf("a GPU without power limits: got %v, want ErrLimitNotSupported", err)
	}

	notRoot := fakeGPU(&enforced)
	notRoot.SetPowerManagementLimitFunc = func(uint32) nvml.Return { return nvml.ERROR_NO_PERMISSION }
	lib, err = open(fakeNVML(notRoot), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := lib.SetLimit(ctx, id, 200_000); err == nil || !strings.Contains(err.Error(), "root") {
		t.Errorf("a set without permission: got %v, want an error that names root", err)
	}

	// Older drivers have no enforced limit; the management limit stands in.
	old := fakeGPU(&enforced)
	old.GetEnforcedPowerLimitFunc = func() (uint32, nvml.Return) { return 0, nvml.ERROR_NOT_SUPPORTED }
	old.GetPowerManagementLimitFunc = func() (uint32, nvml.Return) { return 275_000, nvml.SUCCESS }
	lib, err = open(fakeNVML(old), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got, err := lib.Limits(ctx, id); err != nil || got.EnforcedMW != 275_000 {
		t.Errorf("an old driver: got %+v, %v; want enforced 275000", got, err)
	}
}

func TestOpenFailsWhenNVMLDoes(t *testing.T) {
	api := &mock.Interface{InitFunc: func() nvml.Return { return nvml.ERROR_LIBRARY_NOT_FOUND }}
	if _, err := open(api, Options{}); !errors.Is(err, nvml.ERROR_LIBRARY_NOT_FOUND) {
		t.Errorf("got %v, want library not found", err)
	}
}

// TestAgainstALibrary runs against a real libnvidia-ml.so.1, such as the one
// NVIDIA's nvml-mock builds. It is skipped unless
// WATTPLANE_TEST_NVML_LIBRARY names the library. It sets the power limit of
// GPU 0, so never point it at a GPU that is in use.
func TestAgainstALibrary(t *testing.T) {
	path := os.Getenv("WATTPLANE_TEST_NVML_LIBRARY")
	if path == "" {
		t.Skip("WATTPLANE_TEST_NVML_LIBRARY is not set")
	}
	lib, err := Open(Options{LibraryPath: path, MatchByIndex: true})
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() {
		if err := lib.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}()
	ctx := context.Background()
	// A UUID no NVML has, as the fake GPU operator's exporter reports.
	id := gpu.ID{UUID: "GPU-00000000-not-in-nvml", Index: 0}

	before, err := lib.Limits(ctx, id)
	if err != nil {
		t.Fatalf("limits: %v", err)
	}
	t.Logf("GPU 0: %+v", before)
	if before.MinMW <= 0 || before.MaxMW < before.MinMW {
		t.Fatalf("limit range: got %d to %d", before.MinMW, before.MaxMW)
	}

	want := (before.MinMW + before.MaxMW) / 2
	if err := lib.SetLimit(ctx, id, want); err != nil {
		t.Fatalf("set %d mW: %v", want, err)
	}
	after, err := lib.Limits(ctx, id)
	if err != nil {
		t.Fatalf("limits after the set: %v", err)
	}
	if after.EnforcedMW != want {
		t.Errorf("enforced after the set: got %d, want %d", after.EnforcedMW, want)
	}
	if err := lib.SetLimit(ctx, id, before.MaxMW+1000); err == nil {
		t.Error("set above the range: got no error")
	}
	if err := lib.SetLimit(ctx, id, before.EnforcedMW); err != nil {
		t.Errorf("put the limit back: %v", err)
	}
}

func TestRestoreDefaultsSetsEveryGPUThatIsNotAtItsDefault(t *testing.T) {
	// Three GPUs: one lowered, one at its default, one that refuses.
	limits := []uint32{155_000, 350_000, 200_000}
	var sets []int
	devs := make([]nvml.Device, len(limits))
	for i := range limits {
		devs[i] = &mock.Device{
			GetUUIDFunc:                        func() (string, nvml.Return) { return "GPU-" + string(rune('a'+i)), nvml.SUCCESS },
			GetPowerManagementDefaultLimitFunc: func() (uint32, nvml.Return) { return 350_000, nvml.SUCCESS },
			GetPowerManagementLimitFunc:        func() (uint32, nvml.Return) { return limits[i], nvml.SUCCESS },
			SetPowerManagementLimitFunc: func(mw uint32) nvml.Return {
				if i == 2 {
					return nvml.ERROR_NO_PERMISSION
				}
				limits[i] = mw
				sets = append(sets, i)
				return nvml.SUCCESS
			},
		}
	}
	lib, err := open(&mock.Interface{
		InitFunc:           func() nvml.Return { return nvml.SUCCESS },
		DeviceGetCountFunc: func() (int, nvml.Return) { return len(devs), nvml.SUCCESS },
		DeviceGetHandleByIndexFunc: func(index int) (nvml.Device, nvml.Return) {
			return devs[index], nvml.SUCCESS
		},
	}, Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	got, err := lib.RestoreDefaults(context.Background())
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d GPUs, want 3", len(got))
	}
	if g := got[0]; g.UUID != "GPU-a" || g.WasMW != 155_000 || g.DefaultMW != 350_000 || !g.Changed || g.Err != nil {
		t.Errorf("the lowered GPU: %+v", g)
	}
	if g := got[1]; g.Changed || g.Err != nil || g.DefaultMW != 350_000 {
		t.Errorf("the GPU at its default: %+v", g)
	}
	if g := got[2]; g.Changed || !errors.Is(g.Err, nvml.ERROR_NO_PERMISSION) {
		t.Errorf("the GPU that refuses: %+v", g)
	}
	if len(sets) != 1 || sets[0] != 0 || limits[0] != 350_000 {
		t.Errorf("sets: %v, limits now %v; want only the first GPU set, to 350000", sets, limits)
	}
}
