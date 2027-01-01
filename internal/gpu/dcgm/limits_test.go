// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package dcgm

import (
	"context"
	"errors"
	"testing"

	"github.com/baazhq/wattplane/internal/gpu"
)

// fakeDriver is a gpu.Driver over a map of limits by GPU UUID. A GPU that is
// not in the map does not support power limits.
type fakeDriver struct {
	limits map[string]gpu.Limits
	err    error    // returned by every call when set
	sets   []gpu.ID // the GPU of each SetLimit
}

var _ gpu.Driver = (*fakeDriver)(nil)

func (d *fakeDriver) Limits(_ context.Context, id gpu.ID) (gpu.Limits, error) {
	if d.err != nil {
		return gpu.Limits{}, d.err
	}
	lim, ok := d.limits[id.UUID]
	if !ok {
		return gpu.Limits{}, gpu.ErrLimitNotSupported
	}
	return lim, nil
}

func (d *fakeDriver) SetLimit(_ context.Context, id gpu.ID, limitMW int64) error {
	if d.err != nil {
		return d.err
	}
	lim := d.limits[id.UUID]
	lim.EnforcedMW = limitMW
	d.limits[id.UUID] = lim
	d.sets = append(d.sets, id)
	return nil
}

func TestDriverLimitsReplaceTheTable(t *testing.T) {
	profiles := builtin(t)
	l40s := profiles["NVIDIA-L40S"]
	// The driver knows the first GPU only, and its range starts above the
	// table's safe limit of 100 W.
	driver := &fakeDriver{limits: map[string]gpu.Limits{
		_l40a: {MinMW: 120_000, MaxMW: 330_000, DefaultMW: 320_000, EnforcedMW: 250_000},
	}}
	b := newBackend(t, filePage(t, _fakeOperatorPage), Options{Profiles: profiles, Driver: driver, SimulatePower: true})

	infos, err := b.Discover(context.Background())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	a := infos[0]
	if a.MinLimitMW != 120_000 || a.MaxLimitMW != 330_000 || a.DefaultLimitMW != 320_000 || a.SafeLimitMW != 120_000 {
		t.Errorf("GPU with driver limits: got %+v, want min 120000, max 330000, default 320000, safe 120000", a)
	}
	if !a.LimitsFromDriver || infos[1].LimitsFromDriver {
		t.Errorf("limits from the driver: got %v and %v, want true for the GPU the driver knows and false for the other",
			a.LimitsFromDriver, infos[1].LimitsFromDriver)
	}
	other := infos[1]
	if other.MinLimitMW != l40s.MinLimitMW || other.MaxLimitMW != l40s.MaxLimitMW ||
		other.DefaultLimitMW != l40s.DefaultLimitMW || other.SafeLimitMW != l40s.SafeLimitMW {
		t.Errorf("GPU without driver limits: got %+v, want the table's %+v", other, l40s)
	}

	samples, err := b.Sample(context.Background())
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if got := samples[0].EnforcedLimitMW; got != 250_000 {
		t.Errorf("enforced limit: got %d, want the driver's 250000", got)
	}
	if got := samples[1].EnforcedLimitMW; got != l40s.DefaultLimitMW {
		t.Errorf("enforced limit without driver limits: got %d, want the default %d", got, l40s.DefaultLimitMW)
	}
}

func TestSetLimitGoesThroughTheDriver(t *testing.T) {
	// The second GPU is at 80%, where it would draw well over 150 W.
	driver := &fakeDriver{limits: map[string]gpu.Limits{
		_l40b: {MinMW: 100_000, MaxMW: 350_000, DefaultMW: 350_000, EnforcedMW: 350_000},
	}}
	b := newBackend(t, filePage(t, _fakeOperatorPage), Options{Driver: driver, SimulatePower: true})
	ctx := context.Background()

	if err := b.SetLimit(ctx, _l40b, 150_000); err == nil {
		t.Error("set before any scrape: got no error")
	}
	if _, err := b.Sample(ctx); err != nil {
		t.Fatalf("sample: %v", err)
	}
	if err := b.SetLimit(ctx, "GPU-nobody", 150_000); err == nil {
		t.Error("set on an unknown GPU: got no error")
	}
	if err := b.SetLimit(ctx, _l40b, 150_000); err != nil {
		t.Fatalf("set: %v", err)
	}
	if want := (gpu.ID{UUID: _l40b, Index: 1}); len(driver.sets) != 1 || driver.sets[0] != want {
		t.Errorf("driver sets: got %+v, want one of %+v", driver.sets, want)
	}

	// The simulated draw follows the limit read back from the driver.
	samples, err := b.Sample(ctx)
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if s := samples[1]; s.EnforcedLimitMW != 150_000 || s.PowerDrawMW != 150_000 {
		t.Errorf("after the set: got draw %d under limit %d, want both 150000", s.PowerDrawMW, s.EnforcedLimitMW)
	}
}

func TestSetLimitOnSimulatedPowerWithoutADriver(t *testing.T) {
	b := newBackend(t, filePage(t, _fakeOperatorPage), Options{SimulatePower: true})
	ctx := context.Background()
	if _, err := b.Sample(ctx); err != nil {
		t.Fatalf("sample: %v", err)
	}
	if err := b.SetLimit(ctx, _l40b, 150_000); err != nil {
		t.Fatalf("set: %v", err)
	}
	samples, err := b.Sample(ctx)
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if s := samples[1]; s.EnforcedLimitMW != 150_000 || s.PowerDrawMW != 150_000 {
		t.Errorf("after the set: got draw %d under limit %d, want both 150000", s.PowerDrawMW, s.EnforcedLimitMW)
	}
}

func TestSetLimitWithoutAWritePathIsAnError(t *testing.T) {
	b := newBackend(t, filePage(t, _exporterPage), Options{})
	ctx := context.Background()
	if _, err := b.Sample(ctx); err != nil {
		t.Fatalf("sample: %v", err)
	}
	if err := b.SetLimit(ctx, _h100, 300_000); !errors.Is(err, ErrNoWritePath) {
		t.Errorf("got %v, want ErrNoWritePath", err)
	}
}

func TestDriverReadBackWinsOverTheExporter(t *testing.T) {
	driver := &fakeDriver{limits: map[string]gpu.Limits{
		_h100: {MinMW: 200_000, MaxMW: 700_000, DefaultMW: 700_000, EnforcedMW: 432_000},
	}}
	b := newBackend(t, filePage(t, _exporterPage), Options{Driver: driver})
	samples, err := b.Sample(context.Background())
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if got := samples[0].EnforcedLimitMW; got != 432_000 {
		t.Errorf("enforced limit: got %d, want the driver's 432000", got)
	}
}

func TestDriverFailureIsAnError(t *testing.T) {
	driver := &fakeDriver{err: errors.New("driver gone")}
	b := newBackend(t, filePage(t, _fakeOperatorPage), Options{Driver: driver, SimulatePower: true})
	if _, err := b.Discover(context.Background()); err == nil {
		t.Error("discover: got no error")
	}
	if _, err := b.Sample(context.Background()); err == nil {
		t.Error("sample: got no error")
	}
}
