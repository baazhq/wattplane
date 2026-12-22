// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/mock"
)

// scaled is a replay of the test site in steps of one hour from startHour,
// with a load small enough for the sun to carry and an empty enough battery
// to take the rest, so the PV reported is all the sun gives.
func scaled(t *testing.T, sun map[int]float64, startHour int, scales []float64) *mock.Replay {
	t.Helper()
	s := testSite(20)
	s.Battery.CapacityWh = 1e6
	s.Battery.MaxChargeW = 20000
	r, err := mock.NewReplay(mock.ReplayConfig{
		Trace: hourlyTrace(t, sun), Speed: 4 * 3600, Start: time.Duration(startHour) * time.Hour,
		Loop: true, DayScalePct: scales, Site: s, Unit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReplayScalesTheSunDayByDay(t *testing.T) {
	sun := map[int]float64{9: 0.3, 10: 0.8, 11: 1, 12: 0.9, 15: 0.5}
	r := scaled(t, sun, 0, []float64{100, 54})

	// pv[d][h] is the sun in hour h of day d+1.
	var pv [4][24]float64
	for d := range pv {
		for h := range 24 {
			r.Step()
			pv[d][h] = r.State().PVAvailableW
		}
	}
	for h := range 24 {
		if want := sun[h] * 10000; pv[0][h] != want {
			t.Errorf("day 1, %02d:00: %v W, want %v W as recorded", h, pv[0][h], want)
		}
		// Day 2 gives 54% of day 1's PV at the same time of day.
		if want := pv[0][h] * 0.54; !near(pv[1][h], want) {
			t.Errorf("day 2, %02d:00: %v W, want 54%% of day 1's %v W", h, pv[1][h], pv[0][h])
		}
		// Days past the end of the list use the last number.
		if !near(pv[2][h], pv[1][h]) || !near(pv[3][h], pv[1][h]) {
			t.Errorf("days 3 and 4, %02d:00: %v W and %v W, want day 2's %v W", h, pv[2][h], pv[3][h], pv[1][h])
		}
	}
}

func near(a, b float64) bool {
	d := a - b
	return d < 1e-9 && d > -1e-9
}

func TestReplayDayOneIsTheDayItStartsIn(t *testing.T) {
	// Started at 14:00, the first afternoon is day 1 and the next morning
	// day 2, at 54%.
	sun := map[int]float64{9: 0.6, 15: 0.5}
	r := scaled(t, sun, 14, []float64{100, 54})
	r.Step() // 14:00 to 15:00
	r.Step() // 15:00 to 16:00
	if got := r.State().PVAvailableW; got != 5000 {
		t.Errorf("15:00 on day 1: %v W, want 5,000 W", got)
	}
	for range 18 { // to 10:00 the next morning
		r.Step()
	}
	if got := r.State().PVAvailableW; !near(got, 6000*0.54) {
		t.Errorf("09:00 on day 2: %v W, want 3,240 W", got)
	}

	// GET /state says which day it is, and that day's number.
	srv := httptest.NewServer(r.HTTPHandler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var got struct {
		Day         int     `json:"day"`
		DayScalePct float64 `json:"day_scale_pct"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Day != 2 || got.DayScalePct != 54 {
		t.Errorf("GET /state: day %d at %v%%, want day 2 at 54%%", got.Day, got.DayScalePct)
	}
}

func TestReplayWithNoDayScalesPlaysEveryDayAsRecorded(t *testing.T) {
	sun := map[int]float64{9: 0.3, 10: 0.8, 15: 0.5}
	plain, full := scaled(t, sun, 14, nil), scaled(t, sun, 14, []float64{100})
	for i := range 72 {
		plain.Step()
		full.Step()
		if plain.State() != full.State() {
			t.Fatalf("step %d: no list %+v, a list of 100 %+v", i, plain.State(), full.State())
		}
		if want := sun[(15+i)%24] * 10000; i > 0 && plain.State().PVAvailableW != sun[(14+i)%24]*10000 {
			t.Fatalf("step %d: %v W, want %v W", i, plain.State().PVAvailableW, want)
		}
	}
}

func TestBestHoldOverSeveralDays(t *testing.T) {
	fleet := mock.Fleet{GPUs: 8, BaseW: 500, MinW: 100, MaxW: 350}
	cfg := bestHoldConfig(t, eightHoursOfSun(), true)

	// One day: 160 W, as worked out by hand in TestBestHoldOnAHandWorkedDay.
	if got, err := mock.BestHold(cfg, fleet, 0, 1); err != nil || got != 160 {
		t.Errorf("1 day as recorded: %g W, %v; want 160 W", got, err)
	}
	// Three days of the same sun, 72 hours from 14:00, hold three nights
	// of 16 hours and two days of 8. At a load of L watts a night takes
	// 16 L and a day puts back 8 x (5,000 - L), which is less than the
	// night took. So the third night ends at 28,480 + 80,000 - 64 L above
	// the floor: L is at most 1,695 W, 149.4 W for each GPU.
	if got, err := mock.BestHold(cfg, fleet, 0, 3); err != nil || got != 149 {
		t.Errorf("3 days as recorded: %g W, %v; want 149 W", got, err)
	}

	// Day 2 at 40%: 2,000 W of sun for 8 hours. From 16:00 on day 1 to
	// 08:00 on day 3 the battery carries two nights and what the weak
	// day lacks: 40 hours of load less 16,000 Wh of sun, from the 28,480
	// Wh that can be spent. That is 1,112 W of load, 76.5 W for each GPU:
	// below the lowest limit of 100 W, so no limit holds.
	cfg.DayScalePct = []float64{100, 40, 100}
	if _, err := mock.BestHold(cfg, fleet, 0, 3); err == nil {
		t.Error("three days with a day at 40%: a limit, want none")
	}
	// One day of that run is the day as recorded.
	if got, err := mock.BestHold(cfg, fleet, 0, 1); err != nil || got != 160 {
		t.Errorf("one day of the same run: %g W, %v; want 160 W", got, err)
	}
	// With 2 GPUs the same three days hold (1,112 - 500) / 2 = 306 W.
	small := mock.Fleet{GPUs: 2, BaseW: 500, MinW: 100, MaxW: 350}
	if got, err := mock.BestHold(cfg, small, 0, 3); err != nil || got != 306 {
		t.Errorf("three days, 2 GPUs: %g W, %v; want 306 W", got, err)
	}
	if _, err := mock.BestHold(cfg, fleet, 0, 0); err == nil {
		t.Error("0 days: no error")
	}
}

// A recording of several days plays each day from that day's own rows.
func TestReplayPlaysEachDaysOwnRows(t *testing.T) {
	// Three days of hourly rows: day n has its sun at noon, n/10.
	var b strings.Builder
	b.WriteString("# source: a test\n# days: 2\n# date: 2000-03-20\n# clock: +10:00\n# step_seconds: 3600\n# peak_mw: 1\nt_seconds,pv_fraction\n")
	for h := range 72 {
		v := 0.0
		if h%24 == 12 {
			v = float64(h/24+1) / 10
		}
		fmt.Fprintf(&b, "%d,%g\n", h*3600, v)
	}
	trace, err := mock.ParseTrace(strings.NewReader(b.String()), "three days")
	if err != nil {
		t.Fatal(err)
	}
	s := testSite(20)
	s.Battery.CapacityWh = 1e6
	s.Battery.MaxChargeW = 20000
	cfg := mock.ReplayConfig{Trace: trace, Speed: 4 * 3600, Loop: true, Site: s, Unit: 1}
	r, err := mock.NewReplay(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var noon [4]float64
	for d := range noon {
		for h := range 24 {
			r.Step()
			if h == 12 {
				noon[d] = r.State().PVAvailableW
			}
		}
	}
	// Day 3's sun is day 3's rows, and the day after the last is day 1's.
	for d, want := range []float64{1000, 2000, 3000, 1000} {
		if !near(noon[d], want) {
			t.Errorf("noon of day %d: %v W, want %v W", d+1, noon[d], want)
		}
	}

	// Such a recording cannot also be scaled.
	cfg.DayScalePct = []float64{100, 50}
	if _, err := mock.NewReplay(cfg); err == nil || !strings.Contains(err.Error(), "cannot also be scaled") {
		t.Errorf("scaled recording of several days: got %v", err)
	}

	// Without Loop the replay ends with the trace's last day.
	cfg.DayScalePct, cfg.Loop = nil, false
	if r, err = mock.NewReplay(cfg); err != nil {
		t.Fatal(err)
	}
	for range 80 {
		r.Step()
	}
	if got := r.State().SiteSeconds; got != 3*86400 {
		t.Errorf("the replay ended at %v s, want the end of day 3", got)
	}
}
