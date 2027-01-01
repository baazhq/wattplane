// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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
)

const (
	_traceDir    = "../../testdata/traces"
	_recordedDay = "aemo-solar-2019-09-07.csv"
)

// kindSite is the site of deploy/kind/wattplane.yaml, with its losses.
func kindSite() mock.Site {
	s := testSite(100)
	s.InverterEfficiencyPct, s.OwnUseW, s.Battery.RoundTripEfficiencyPct = 95, 60, 96
	return s
}

// testSim is a simulator on the repo's scenarios and traces, with its HTTP
// routes and a Modbus client.
type testSim struct {
	t      *testing.T
	sim    *mock.Sim
	url    string
	client *sunspec.Client
}

func newTestSim(t *testing.T, site *mock.Site, traceDir string) *testSim {
	t.Helper()
	d := loadData(t)
	srv, err := mock.NewServer(d, "night_discharge", d.HowToServe.UnitID)
	if err != nil {
		t.Fatal(err)
	}
	sim, err := mock.NewSim(mock.SimConfig{
		Scenarios: srv, RestScenario: "midday_surplus", TraceDir: traceDir,
		Site: site, Speed: 144, Start: 14 * time.Hour, Unit: d.HowToServe.UnitID,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	if err := sim.Start(addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sim.Stop() })
	c, err := sunspec.Dial(addr, d.HowToServe.UnitID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	h := httptest.NewServer(sim.HTTPHandler())
	t.Cleanup(h.Close)
	return &testSim{t: t, sim: sim, url: h.URL, client: c}
}

// call makes a request and decodes the JSON answer into out, if not nil.
// It returns the status.
func (ts *testSim) call(method, path string, body, out any) int {
	ts.t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			ts.t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, ts.url+path, r)
	if err != nil {
		ts.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		ts.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		ts.t.Fatal(err)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			ts.t.Fatalf("%s %s: status %d, body %q: %v", method, path, resp.StatusCode, raw, err)
		}
	}
	return resp.StatusCode
}

// state is the fields of GET /state the tests read.
type state struct {
	Running   bool      `json:"running"`
	Scenario  string    `json:"scenario"`
	SiteTime  time.Time `json:"site_time"`
	HoursDone float64   `json:"hours_done"`
	ChargePct float64   `json:"charge_pct"`
	Speed     float64   `json:"speed"`
	Day       int       `json:"day"`
	DayScale  float64   `json:"day_scale_pct"`
	Trace     struct {
		Name string `json:"name"`
		Date string `json:"date"`
	} `json:"trace"`
	Error string `json:"error"`
}

// chargeOverModbus reads the battery's charge the way the controller does.
func (ts *testSim) chargeOverModbus() float64 {
	ts.t.Helper()
	dev, err := sunspec.ReadDevice(ts.client)
	if err != nil {
		ts.t.Fatal(err)
	}
	v := dev.Model(124).Point("ChaState").Value
	return v
}

