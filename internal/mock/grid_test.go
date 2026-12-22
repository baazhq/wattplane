// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock_test

import (
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/mock"
)

// gridReplay is a grid replay of a day with nothing else on the
// connection, an hour of site time to a step, from startHour.
func gridReplay(t *testing.T, grid mock.Grid, startHour int) *mock.Replay {
	t.Helper()
	trace, err := mock.NoOtherLoad("2026-12-18")
	if err != nil {
		t.Fatal(err)
	}
	r, err := mock.NewReplay(mock.ReplayConfig{
		Kind: mock.KindGrid, Trace: trace, Speed: 4 * 3600, Start: time.Duration(startHour) * time.Hour, Loop: true, Grid: grid, Unit: 1,
	})
	if err != nil {
		t.Fatalf("NewReplay: %v", err)
	}
	return r
}

func TestGridReplayServesAMeterAndTheSiteClock(t *testing.T) {
	r := gridReplay(t, mock.Grid{ConnectionLimitW: 3000}, 9)
	r.SetLoad(2600)
	addr := freeAddr(t)
	if err := r.Start(addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop() })
	c, err := sunspec.Dial(addr, 1, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	if _, err := sunspec.ReadDevice(c); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("read before the first step: %v, want the device busy", err)
	}
	r.Step()

	dev, err := sunspec.ReadDevice(c)
	if err != nil {
		t.Fatalf("read device: %v", err)
	}
	// A meter in place of the inverter models.
	for _, id := range []int{103, 120, 124} {
		if dev.Model(id) != nil {
			t.Errorf("the grid replay serves inverter model %d", id)
		}
	}
	if dev.Model(203) == nil {
		t.Fatal("the grid replay serves no meter model 203")
	}
	if got := sunspec.LayoutFor(dev).Name; got != "meter" {
		t.Errorf("layout chosen for the device: %q, want the meter's", got)
	}
	got, err := sunspec.NewSiteReader(c).Read(t.Context())
	if err != nil {
		t.Fatalf("site reading: %v", err)
	}
	if !got.Meter || got.OtherLoadW != 0 {
		t.Errorf("reading: %+v, want a meter's with no other load", got)
	}
	// The meter does not see compute, and has no solar or battery numbers.
	if got.LoadW != 0 || got.PVW != 0 || got.BatteryW != 0 || got.RatedACW != 0 || got.CapacityWh != 0 || got.BatteryState != 0 {
		t.Errorf("reading: %+v, want every solar and battery number zero", got)
	}
	// The site's clock: one hour's step from 09:00 UTC on the day.
	if want := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC); !got.SiteTime.Equal(want) {
		t.Errorf("SiteTime = %s, want %s", got.SiteTime, want)
	}
	// The ceiling is not the meter's to know.
	if got.ConnectionLimitW != 0 || got.AvailableNowW() != 0 {
		t.Errorf("reading: ceiling %v, available %v; want none until the settings give the ceiling", got.ConnectionLimitW, got.AvailableNowW())
	}
	got.ConnectionLimitW = 3000
	if got.AvailableNowW() != 3000 {
		t.Errorf("under 3,000 W with nothing else on the connection: %v W available, want 3000", got.AvailableNowW())
	}

	st := r.State()
	if st.OtherLoadW != 0 || st.LoadW != 2600 || st.OutputW != 2600 || st.Dark {
		t.Errorf("state: %+v, want compute served whatever the ceiling", st)
	}
}

func TestNewReplayRefusesTheWrongTraceForItsKind(t *testing.T) {
	sun := hourlyTrace(t, map[int]float64{12: 1})
	load, err := mock.NoOtherLoad("2026-12-18")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		cfg  mock.ReplayConfig
		want string
	}{
		{"grid with a day of sun", mock.ReplayConfig{Kind: mock.KindGrid, Trace: sun, Speed: 1}, "day of sun"},
		{"solar with a day of other load", mock.ReplayConfig{Trace: load, Speed: 1, Site: testSite(50)}, "day of other load"},
		{"unknown kind", mock.ReplayConfig{Kind: "wind", Trace: sun, Speed: 1, Site: testSite(50)}, "kind"},
		{"grid scaled by day", mock.ReplayConfig{Kind: mock.KindGrid, Trace: load, Speed: 1, DayScalePct: []float64{50}}, "day_scale_pct"},
		{"negative ceiling", mock.ReplayConfig{Kind: mock.KindGrid, Trace: load, Speed: 1, Grid: mock.Grid{ConnectionLimitW: -1}}, "connection_limit_w"},
		{"peak not a number", mock.ReplayConfig{Kind: mock.KindGrid, Trace: load, Speed: 1, Grid: mock.Grid{OtherLoadPeakW: math.NaN()}}, "other_load_peak_w"},
	} {
		if _, err := mock.NewReplay(tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one naming %q", tc.name, err, tc.want)
		}
	}
}

