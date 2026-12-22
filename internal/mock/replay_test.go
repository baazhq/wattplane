// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/mock"
	"github.com/baazhq/wattplane/internal/site"
)

const _sampleDay = "../../testdata/traces/sample-day.csv"

// hourlyTrace writes a trace with one row per hour: the fraction of each
// hour of the day, by hour. Hours not named are dark.
func hourlyTrace(t *testing.T, byHour map[int]float64) *mock.Trace {
	t.Helper()
	var b strings.Builder
	b.WriteString("# source: a test\n# date: 2000-03-20\n# clock: +10:00\n# step_seconds: 3600\n# peak_mw: 1\nt_seconds,pv_fraction\n")
	for h := range 24 {
		fmt.Fprintf(&b, "%d,%g\n", h*3600, byHour[h])
	}
	path := filepath.Join(t.TempDir(), "trace.csv")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	trace, err := mock.LoadTrace(path)
	if err != nil {
		t.Fatalf("load trace: %v", err)
	}
	return trace
}

// testSite is the site of the brief's example config, with the battery at
// startPct.
func testSite(startPct float64) mock.Site {
	return mock.Site{
		RatedACW: 5000,
		PVPeakW:  10000,
		Battery: mock.Battery{
			CapacityWh: 32000, ReservePct: 10, MaxChargeW: 6000, MaxDischargeW: 5000,
			StartSoCPct: startPct, RestartMarginPct: 5,
		},
	}
}

// hourly returns a replay whose every step is one hour of site time,
// starting at the given hour.
func hourly(t *testing.T, trace *mock.Trace, s mock.Site, startHour int) *mock.Replay {
	t.Helper()
	r, err := mock.NewReplay(mock.ReplayConfig{
		Trace: trace,
		Speed: 4 * 3600, // a step is 250 ms
		Start: time.Duration(startHour) * time.Hour,
		Loop:  true,
		Site:  s,
		Unit:  1,
	})
	if err != nil {
		t.Fatalf("new replay: %v", err)
	}
	return r
}

// wantState compares the powers and the battery's energy of a state, to
// within a thousandth.
func wantState(t *testing.T, what string, got mock.DayState, want mock.DayState) {
	t.Helper()
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-3 }
	if !near(got.EnergyWh, want.EnergyWh) || got.Dark != want.Dark ||
		!near(got.PVAvailableW, want.PVAvailableW) || !near(got.PVReportedW, want.PVReportedW) ||
		!near(got.BatteryW, want.BatteryW) || !near(got.LoadW, want.LoadW) || !near(got.OutputW, want.OutputW) {
		t.Errorf("%s:\n got  %+v\n want %+v", what, got, want)
	}
}

func TestReplayChargesTheBatteryWithSpareSun(t *testing.T) {
	trace := hourlyTrace(t, map[int]float64{10: 0.5, 11: 1})
	r := hourly(t, trace, testSite(50), 10)
	r.SetLoad(2000)

	// 5,000 W of sun, 2,000 W of load: the other 3,000 W charge.
	r.Step()
	wantState(t, "half sun", r.State(), mock.DayState{
		EnergyWh: 19000, PVAvailableW: 5000, PVReportedW: 5000, BatteryW: -3000, LoadW: 2000, OutputW: 2000,
	})

	// 10,000 W of sun leave 8,000 W, more than the battery's charge rate
	// of 6,000 W. The array is held back to the 8,000 W that are used.
	r.Step()
	wantState(t, "full sun", r.State(), mock.DayState{
		EnergyWh: 25000, PVAvailableW: 10000, PVReportedW: 8000, BatteryW: -6000, LoadW: 2000, OutputW: 2000,
	})
}