func TestSimStartsAndStopsAReplayOverHTTP(t *testing.T) {
	site := kindSite()
	ts := newTestSim(t, &site, _traceDir)

	// It starts on the scenarios: night_discharge, with the battery at
	// what the data file says.
	var st state
	if code := ts.call(http.MethodGet, "/state", nil, &st); code != http.StatusOK || st.Running || st.Scenario != "night_discharge" {
		t.Fatalf("GET /state at the start: %d %+v, want no replay and night_discharge", code, st)
	}
	before := ts.chargeOverModbus()
	if before == 100 {
		t.Fatal("night_discharge has a full battery: the test cannot tell it from a replay's start")
	}

	// The recorded day at speed 144, from the configured 14:00.
	ts.sim.SetLoad(3300)
	st = state{}
	code := ts.call(http.MethodPost, "/replay", map[string]any{"trace": _recordedDay, "speed": 144}, &st)
	if code != http.StatusOK || !st.Running || st.Trace.Name != _recordedDay || st.Trace.Date != "2019-09-07" || st.Speed != 144 || st.Day != 1 {
		t.Fatalf("POST /replay: %d %+v", code, st)
	}
	// The answer is the state after the first step: 36 s of site time.
	if got := st.SiteTime.Format("2006-01-02T15:04:05Z07:00"); got != "2019-09-07T14:00:36+10:00" || math.Abs(st.HoursDone-0.01) > 1e-9 {
		t.Errorf("the first state: site time %s, %v hours done, want 14:00:36 and 0.01", got, st.HoursDone)
	}
	// Modbus answers from the replay now: a full battery.
	if got := ts.chargeOverModbus(); got != 100 {
		t.Errorf("charge over Modbus during the replay: %v, want 100", got)
	}
	// The scenario routes still answer.
	if code := ts.call(http.MethodGet, "/scenarios", nil, nil); code != http.StatusOK {
		t.Errorf("GET /scenarios during a replay: %d", code)
	}

	// The site time moves at the replay's pace: 144 s for each second.
	var first, second state
	ts.call(http.MethodGet, "/state", nil, &first)
	t0 := time.Now()
	time.Sleep(1500 * time.Millisecond)
	ts.call(http.MethodGet, "/state", nil, &second)
	real := time.Since(t0).Seconds()
	moved := second.SiteTime.Sub(first.SiteTime).Seconds()
	if moved < 144*(real-0.6) || moved > 144*(real+0.6) {
		t.Errorf("site time moved %v s in %.2f s, want about %v s", moved, real, 144*real)
	}
	if got := (second.HoursDone - first.HoursDone) * 3600; math.Abs(got-moved) > 1 {
		t.Errorf("hours_done moved %v s, the site time %v s", got, moved)
	}

	// Started again: from the start, with other day scales and another
	// start time.
	st = state{}
	code = ts.call(http.MethodPost, "/replay", map[string]any{
		"trace": _recordedDay, "start": "23:59", "speed": 288, "day_scale_pct": []float64{100, 54},
	}, &st)
	if code != http.StatusOK || st.SiteTime.Format("15:04:05") != "00:00:12" || st.Speed != 288 || st.Day != 2 || st.DayScale != 54 {
		t.Errorf("POST /replay again: %d %+v, want 00:00:12 on day 2 at 54%%", code, st)
	}

	// Stopped: the scenario midday_surplus again, over HTTP and Modbus.
	st = state{}
	if code := ts.call(http.MethodPost, "/replay/stop", nil, &st); code != http.StatusOK || st.Running || st.Scenario != "midday_surplus" {
		t.Errorf("POST /replay/stop: %d %+v, want no replay and midday_surplus", code, st)
	}
	st = state{}
	if ts.call(http.MethodGet, "/state", nil, &st); st.Running || st.Scenario != "midday_surplus" {
		t.Errorf("GET /state after the stop: %+v", st)
	}
	if got := ts.chargeOverModbus(); got != 71.5 {
		t.Errorf("charge over Modbus after the stop: %v, want midday_surplus's 71.5", got)
	}
	// A second stop changes nothing.
	if code := ts.call(http.MethodPost, "/replay/stop", nil, &st); code != http.StatusOK || st.Running {
		t.Errorf("a second stop: %d %+v", code, st)
	}
}