func TestSimPlaysAGridConnectionOverHTTP(t *testing.T) {
	site := kindSite()
	ts := newTestSim(t, &site, t.TempDir())
	ts.sim.SetLoad(3300)

	// A grid replay needs no trace: the day has nothing else on the
	// connection.
	var st map[string]any
	if code := ts.call(http.MethodPost, "/replay", map[string]any{
		"kind": "grid", "speed": 144, "start": "09:00", "site": map[string]any{"connection_limit_w": 3000},
	}, &st); code != http.StatusOK {
		t.Fatalf("POST /replay kind grid: %d %v", code, st)
	}
	if st["running"] != true || st["kind"] != "grid" || st["connection_limit_w"] != 3000.0 || st["other_load_w"] != 0.0 ||
		st["left_for_compute_w"] != 3000.0 || st["load_w"] != 3300.0 || st["over_limit"] != true {
		t.Errorf("state: %v, want a grid site under 3,000 W with nothing else on it, 3,000 W left and compute over it at 3,300 W", st)
	}
	trace, _ := st["trace"].(map[string]any)
	if trace["name"] != "" || trace["clock"] != "+00:00" || !strings.Contains(trace["source"].(string), "nothing else on the connection") {
		t.Errorf("trace: %v, want the day with nothing else on the connection, on a UTC clock", trace)
	}
	ts.sim.SetLoad(2900)
	ts.sim.Replay().Step()
	ts.call(http.MethodGet, "/state", nil, &st)
	if st["over_limit"] != false || st["load_w"] != 2900.0 {
		t.Errorf("state with compute at 2,900 W: %v, want it under the limit", st)
	}

	// With no ceiling given the state says the other load and no more.
	st = nil
	if code := ts.call(http.MethodPost, "/replay", map[string]any{"kind": "grid"}, &st); code != http.StatusOK {
		t.Fatalf("POST /replay kind grid with no site: %d %v", code, st)
	}
	for _, key := range []string{"connection_limit_w", "left_for_compute_w", "over_limit"} {
		if _, ok := st[key]; ok {
			t.Errorf("state with no ceiling has %s: %v", key, st)
		}
	}
	if st["other_load_w"] != 0.0 {
		t.Errorf("state with no ceiling: %v, want the other load", st)
	}

	// A solar replay still says its kind, and a fixed limit is not played
	// on a grid site.
	var bad map[string]any
	if code := ts.call(http.MethodPost, "/hold", map[string]any{"kind": "grid", "gpus": 8, "min_w": 100, "max_w": 350}, &bad); code != http.StatusBadRequest {
		t.Errorf("POST /hold kind grid: %d %v, want 400", code, bad)
	}
	if code := ts.call(http.MethodPost, "/replay", map[string]any{"kind": "wind"}, &bad); code != http.StatusBadRequest {
		t.Errorf("POST /replay kind wind: %d %v, want 400", code, bad)
	}
	// A refused request stops nothing.
	ts.call(http.MethodGet, "/state", nil, &st)
	if st["running"] != true || st["kind"] != "grid" {
		t.Errorf("state after refused requests: %v, want the grid replay still running", st)
	}
}

func TestSimPlaysAGridConnectionWithNoSiteConfigured(t *testing.T) {
	ts := newTestSim(t, nil, t.TempDir())
	var st map[string]any
	if code := ts.call(http.MethodPost, "/replay", map[string]any{"kind": "grid", "site": map[string]any{"connection_limit_w": 5000}}, &st); code != http.StatusOK {
		t.Fatalf("POST /replay kind grid: %d %v, want it played: a grid replay simulates no inverter", code, st)
	}
	if st["kind"] != "grid" || st["left_for_compute_w"] != 5000.0 {
		t.Errorf("state: %v", st)
	}
}