func TestReplayDischargesTheBatteryWhenTheSunIsShort(t *testing.T) {
	trace := hourlyTrace(t, map[int]float64{18: 0.1})
	r := hourly(t, trace, testSite(50), 18)
	r.SetLoad(2000)

	// 1,000 W of sun: the battery makes up 1,000 W.
	r.Step()
	wantState(t, "weak sun", r.State(), mock.DayState{
		EnergyWh: 15000, PVAvailableW: 1000, PVReportedW: 1000, BatteryW: 1000, LoadW: 2000, OutputW: 2000,
	})

	// No sun: the battery carries all of it.
	r.Step()
	wantState(t, "no sun", r.State(), mock.DayState{
		EnergyWh: 13000, BatteryW: 2000, LoadW: 2000, OutputW: 2000,
	})
}

func TestReplayAFullBatteryHidesSpareSun(t *testing.T) {
	trace := hourlyTrace(t, map[int]float64{12: 0.5, 13: 0.5})

	// Full: none of the spare 3,000 W is produced. The inverter reports
	// the 2,000 W the load takes.
	r := hourly(t, trace, testSite(100), 12)
	r.SetLoad(2000)
	r.Step()
	wantState(t, "full battery", r.State(), mock.DayState{
		EnergyWh: 32000, PVAvailableW: 5000, PVReportedW: 2000, BatteryW: 0, LoadW: 2000, OutputW: 2000,
	})

	// Nearly full: the battery takes the 320 Wh it has room for and no
	// more, and the array produces that much above the load.
	r = hourly(t, trace, testSite(99), 12)
	r.SetLoad(2000)
	r.Step()
	wantState(t, "nearly full battery", r.State(), mock.DayState{
		EnergyWh: 32000, PVAvailableW: 5000, PVReportedW: 2320, BatteryW: -320, LoadW: 2000, OutputW: 2000,
	})
	r.Step()
	wantState(t, "battery filled the hour before", r.State(), mock.DayState{
		EnergyWh: 32000, PVAvailableW: 5000, PVReportedW: 2000, BatteryW: 0, LoadW: 2000, OutputW: 2000,
	})
}

func TestReplayGoesDarkAtTheReserveAndRestartsAboveTheMargin(t *testing.T) {
	// Night until 06:00, then 1,000 W of sun.
	trace := hourlyTrace(t, map[int]float64{6: 0.1, 7: 0.1, 8: 0.1, 9: 0.1})
	// 12% of 32,000 Wh is 3,840 Wh; the reserve is 3,200 Wh.
	r := hourly(t, trace, testSite(12), 3)
	r.SetLoad(500)

	// 03:00: 640 Wh above the reserve carry 500 W for the hour.
	r.Step()
	wantState(t, "above the reserve", r.State(), mock.DayState{EnergyWh: 3340, BatteryW: 500, LoadW: 500, OutputW: 500})

	// 04:00: 140 Wh are left above the reserve, not enough for the hour.
	// The site goes dark: nothing is served and the battery keeps what it
	// has.
	r.Step()
	wantState(t, "at the reserve", r.State(), mock.DayState{EnergyWh: 3340, Dark: true, LoadW: 500})
	// 05:00: still night, still dark.
	r.Step()
	wantState(t, "dark at night", r.State(), mock.DayState{EnergyWh: 3340, Dark: true, LoadW: 500})

	// 06:00 and 07:00: the sun is back and would carry the load, but the
	// site stays dark until the charge is above the reserve plus the
	// margin, 15% or 4,800 Wh. All of the sun charges the battery.
	r.Step()
	wantState(t, "dark, charging", r.State(), mock.DayState{
		EnergyWh: 4340, Dark: true, PVAvailableW: 1000, PVReportedW: 1000, BatteryW: -1000, LoadW: 500,
	})
	r.Step()
	wantState(t, "dark, charged past the margin", r.State(), mock.DayState{
		EnergyWh: 5340, Dark: true, PVAvailableW: 1000, PVReportedW: 1000, BatteryW: -1000, LoadW: 500,
	})

	// 08:00: above the margin. The load is served again.
	r.Step()
	wantState(t, "restarted", r.State(), mock.DayState{
		EnergyWh: 5840, PVAvailableW: 1000, PVReportedW: 1000, BatteryW: -500, LoadW: 500, OutputW: 500,
	})
}