func TestSimReplayOfContentAndOtherSizes(t *testing.T) {
	site := kindSite()
	ts := newTestSim(t, &site, _traceDir)

	// A trace in the body: 5,000 W of a 10,000 W array at 14:00, and no
	// sun otherwise.
	var b strings.Builder
	b.WriteString("# source: a test\n# date: 2001-06-01\n# clock: +02:00\n# step_seconds: 3600\n# peak_mw: 1\nt_seconds,pv_fraction\n")
	for h := range 24 {
		fmt.Fprintf(&b, "%d,%g\n", h*3600, map[int]float64{14: 0.5}[h])
	}
	var st struct {
		state
		PV float64 `json:"pv_available_w"`
	}
	code := ts.call(http.MethodPost, "/replay", map[string]any{"trace_content": b.String(), "speed": 144}, &st)
	if code != http.StatusOK || !st.Running || st.Trace.Name != "" || st.Trace.Date != "2001-06-01" || st.PV != 5000 {
		t.Errorf("a replay of content: %d %+v", code, st)
	}

	// Content with a name is shown by that name.
	code = ts.call(http.MethodPost, "/replay", map[string]any{"trace_content": b.String(), "trace_name": "saved:7"}, &st)
	if code != http.StatusOK || st.Trace.Name != "saved:7" {
		t.Errorf("a replay of named content: %d, name %q, want saved:7", code, st.Trace.Name)
	}

	// Other sizes in place of the configured ones: an array of 4 kW gives
	// 2,000 W, and a reserve of 100% cannot be.
	code = ts.call(http.MethodPost, "/replay", map[string]any{
		"trace_content": b.String(), "site": map[string]any{"pv_peak_w": 4000, "battery": map[string]any{"capacity_wh": 16000}},
	}, &st)
	if code != http.StatusOK || st.PV != 2000 {
		t.Errorf("a replay with other sizes: %d, sun %v W, want 2000", code, st.PV)
	}
	// A request that cannot be played leaves the replay that runs alone.
	for name, body := range map[string]any{
		"a reserve of 100%":      map[string]any{"trace": _recordedDay, "site": map[string]any{"battery": map[string]any{"reserve_pct": 100}}},
		"a size that is no size": map[string]any{"trace": _recordedDay, "site": map[string]any{"own_use_w": 10}},
		"no trace":               map[string]any{"speed": 144},
		"a trace and content":    map[string]any{"trace": _recordedDay, "trace_content": b.String()},
		"speed zero":             map[string]any{"trace": _recordedDay, "speed": 0},
		"a bad start":            map[string]any{"trace": _recordedDay, "start": "2pm"},
		"a day scale above 100":  map[string]any{"trace": _recordedDay, "day_scale_pct": []float64{120}},
		"content with no rows":   map[string]any{"trace_content": "# source: x\n"},
		"an unknown key":         map[string]any{"trace": _recordedDay, "loop": false},
		"not JSON":               "trace=" + _recordedDay,
		"two objects":            `{"trace":"` + _recordedDay + `"}{}`,
	} {
		var e state
		if code := ts.call(http.MethodPost, "/replay", body, &e); code != http.StatusBadRequest || e.Error == "" {
			t.Errorf("%s: status %d, error %q, want 400 with an error", name, code, e.Error)
		}
	}
	for name, trace := range map[string]string{
		"a trace that is not there": "no-such-day.csv", "a path": "../traces/" + _recordedDay,
		"a file that is no trace file": "../wattplane-sunspec-mock.yaml", "a hidden file": ".secret.csv",
	} {
		var e state
		if code := ts.call(http.MethodPost, "/replay", map[string]any{"trace": trace}, &e); code != http.StatusNotFound || e.Error == "" {
			t.Errorf("%s: status %d, error %q, want 404 with an error", name, code, e.Error)
		}
	}
	var now state
	if ts.call(http.MethodGet, "/state", nil, &now); !now.Running || now.Trace.Date != "2001-06-01" {
		t.Errorf("after the refused requests: %+v, want the replay of the content still running", now)
	}
}