func TestReplayGoesDarkWhenTheLoadIsAboveTheDischargeRate(t *testing.T) {
	r := hourly(t, hourlyTrace(t, nil), testSite(100), 0)
	// The battery is full, but gives 5,000 W at most.
	r.SetLoad(5001)
	r.Step()
	wantState(t, "load above the discharge rate", r.State(), mock.DayState{EnergyWh: 32000, Dark: true, LoadW: 5001})
}

func TestReplayLoopsOrStopsAtMidnight(t *testing.T) {
	trace := hourlyTrace(t, map[int]float64{0: 0.3, 23: 0.2})

	loop := hourly(t, trace, testSite(50), 23)
	loop.Step()
	loop.Step()
	st := loop.State()
	// 01:00 of the next day: the site time counts up, and the sun of the
	// last step was the trace's first hour again.
	if st.SiteSeconds != 25*3600 || st.PVAvailableW != 3000 {
		t.Errorf("looping replay after two hours: %+v, want 90000 s and 3000 W of sun", st)
	}
	if got, want := loop.SiteTime(st).Format(time.RFC3339), "2000-03-21T01:00:00+10:00"; got != want {
		t.Errorf("site time = %s, want %s", got, want)
	}

	once, err := mock.NewReplay(mock.ReplayConfig{Trace: trace, Speed: 4 * 3600, Start: 23 * time.Hour, Site: testSite(50), Unit: 1})
	if err != nil {
		t.Fatal(err)
	}
	once.Step()
	once.Step()
	once.Step()
	if st := once.State(); st.SiteSeconds != 24*3600 || st.PVAvailableW != 2000 {
		t.Errorf("replay without loop after three steps: %+v, want it stopped at 86400 s with the last hour's 2000 W", st)
	}
}

// The registers are built from the state of the moment: what the site
// driver reads over Modbus is the state, and the time on every input is the
// site's.
func TestReplayRegistersFollowTheState(t *testing.T) {
	trace := hourlyTrace(t, map[int]float64{14: 0.8553, 15: 0})
	// The battery starts at 91.37%, with room for 2,761.6 Wh.
	s := testSite(91.37)
	r := hourly(t, trace, s, 14)
	r.SetLoad(3300)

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
	read := func() (*sunspec.Device, site.Reading) {
		t.Helper()
		dev, err := sunspec.ReadDevice(c)
		if err != nil {
			t.Fatalf("read device: %v", err)
		}
		reading, err := sunspec.FromDevice(dev)
		if err != nil {
			t.Fatalf("site reading: %v", err)
		}
		return dev, reading
	}
	near := func(a, b, tolerance float64) bool { return math.Abs(a-b) <= tolerance }
	tms := func(dev *sunspec.Device) []int64 {
		var out []int64
		for _, in := range dev.Model(160).Instances("module") {
			out = append(out, in.Point("Tms").Raw)
		}
		return out
	}
	// 2000-03-20T00:00+10:00 is 2000-03-19T14:00Z: 78 days and 14 hours
	// after 2000-01-01T00:00Z.
	const midnight = 78*86400 + 14*3600

	// Before the first step the replay answers nothing: its start state
	// has no sun and no output, which a controller would take for a real
	// reading.
	if _, err := sunspec.ReadDevice(c); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("read before the first step: %v, want the device busy", err)
	}

	// 14:00 to 15:00: 8,553 W of sun, 3,300 W of load. The battery has room
	// for 2,761.6 Wh, so it charges at 2,761.6 W and the array makes
	// 6,061.6 W.
	r.Step()
	dev, got := read()
	if got.RatedACW != 5000 || got.CapacityWh != 32000 || got.MaxChargeW != 6000 || got.MaxDischargeW != 5000 || got.ReservePct != 10 {
		t.Errorf("fixed numbers: %+v, want those of the site", got)
	}
	for i, v := range tms(dev) {
		if v != midnight+15*3600 {
			t.Errorf("input %d Tms = %d, want %d: 15:00 on the trace's clock", i+1, v, midnight+15*3600)
		}
	}
	// The site driver reads that as the site's time.
	if want := time.Date(2000, 3, 20, 5, 0, 0, 0, time.UTC); !got.SiteTime.Equal(want) {
		t.Errorf("SiteTime = %s, want %s: 15:00 at UTC+10", got.SiteTime, want)
	}
	sfFirst := dev.Model(160).Point("DCW_SF").Raw
	if !near(got.PVW, 6061.6, 0.2) || !near(got.BatteryW, -2761.6, 0.1) || got.LoadW != 3300 ||
		!near(got.SoCPct, 100, 1e-9) || got.BatteryState != site.BatteryCharging {
		t.Errorf("after an hour of sun: %+v", got)
	}
	inputs := dev.Model(160).Instances("module")
	if a, b := inputs[0].Point("DCW").Value, inputs[1].Point("DCW").Value; a != b || !near(a, 3030.8, 0.1) {
		t.Errorf("PV inputs = %v and %v, want the PV split in two", a, b)
	}
	if c, d := inputs[2].Point("DCW").Value, inputs[3].Point("DCW").Value; !near(c, 2761.6, 0.1) || d != 0 {
		t.Errorf("battery inputs = %v charging and %v discharging, want 2761.6 and 0", c, d)
	}
	for i, v := range tms(dev) {
		if v != midnight+15*3600 {
			t.Errorf("input %d Tms = %d, want %d: 15:00", i+1, v, midnight+15*3600)
		}
	}
	if want := time.Date(2000, 3, 20, 5, 0, 0, 0, time.UTC); !got.SiteTime.Equal(want) {
		t.Errorf("SiteTime = %s, want %s: an hour on", got.SiteTime, want)
	}

	// 15:00 to 16:00: no sun. The battery carries the load.
	r.Step()
	dev, got = read()
	if got.PVW != 0 || got.BatteryW != 3300 || got.LoadW != 3300 || got.BatteryState != site.BatteryDischarging ||
		!near(got.SoCPct, 100-3300.0/320, 0.005) {
		t.Errorf("after an hour without sun: %+v", got)
	}
	if sf := dev.Model(160).Point("DCW_SF").Raw; sf != sfFirst {
		t.Errorf("DCW_SF moved from %d to %d during the run", sfFirst, sf)
	}

	// A load the battery cannot carry: dark. No output, and the battery
	// reports empty.
	r.SetLoad(6000)
	r.Step()
	_, got = read()
	if got.LoadW != 0 || got.BatteryW != 0 || got.BatteryState != site.BatteryEmpty {
		t.Errorf("dark: %+v, want no output and an empty battery", got)
	}
	// It still answers like the scenarios do: nothing outside the map, no
	// writes.
	if _, err := c.ReadHoldingRegisters(0, 2); err == nil {
		t.Error("a read at address 0 was answered")
	}
}