func TestSimTracesSeriesAndSite(t *testing.T) {
	site := kindSite()
	// A trace directory with the two days of the repo, a file that is no
	// trace, and one that is no .csv.
	dir := t.TempDir()
	for _, name := range []string{_recordedDay, "sample-day.csv"} {
		raw, err := os.ReadFile(filepath.Join(_traceDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"broken.csv": "# source: x\nnot a header\n", "notes.txt": "not a trace"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ts := newTestSim(t, &site, dir)

	var list struct {
		Traces []struct {
			Name   string            `json:"name"`
			Error  string            `json:"error"`
			Fields map[string]string `json:"fields"`
			Facts  *struct {
				FullOutputHours float64 `json:"full_output_hours"`
				FirstOutput     string  `json:"first_output"`
				LastOutput      string  `json:"last_output"`
				FirstSeconds    *int    `json:"first_output_seconds"`
				LastSeconds     *int    `json:"last_output_seconds"`
				Highest         float64 `json:"highest_fraction"`
			} `json:"facts"`
		} `json:"traces"`
	}
	if code := ts.call(http.MethodGet, "/traces", nil, &list); code != http.StatusOK {
		t.Fatalf("GET /traces: %d", code)
	}
	if len(list.Traces) != 3 || list.Traces[0].Name != _recordedDay || list.Traces[1].Name != "broken.csv" || list.Traces[2].Name != "sample-day.csv" {
		t.Fatalf("GET /traces: %+v, want the three .csv files by name", list.Traces)
	}
	if b := list.Traces[1]; b.Error == "" || b.Facts != nil || b.Fields != nil {
		t.Errorf("the broken file: %+v, want an error and nothing else", b)
	}
	day := list.Traces[0]
	if day.Fields["region"] != "Australia" || day.Fields["name"] != "Sunny day" || day.Fields["kind"] != "recorded" || day.Fields["date"] != "2019-09-07" ||
		day.Fields["clock"] != "+10:00" || day.Fields["step_seconds"] != "4" || day.Fields["peak_mw"] != "116.200" ||
		!strings.Contains(day.Fields["source"], "CC BY 4.0") {
		t.Errorf("the recorded day's fields: %v", day.Fields)
	}

	// The facts against the file itself.
	trace, err := mock.LoadTrace(filepath.Join(dir, _recordedDay))
	if err != nil {
		t.Fatal(err)
	}
	all, err := trace.Series(trace.Rows())
	if err != nil {
		t.Fatal(err)
	}
	var sum, highest float64
	first, last := -1, -1
	for i, v := range all {
		sum += v
		highest = math.Max(highest, v)
		if v > 0 {
			if first < 0 {
				first = i * 4
			}
			last = (i + 1) * 4
		}
	}
	f := day.Facts
	if f == nil || math.Abs(f.FullOutputHours-sum*4/3600) > 1e-9 || f.Highest != highest || highest < 0.9 ||
		f.FirstSeconds == nil || *f.FirstSeconds != first || f.LastSeconds == nil || *f.LastSeconds != last {
		t.Fatalf("the recorded day's facts: %+v, want %v full-output hours, output from %d s to %d s, highest %v",
			f, sum*4/3600, first, last, highest)
	}
	clock := func(s int) string { return fmt.Sprintf("%02d:%02d:%02d", s/3600, s%3600/60, s%60) }
	if f.FirstOutput != clock(first) || f.LastOutput != clock(last) {
		t.Errorf("output from %s to %s, want %s to %s", f.FirstOutput, f.LastOutput, clock(first), clock(last))
	}
	// A September day in Queensland: the sun is up from about six to
	// about six, and worth a good eight hours at full output.
	if first < 5*3600 || first > 7*3600 || last < 17*3600 || last > 19*3600 || f.FullOutputHours < 6 || f.FullOutputHours > 10 {
		t.Errorf("the recorded day: output from %s to %s, %.2f full-output hours", f.FirstOutput, f.LastOutput, f.FullOutputHours)
	}

	// The series: 288 parts of 5 minutes unless asked otherwise, each the
	// mean of its rows.
	var series struct {
		Name      string    `json:"name"`
		Points    int       `json:"points"`
		Seconds   float64   `json:"seconds_per_point"`
		Fractions []float64 `json:"fractions"`
	}
	if code := ts.call(http.MethodGet, "/traces/"+_recordedDay+"/series", nil, &series); code != http.StatusOK ||
		series.Points != 288 || len(series.Fractions) != 288 || series.Seconds != 300 || series.Name != _recordedDay {
		t.Fatalf("GET series: %d, %d points of %v s", code, len(series.Fractions), series.Seconds)
	}
	var noon float64
	for _, v := range all[12*900 : 12*900+75] {
		noon += v / 75
	}
	if got := series.Fractions[144]; math.Abs(got-noon) > 1e-5 {
		t.Errorf("the part from 12:00 to 12:05: %v, want the mean of its 75 rows, %v", got, noon)
	}
	if code := ts.call(http.MethodGet, "/traces/"+_recordedDay+"/series?points=24", nil, &series); code != http.StatusOK || len(series.Fractions) != 24 || series.Seconds != 3600 {
		t.Errorf("24 points: %d, %d points of %v s", code, len(series.Fractions), series.Seconds)
	}
	for query, want := range map[string]int{
		"?points=0": http.StatusBadRequest, "?points=21601": http.StatusBadRequest, "?points=many": http.StatusBadRequest,
	} {
		if code := ts.call(http.MethodGet, "/traces/"+_recordedDay+"/series"+query, nil, nil); code != want {
			t.Errorf("series%s: %d, want %d", query, code, want)
		}
	}
	if code := ts.call(http.MethodGet, "/traces/no-such-day.csv/series", nil, nil); code != http.StatusNotFound {
		t.Errorf("the series of a trace that is not there: %d, want 404", code)
	}
	if code := ts.call(http.MethodGet, "/traces/broken.csv/series", nil, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("the series of a file that is no trace: %d, want 422", code)
	}

	// The site the simulator was configured with.
	var got mock.Site
	if code := ts.call(http.MethodGet, "/site", nil, &got); code != http.StatusOK || got != site {
		t.Errorf("GET /site: %d %+v, want %+v", code, got, site)
	}
}

func TestSimWithNoSiteConfigured(t *testing.T) {
	ts := newTestSim(t, nil, _traceDir)
	if code := ts.call(http.MethodGet, "/site", nil, nil); code != http.StatusNotFound {
		t.Errorf("GET /site: %d, want 404", code)
	}
	for _, path := range []string{"/replay", "/hold"} {
		var e state
		if code := ts.call(http.MethodPost, path, map[string]any{"trace": _recordedDay}, &e); code != http.StatusConflict || e.Error == "" {
			t.Errorf("POST %s: %d %q, want 409 with an error", path, code, e.Error)
		}
	}
	// The traces and the state need no site.
	var st state
	if code := ts.call(http.MethodGet, "/state", nil, &st); code != http.StatusOK || st.Running {
		t.Errorf("GET /state: %d %+v", code, st)
	}
	if code := ts.call(http.MethodGet, "/traces", nil, nil); code != http.StatusOK {
		t.Errorf("GET /traces: %d", code)
	}
}

// holdAnswer is what POST /hold answers.
type holdAnswer struct {
	Found     bool     `json:"found"`
	Reason    string   `json:"reason"`
	Best      bool     `json:"best"`
	LimitW    *float64 `json:"limit_w"`
	Hours     int      `json:"hours"`
	DarkHours *float64 `json:"dark_hours"`
	EnergyWh  *float64 `json:"gpu_energy_wh"`
	LowestPct *float64 `json:"lowest_charge_pct"`
	Error     string   `json:"error"`
}

// The fleet of the kind cluster, and the margin its controller keeps.
var _kindFleet = map[string]any{"trace": _recordedDay, "gpus": 8, "base_w": 500, "min_w": 100, "max_w": 350, "margin_pct": 10}

func with(base map[string]any, more map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range more {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

func TestHoldOnTheRecordedDay(t *testing.T) {
	site := kindSite()
	ts := newTestSim(t, &site, _traceDir)

	// Every GPU held at its highest limit: the site goes dark in the
	// night.
	var full holdAnswer
	if code := ts.call(http.MethodPost, "/hold", with(_kindFleet, map[string]any{"limit_w": 350}), &full); code != http.StatusOK {
		t.Fatalf("POST /hold at 350 W: %d %s", code, full.Error)
	}
	if !full.Found || full.Best || *full.LimitW != 350 || full.Hours != 24 || *full.DarkHours <= 0 || *full.LowestPct > 10 {
		t.Errorf("held at 350 W: %+v, want dark time and the charge down to the reserve", full)
	}
	// The GPUs got 8 x 350 W for the hours that were not dark.
	if want := 8 * 350 * (24 - *full.DarkHours); math.Abs(*full.EnergyWh-want) > 1e-6 {
		t.Errorf("held at 350 W: %v Wh to the GPUs, want %v", *full.EnergyWh, want)
	}

	// No limit given: the best fixed limit, 1 W apart, is the one
	// -best-hold prints.
	trace, err := mock.LoadTrace(filepath.Join(_traceDir, _recordedDay))
	if err != nil {
		t.Fatal(err)
	}
	cfg := mock.ReplayConfig{Trace: trace, Speed: 144, Start: 14 * time.Hour, Loop: true, Site: site, Unit: 1}
	fleet := mock.Fleet{GPUs: 8, BaseW: 500, MinW: 100, MaxW: 350}
	printed, err := mock.BestHold(cfg, fleet, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	var best holdAnswer
	if code := ts.call(http.MethodPost, "/hold", _kindFleet, &best); code != http.StatusOK {
		t.Fatalf("POST /hold with no limit: %d %s", code, best.Error)
	}
	if !best.Found || !best.Best || *best.LimitW != printed || *best.DarkHours != 0 || *best.LowestPct < 20 {
		t.Errorf("the best fixed limit: %+v, want the %v W that -best-hold prints, no dark time and the charge at 20%% or more", best, printed)
	}
	if want := 8 * printed * 24; math.Abs(*best.EnergyWh-want) > 1e-6 {
		t.Errorf("the best fixed limit: %v Wh to the GPUs, want %v", *best.EnergyWh, want)
	}
	// It is the best: one watt more does not keep the charge.
	var above holdAnswer
	ts.call(http.MethodPost, "/hold", with(_kindFleet, map[string]any{"limit_w": printed + 1}), &above)
	if *above.LowestPct >= 20 && *above.DarkHours == 0 {
		t.Errorf("held at %v W: %+v, want the charge below 20%% or dark time", printed+1, above)
	}
	// Held at that limit by name, the numbers are the same.
	var again holdAnswer
	ts.call(http.MethodPost, "/hold", with(_kindFleet, map[string]any{"limit_w": printed}), &again)
	if again.Best || *again.EnergyWh != *best.EnergyWh || *again.LowestPct != *best.LowestPct || *again.DarkHours != 0 {
		t.Errorf("held at %v W: %+v, want the numbers of the best fixed limit, %+v", printed, again, best)
	}

	// Three days with weaker sun on the second and third: a lower limit,
	// as -best-hold -days 3 finds.
	cfg.DayScalePct = []float64{100, 54, 45, 100}
	printed3, err := mock.BestHold(cfg, fleet, 10, 3)
	if err != nil {
		t.Fatal(err)
	}
	var three holdAnswer
	ts.call(http.MethodPost, "/hold", with(_kindFleet, map[string]any{"days": 3, "day_scale_pct": cfg.DayScalePct}), &three)
	if !three.Found || *three.LimitW != printed3 || printed3 >= printed || three.Hours != 72 {
		t.Errorf("three days: %+v, want %v W, below one day's %v W, over 72 hours", three, printed3, printed)
	}

	// A battery a tenth the size: no limit of the range keeps the site up.
	var none holdAnswer
	code := ts.call(http.MethodPost, "/hold", with(_kindFleet, map[string]any{
		"site": map[string]any{"battery": map[string]any{"capacity_wh": 3200}},
	}), &none)
	if code != http.StatusOK || none.Found || none.Reason == "" || none.LimitW != nil || none.EnergyWh != nil {
		t.Errorf("a small battery: %d %+v, want no limit found and a reason", code, none)
	}
	// Held at a limit all the same, it is dark for longer than the full
	// battery was.
	var small holdAnswer
	ts.call(http.MethodPost, "/hold", with(_kindFleet, map[string]any{
		"limit_w": 350, "site": map[string]any{"battery": map[string]any{"capacity_wh": 3200}},
	}), &small)
	if !small.Found || *small.DarkHours <= *full.DarkHours {
		t.Errorf("a small battery at 350 W: %+v, want more dark time than %v h", small, *full.DarkHours)
	}

	// A hold plays the model alone: no replay was started.
	var st state
	if ts.call(http.MethodGet, "/state", nil, &st); st.Running {
		t.Error("POST /hold started a replay")
	}

	for name, body := range map[string]map[string]any{
		"no GPUs":            with(_kindFleet, map[string]any{"gpus": nil}),
		"no range":           with(_kindFleet, map[string]any{"min_w": nil, "max_w": nil}),
		"a limit of zero":    with(_kindFleet, map[string]any{"limit_w": 0}),
		"no days":            with(_kindFleet, map[string]any{"days": 0}),
		"too many days":      with(_kindFleet, map[string]any{"days": 400}),
		"a speed too low":    with(_kindFleet, map[string]any{"speed": 1}),
		"a negative margin":  with(_kindFleet, map[string]any{"margin_pct": -1}),
		"a negative base":    with(_kindFleet, map[string]any{"base_w": -1}),
		"an unknown key":     with(_kindFleet, map[string]any{"limit": 200}),
		"a day scale of 200": with(_kindFleet, map[string]any{"day_scale_pct": []float64{200}}),
	} {
		var e holdAnswer
		if code := ts.call(http.MethodPost, "/hold", body, &e); code != http.StatusBadRequest || e.Error == "" {
			t.Errorf("%s: status %d, error %q, want 400 with an error", name, code, e.Error)
		}
	}
}

// Hold on a day worked by hand: the test site with 5,000 W of sun from
// 08:00 to 16:00, played in steps of an hour from 14:00.
func TestHoldOnAHandWorkedDay(t *testing.T) {
	cfg := bestHoldConfig(t, eightHoursOfSun(), true)

	// At 350 W the load is 500 + 8 x 350 = 3,300 W. The sun carries it
	// until 16:00. The battery has 28,800 Wh above its reserve: the 8
	// hours to midnight take 26,400 Wh, and the 2,400 Wh left cannot
	// carry the hour from midnight. The site is dark for the 8 hours until
	// the sun is back at 08:00.
	res, err := mock.Hold(cfg, 8, 500, 350, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.DarkSeconds != 8*3600 || res.GPUEnergyWh != 8*350*16 || res.Hours != 24 || res.LimitW != 350 {
		t.Errorf("held at 350 W: %+v, want 8 dark hours and 44,800 Wh to the GPUs", res)
	}
	// The lowest charge: 32,000 - 26,400 = 5,600 Wh, 17.5%.
	if math.Abs(res.LowestChargePct-17.5) > 1e-9 {
		t.Errorf("held at 350 W: lowest charge %v%%, want 17.5", res.LowestChargePct)
	}

	// At 160 W the night takes exactly what can be spent a point above
	// the reserve: 11%.
	res, err = mock.Hold(cfg, 8, 500, 160, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.DarkSeconds != 0 || res.GPUEnergyWh != 8*160*24 || math.Abs(res.LowestChargePct-11) > 1e-9 {
		t.Errorf("held at 160 W: %+v, want no dark time, 30,720 Wh and a lowest charge of 11%%", res)
	}
	best, err := mock.BestHoldResult(cfg, mock.Fleet{GPUs: 8, BaseW: 500, MinW: 100, MaxW: 350}, 0, 1)
	if err != nil || best != res {
		t.Errorf("the best fixed limit: %+v, %v, want what holding 160 W gives, %+v", best, err, res)
	}

	for name, call := range map[string]func() error{
		"no GPUs":         func() error { _, err := mock.Hold(cfg, 0, 500, 200, 1); return err },
		"a negative base": func() error { _, err := mock.Hold(cfg, 8, -1, 200, 1); return err },
		"no limit":        func() error { _, err := mock.Hold(cfg, 8, 500, 0, 1); return err },
		"no days":         func() error { _, err := mock.Hold(cfg, 8, 500, 200, 0); return err },
	} {
		if call() == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// A recording of several days is listed with the facts of each of its
// days, and its series runs over all of them.
func TestSimListsEachDayOfARecordingOfSeveralDays(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "three-days.csv"), []byte(daysTrace(6, "# days: 2\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	site := testSite(100)
	ts := newTestSim(t, &site, dir)

	var list struct {
		Traces []struct {
			Facts struct {
				Highest float64 `json:"highest_fraction"`
			} `json:"facts"`
			Days []struct {
				FullOutputHours float64 `json:"full_output_hours"`
				Highest         float64 `json:"highest_fraction"`
			} `json:"days"`
		} `json:"traces"`
	}
	if code := ts.call(http.MethodGet, "/traces", nil, &list); code != http.StatusOK || len(list.Traces) != 1 {
		t.Fatalf("GET /traces: %d, %+v", code, list)
	}
	tr := list.Traces[0]
	if len(tr.Days) != 3 || tr.Days[2].Highest != 0.03 || math.Abs(tr.Days[2].FullOutputHours-0.36) > 1e-9 || tr.Facts.Highest != 0.01 {
		t.Errorf("the trace: %+v, want three days, day 3 at 0.03, and day 1 under facts", tr)
	}

	var series struct {
		Fractions []float64 `json:"fractions"`
		Seconds   float64   `json:"seconds_per_point"`
	}
	if code := ts.call(http.MethodGet, "/traces/three-days.csv/series?points=6", nil, &series); code != http.StatusOK ||
		series.Seconds != 43200 || len(series.Fractions) != 6 || series.Fractions[4] != 0.03 {
		t.Errorf("series: %d, %+v, want six parts of twelve hours with day 3's morning at 0.03", code, series)
	}
}

// A request that names an inverter size gets the battery's two rates and
// the inverter's own use in step with it: a site ten times the size with
// the configured rates turns dark while its battery is full.
func TestARequestsInverterSizeCarriesTheRatesAndOwnUse(t *testing.T) {
	site := kindSite()
	ts := newTestSim(t, &site, _traceDir)
	played := func(sizes string) mock.Site {
		t.Helper()
		cfg, err := ts.sim.PlayedConfig(`{"trace": "` + _recordedDay + `"` + sizes + `}`)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Site
	}
	for _, tt := range []struct {
		name, sizes                  string
		chargeW, dischargeW, ownUseW float64
	}{
		{"no site in the request", ``, 6000, 5000, 60},
		{"sizes that name no inverter", `, "site": {"pv_peak_w": 100000, "battery": {"capacity_wh": 320000}}`, 6000, 5000, 60},
		{"the configured inverter size", `, "site": {"rated_ac_w": 5000}`, 6000, 5000, 60},
		{"an inverter ten times the size", `, "site": {"rated_ac_w": 50000}`, 60000, 50000, 600},
		{"an inverter half the size", `, "site": {"rated_ac_w": 2500}`, 3000, 2500, 30},
	} {
		got := played(tt.sizes)
		if math.Abs(got.Battery.MaxChargeW-tt.chargeW) > 1e-6 || math.Abs(got.Battery.MaxDischargeW-tt.dischargeW) > 1e-6 || math.Abs(got.OwnUseW-tt.ownUseW) > 1e-6 {
			t.Errorf("%s: charge %v W, discharge %v W, own use %v W; want %v, %v and %v",
				tt.name, got.Battery.MaxChargeW, got.Battery.MaxDischargeW, got.OwnUseW, tt.chargeW, tt.dischargeW, tt.ownUseW)
		}
	}

	// The recorded sunny day on a site ten times the size, with 32 GPUs
	// held at 200 W on servers that draw 8,000 W. With the configured
	// rates the battery cannot give what the sun leaves uncovered: the
	// site is dark for hours and the battery stays full.
	const tenTimes = `, "site": {"rated_ac_w": 50000, "pv_peak_w": 100000, "battery": {"capacity_wh": 320000}}`
	cfg, err := ts.sim.PlayedConfig(`{"trace": "` + _recordedDay + `"` + tenTimes + `}`)
	if err != nil {
		t.Fatal(err)
	}
	old := cfg
	old.Site.Battery.MaxChargeW, old.Site.Battery.MaxDischargeW, old.Site.OwnUseW = 6000, 5000, 60
	before, err := mock.Hold(old, 32, 8000, 200, 1)
	if err != nil {
		t.Fatal(err)
	}
	if before.DarkSeconds < 10*3600 || before.LowestChargePct < 99 {
		t.Errorf("with the configured rates: dark %v h, lowest charge %v%%; want dark for over 10 h with a battery that stays above 99%%",
			before.DarkSeconds/3600, before.LowestChargePct)
	}
	// With the rates the request now gets it is never dark.
	after, err := mock.Hold(cfg, 32, 8000, 200, 1)
	if err != nil {
		t.Fatal(err)
	}
	if after.DarkSeconds != 0 {
		t.Errorf("with rates that follow the inverter: dark %v h, want none", after.DarkSeconds/3600)
	}
	t.Logf("configured rates: dark %.1f h, lowest charge %.1f%%. Rates that follow the inverter: dark %.1f h, lowest charge %.1f%%",
		before.DarkSeconds/3600, before.LowestChargePct, after.DarkSeconds/3600, after.LowestChargePct)

	// The same over HTTP.
	var held holdAnswer
	code := ts.call(http.MethodPost, "/hold", map[string]any{
		"trace": _recordedDay, "gpus": 32, "base_w": 8000, "limit_w": 200,
		"site": map[string]any{"rated_ac_w": 50000, "pv_peak_w": 100000, "battery": map[string]any{"capacity_wh": 320000}},
	}, &held)
	if code != http.StatusOK || !held.Found || held.DarkHours == nil || *held.DarkHours != 0 {
		t.Errorf("POST /hold for the site ten times the size: %d %+v, want no dark time", code, held)
	}
}