func TestReplayStateOverHTTP(t *testing.T) {
	trace := hourlyTrace(t, map[int]float64{14: 0.5})
	r := hourly(t, trace, testSite(50), 14)
	r.SetLoad(2000)

	srv := httptest.NewServer(r.HTTPHandler())
	defer srv.Close()
	// Before the first step there is no state to give.
	early, err := http.Get(srv.URL + "/state")
	if err != nil {
		t.Fatal(err)
	}
	_ = early.Body.Close()
	if early.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("GET /state before the first step: %s, want 503", early.Status)
	}
	r.Step()

	resp, err := http.Get(srv.URL + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"kind":           "solar_battery",
		"running":        true,
		"hours_done":     1.0,
		"site_time":      "2000-03-20T15:00:00+10:00",
		"pv_available_w": 5000.0,
		"pv_reported_w":  5000.0,
		"charge_pct":     59.375,
		"battery_w":      -3000.0,
		"load_w":         2000.0,
		"dark":           false,
		"speed":          14400.0,
		"day":            1.0,
		"day_scale_pct":  100.0,
		"trace": map[string]any{
			"name": "trace.csv", "source": "a test", "date": "2000-03-20", "clock": "+10:00", "step_seconds": 3600.0, "peak_mw": 1.0,
		},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("GET /state:\n got  %v\n want %v", got, want)
	}

	// The scenario routes are not served by a replay on its own.
	resp2, err := http.Get(srv.URL + "/scenario")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Errorf("GET /scenario on a replay: %d, want 404", resp2.StatusCode)
	}
}

// At speed 144 a day passes in ten minutes: 144 seconds of site time for
// each second.
func TestReplayRunKeepsThePaceOfItsSpeed(t *testing.T) {
	trace, err := mock.LoadTrace(_sampleDay)
	if err != nil {
		t.Fatal(err)
	}
	r, err := mock.NewReplay(mock.ReplayConfig{Trace: trace, Speed: 144, Start: 14 * time.Hour, Loop: true, Site: testSite(100), Unit: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	const real = 1100 * time.Millisecond
	time.Sleep(real)
	cancel()
	<-done

	// Four steps of 36 s in 1.1 s; a slow machine may see three or five.
	got := r.State().SiteSeconds - 14*3600
	if got < 3*36 || got > 5*36 {
		t.Errorf("site time moved %v s in %s, want about %v s", got, real, 144*real.Seconds())
	}
}

func TestNewReplayChecksItsConfig(t *testing.T) {
	trace := hourlyTrace(t, nil)
	good := mock.ReplayConfig{Trace: trace, Speed: 144, Site: testSite(100), Unit: 1}
	if _, err := mock.NewReplay(good); err != nil {
		t.Fatalf("good config: %v", err)
	}
	for name, edit := range map[string]func(*mock.ReplayConfig){
		"no trace":           func(c *mock.ReplayConfig) { c.Trace = nil },
		"speed zero":         func(c *mock.ReplayConfig) { c.Speed = 0 },
		"start past the day": func(c *mock.ReplayConfig) { c.Start = 24 * time.Hour },
		"no capacity":        func(c *mock.ReplayConfig) { c.Site.Battery.CapacityWh = 0 },
		"reserve of 100%":    func(c *mock.ReplayConfig) { c.Site.Battery.ReservePct = 100 },
		"start below reserve": func(c *mock.ReplayConfig) {
			c.Site.Battery.StartSoCPct = 5
		},
		"margin past full":              func(c *mock.ReplayConfig) { c.Site.Battery.RestartMarginPct = 95 },
		"array too large":               func(c *mock.ReplayConfig) { c.Site.PVPeakW = 1e12 },
		"inverter efficiency below 50":  func(c *mock.ReplayConfig) { c.Site.InverterEfficiencyPct = 49 },
		"inverter efficiency above 100": func(c *mock.ReplayConfig) { c.Site.InverterEfficiencyPct = 101 },
		"round trip below 50":           func(c *mock.ReplayConfig) { c.Site.Battery.RoundTripEfficiencyPct = 20 },
		"day scale above 100":           func(c *mock.ReplayConfig) { c.DayScalePct = []float64{100, 101} },
		"negative day scale":            func(c *mock.ReplayConfig) { c.DayScalePct = []float64{-1} },
		"negative own use":              func(c *mock.ReplayConfig) { c.Site.OwnUseW = -1 },
	} {
		cfg := good
		edit(&cfg)
		if _, err := mock.NewReplay(cfg); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
