// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/driver/evcc"
)

// fakeEvcc answers GET /api/state with a saved state of evcc 0.321.1,
// from the reader's testdata.
type fakeEvcc struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	body   []byte
	status int
	asked  int
}

func newFakeEvcc(t *testing.T, file string) *fakeEvcc {
	t.Helper()
	f := &fakeEvcc{t: t, status: http.StatusOK}
	f.serve(file)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.asked++
		if r.Method != http.MethodGet || r.URL.Path != "/api/state" {
			t.Errorf("evcc was asked %s %s, want GET /api/state", r.Method, r.URL.Path)
		}
		w.WriteHeader(f.status)
		_, _ = w.Write(f.body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// serve makes a saved state the answer.
func (f *fakeEvcc) serve(file string) {
	f.t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "driver", "evcc", "testdata", file))
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	f.body, f.status = body, http.StatusOK
	f.mu.Unlock()
}

func (f *fakeEvcc) fail(status int) {
	f.mu.Lock()
	f.status = status
	f.mu.Unlock()
}

func (f *fakeEvcc) times() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

// newSolarRun is a controller with an evcc, on a real solar site whose
// typed numbers are stored: an inverter of 3 kW, a battery that gives
// 3 kW, and a reserve of 20%.
func newSolarRun(t *testing.T, file string) (*liveRun, *fakeEvcc) {
	t.Helper()
	r := newLiveRun(t)
	f := newFakeEvcc(t, file)
	r.srv = r.unsettled(r.sup, Config{
		StaleAfter:      15 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000},
		Evcc:            &evcc.Client{URL: f.srv.URL},
	})
	r.makeSite("live")
	r.set(t, "site.place", "solar_battery", "site.rated_ac", "3000", "site.battery_max_discharge", "3000", "site.battery_reserve", "20",
		"site.evcc_url", f.srv.URL)
	// The settings reach the controller with its first tick, which reads
	// nothing.
	step(t, r.srv)
	return r, f
}

func (r *liveRun) evccStatus() map[string]any {
	r.t.Helper()
	out, _ := r.status()["evcc"].(map[string]any)
	if out == nil {
		r.t.Fatalf("/status has no evcc: %v", r.status())
	}
	return out
}

func (r *liveRun) wantReadError(when, word string) {
	r.t.Helper()
	reading := r.readings(r.t)[0]
	if !strings.HasPrefix(reading.GetError(), word+": ") && reading.GetError() != word {
		r.t.Errorf("%s: the reading's error = %q, want it to start with %q", when, reading.GetError(), word+": ")
	}
	if got, _ := r.status()["last_read_error"].(string); !strings.HasPrefix(got, word) {
		r.t.Errorf("%s: /status last_read_error = %q, want %s", when, got, word)
	}
}

func TestARealSolarSiteIsReadThroughEvcc(t *testing.T) {
	// evcc's demo devices: 5,200 W of sun, the battery taking 1,500 W at
	// 64%, and a size of 13.5 kWh.
	r, f := newSolarRun(t, "battery-size.json")
	reading := r.tick()
	if reading.GetError() != "" {
		t.Fatalf("the read failed: %s", reading.GetError())
	}
	r.wantSource("a real solar site", "evcc")
	if r.sup.reads != 0 {
		t.Errorf("the simulator was read %d times on a real solar site, want never", r.sup.reads)
	}
	if reading.GetPvMw() != 5_200_000 || reading.GetBatteryMw() != -1_500_000 || reading.GetLoadMw() != 3_700_000 || reading.GetMinSocPct() != 64 {
		t.Errorf("reading = PV %d, battery %d, load %d mW at %g%%; want 5200000, -1500000, 3700000 at 64%%",
			reading.GetPvMw(), reading.GetBatteryMw(), reading.GetLoadMw(), reading.GetMinSocPct())
	}
	// What a person typed is laid over it. The sun and the battery give
	// 8,200 W, and the inverter 3,000 W of it.
	if reading.GetRatedAcMw() != 3_000_000 || reading.GetMaxDischargeMw() != 3_000_000 || reading.GetMaxReservePct() != 20 || reading.GetAvailableNowMw() != 3_000_000 {
		t.Errorf("reading = rated %d, discharge %d mW, reserve %g%%, available %d mW; want 3000000, 3000000, 20%%, 3000000",
			reading.GetRatedAcMw(), reading.GetMaxDischargeMw(), reading.GetMaxReservePct(), reading.GetAvailableNowMw())
	}
	if n := len(reading.GetInverters()); n != 1 {
		t.Fatalf("the reading has %d inverters, want 1", n)
	}
	inv := reading.GetInverters()[0]
	if inv.GetInverter() != "evcc" || inv.GetCapacityWh() != 13_500 || inv.GetBatteryState().String() != "BATTERY_STATE_CHARGING" || inv.GetMaxChargeMw() != 0 || inv.GetSiteTime() != nil {
		t.Errorf("inverter = %v, want one named evcc of 13500 Wh, charging, with no site time", inv)
	}
	if reading.OtherLoadMw != nil {
		t.Error("the reading is a meter's")
	}
	// The fleet draws 4,000 W at its fullest: the plan fits it under
	// 3,000 W, as on a rack of that power.
	r.tick()
	r.wantLimits(t, "under 3 kW", 412_000, 475_000)

	st := r.evccStatus()
	for key, want := range map[string]any{
		"url_set": true, "ok": true, "interval_seconds": 10.0, "has_solar": true, "has_battery": true, "device_failed": false,
		"pv_w": 5200.0, "battery_w": -1500.0, "soc_pct": 64.0, "capacity_wh": 13500.0,
	} {
		if st[key] != want {
			t.Errorf("/status evcc.%s = %v, want %v", key, st[key], want)
		}
	}
	if _, has := st["read_at"]; !has {
		t.Error("/status evcc has no read_at")
	}
	for _, key := range []string{"load_w", "word", "error"} {
		if _, has := st[key]; has {
			t.Errorf("/status evcc has %s", key)
		}
	}
	if _, has := r.status()["last_read_at"]; !has {
		t.Error("/status has no last_read_at")
	}
	if f.times() < 3 {
		t.Errorf("evcc was asked %d times in three ticks", f.times())
	}

	// By night the battery gives what the site draws.
	f.serve("night.json")
	r.set(t, "site.battery_capacity", "20000")
	r.tick()
	reading = r.tick()
	if reading.GetError() != "" || reading.GetPvMw() != 0 || reading.GetBatteryMw() != 300_000 || reading.GetLoadMw() != 300_000 {
		t.Errorf("by night: %q, PV %d, battery %d, load %d mW", reading.GetError(), reading.GetPvMw(), reading.GetBatteryMw(), reading.GetLoadMw())
	}
	// Above the reserve the battery gives its 3,000 W.
	if reading.GetAvailableNowMw() != 3_000_000 {
		t.Errorf("by night %d mW is available, want the battery's 3000000", reading.GetAvailableNowMw())
	}
}

func TestTheBatterySizeComesFromEvccOrFromTheSetting(t *testing.T) {
	// One battery without a size: evcc's battery.capacity of 1 is not one.
	r, f := newSolarRun(t, "day.json")
	r.tick()
	r.wantReadError("no size and no setting", "number_missing: site.battery_capacity")
	if st := r.evccStatus(); st["ok"] != true || st["capacity_wh"] != nil {
		t.Errorf("/status evcc = %v, want a good read with no capacity_wh", st)
	}

	// With the setting, its number is the size.
	r.set(t, "site.battery_capacity", "32000")
	r.tick()
	reading := r.tick()
	if reading.GetError() != "" || reading.GetInverters()[0].GetCapacityWh() != 32_000 {
		t.Fatalf("with the setting: %q, size %v, want 32000 Wh", reading.GetError(), reading.GetInverters())
	}

	// Where evcc gives a size, evcc's is used and not the setting.
	f.serve("battery-size.json")
	reading = r.tick()
	if reading.GetError() != "" || reading.GetInverters()[0].GetCapacityWh() != 13_500 {
		t.Errorf("with evcc's size: %q, size %v, want 13500 Wh", reading.GetError(), reading.GetInverters())
	}

	// Two batteries, one without a size: the setting again.
	f.serve("two-batteries.json")
	reading = r.tick()
	if reading.GetError() != "" || reading.GetInverters()[0].GetCapacityWh() != 32_000 {
		t.Errorf("two batteries, one without a size: %q, size %v, want the setting's 32000 Wh", reading.GetError(), reading.GetInverters())
	}
}

func TestANumberNobodyTypedIsMissing(t *testing.T) {
	r, _ := newSolarRun(t, "battery-size.json")
	if reading := r.tick(); reading.GetError() != "" {
		t.Fatalf("with every number: %s", reading.GetError())
	}
	for _, c := range []struct{ key, value string }{
		{"site.battery_reserve", "20"},
		{"site.battery_max_discharge", "3000"},
		{"site.rated_ac", "3000"},
	} {
		r.set(t, c.key, "")
		r.tick()
		r.tick()
		r.wantReadError("no "+c.key, "number_missing: "+c.key)
		r.set(t, c.key, c.value)
		r.tick()
		if reading := r.tick(); reading.GetError() != "" {
			t.Fatalf("with %s stored again: %s", c.key, reading.GetError())
		}
	}
	// A reserve of 0 is a number.
	r.set(t, "site.battery_reserve", "0")
	r.tick()
	if reading := r.tick(); reading.GetError() != "" || reading.GetMaxReservePct() != 0 {
		t.Errorf("a reserve of 0: %q, reserve %g", reading.GetError(), reading.GetMaxReservePct())
	}
}

func TestAStoppedInverterSendsEveryGPUToItsSafeLimit(t *testing.T) {
	r, f := newSolarRun(t, "battery-size.json")
	r.tick()
	r.tick()
	r.wantLimits(t, "with a reading", 412_000, 475_000)

	for _, file := range []string{"stopped-battery-late.json", "stopped-both-zero.json"} {
		f.serve(file)
		r.tick()
		r.wantReadError(file, "evcc_stale")
		if st := r.evccStatus(); st["ok"] != false || st["word"] != "evcc_stale" || st["pv_w"] != 0.0 {
			t.Errorf("%s: /status evcc = %v", file, st)
		}
	}
	// The plan goes on with the last good reading until it is stale.
	r.wantLimits(t, "before the reading is stale", 412_000, 475_000)
	var last int64
	for range 6 {
		last = r.tick().GetId()
	}
	r.wantLimits(t, "stale", 150_000, 300_000)
	for _, d := range r.decisions(t) {
		if d.GetSupplyReadingId() == last && d.GetReason() != "supply_stale" {
			t.Errorf("stale: decision reason %q, want supply_stale", d.GetReason())
		}
	}
	if st := r.status(); st["stale"] != true {
		t.Errorf("/status stale = %v, want true", st["stale"])
	}

	// The inverter answers again.
	f.serve("battery-size.json")
	r.tick()
	if reading := r.tick(); reading.GetError() != "" {
		t.Fatalf("with the inverter back: %s", reading.GetError())
	}
	r.tick()
	r.wantLimits(t, "with the inverter back", 412_000, 475_000)
}

func TestTheWordsOfAnEvccThatGivesNoReading(t *testing.T) {
	r, f := newSolarRun(t, "battery-size.json")
	for _, c := range []struct{ file, word string }{
		{"no-battery.json", "evcc_no_battery"},
		{"no-solar.json", "evcc_no_solar"},
		{"nothing.json", "evcc_no_solar"},
		{"fatal.json", "evcc_device_failed"},
	} {
		f.serve(c.file)
		r.tick()
		r.wantReadError(c.file, c.word)
		if st := r.evccStatus(); st["ok"] != false || st["word"] != c.word {
			t.Errorf("%s: /status evcc = %v", c.file, st)
		}
	}
	if st := r.evccStatus(); st["device_failed"] != true {
		t.Errorf("a fatal list: /status evcc = %v", st)
	}
	f.fail(http.StatusInternalServerError)
	r.tick()
	r.wantReadError("status 500", "evcc_unreachable")
	if st := r.evccStatus(); st["has_solar"] != nil || st["interval_seconds"] != nil {
		t.Errorf("status 500: /status evcc = %v, want no numbers", st)
	}

	// evcc refreshes every 10 s: with readings stale after 5 s, no number
	// is as new as it has to be.
	f.serve("battery-size.json")
	r.set(t, "controller.supply_stale_after", "5s")
	r.tick()
	r.tick()
	r.wantReadError("an interval of 10 s", "evcc_interval")
	r.set(t, "controller.supply_stale_after", "")
	r.tick()
	if reading := r.tick(); reading.GetError() != "" {
		t.Errorf("with 15 s again: %s", reading.GetError())
	}
}

// The evcc of the config file is what New site offers first: the loop of
// the simulated side asks it on every tick. No real site is read through
// it.
func TestTheConfigFilesEvccIsAskedOnTheSimulatedSideAlone(t *testing.T) {
	// A controller with an evcc that has nothing, before any site: New
	// site needs what it has.
	r := newLiveRun(t)
	f := newFakeEvcc(t, "nothing.json")
	r.srv = r.unsettled(r.sup, Config{
		StaleAfter:      15 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000},
		Evcc:            &evcc.Client{URL: f.srv.URL},
	})
	step(t, r.srv)
	if f.times() != 1 {
		t.Errorf("evcc was asked %d times on the tick before the first settings, want once", f.times())
	}
	if st := r.evccStatus(); st["url_set"] != true || st["url"] != f.srv.URL || st["ok"] != false || st["word"] != "evcc_no_solar" || st["has_solar"] != false || st["has_battery"] != false {
		t.Errorf("before a site: /status evcc = %v", st)
	}

	// A simulated site goes on reading the simulator.
	reading := r.tick()
	if reading.GetError() != "" || r.sup.reads != 1 || f.times() != 2 {
		t.Errorf("a simulated site: error %q, %d reads of the simulator, evcc asked %d times", reading.GetError(), r.sup.reads, f.times())
	}

	// A rack has no evcc: the loop that turns to it asks none, and the
	// config file's evcc failing changes nothing.
	r.makeSite("live")
	r.set(t, "site.place", "rack", "site.connection_limit", "3000")
	r.tick()
	asked := f.times()
	f.fail(http.StatusInternalServerError)
	for range 8 {
		reading = r.tick()
		wantMeter(t, "on a rack with evcc failing", reading, 0, 3_000_000, 3_000_000)
	}
	r.wantLimits(t, "on a rack with evcc failing", 412_000, 475_000)
	if got := f.times(); got != asked {
		t.Errorf("on a rack: the config file's evcc was asked %d more times, want none", got-asked)
	}
	if st := r.evccStatus(); st["url_set"] != false || len(st) != 1 {
		t.Errorf("on a rack: /status evcc = %v, want only url_set false", st)
	}
	if r.status()["last_read_error"] != "" {
		t.Errorf("on a rack: last_read_error = %v", r.status()["last_read_error"])
	}
}

// A real solar + battery site is read at the address stored with it, and
// at no other: with none stored its read fails and says so, whatever the
// config file's evcc is.
func TestARealSolarSiteWithNoEvccAddressFailsItsRead(t *testing.T) {
	r := newLiveRun(t)
	f := newFakeEvcc(t, "day.json")
	r.srv = r.unsettled(r.sup, Config{
		StaleAfter:      15 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000},
		Evcc:            &evcc.Client{URL: f.srv.URL},
	})
	r.makeSite("live")
	r.set(t, "site.place", "solar_battery", "site.rated_ac", "3000", "site.battery_max_discharge", "3000", "site.battery_reserve", "20",
		"site.battery_capacity", "13500")
	step(t, r.srv)
	asked := f.times()
	r.tick()
	r.tick()
	r.wantReadError("no address stored", "evcc_not_set")
	if got := r.readings(t)[0].GetError(); !strings.Contains(got, "site.evcc_url") {
		t.Errorf("the failed read does not name the setting: %q", got)
	}
	if got := f.times(); got != asked {
		t.Errorf("the config file's evcc was asked %d times for the real site, want never", got-asked)
	}
	if st := r.evccStatus(); st["url_set"] != false || len(st) != 1 {
		t.Errorf("/status evcc = %v, want only url_set false", st)
	}
	// The address is stored: the next tick but one reads the site there.
	r.set(t, "site.evcc_url", f.srv.URL)
	r.tick()
	if reading := r.tick(); reading.GetError() != "" {
		t.Errorf("with the address stored: %s", reading.GetError())
	}
	if st := r.evccStatus(); st["url"] != f.srv.URL || st["ok"] != true {
		t.Errorf("with the address stored: /status evcc = %v", st)
	}
}

func TestARealSiteDoesNotGoOnWithTheSimulatorsReading(t *testing.T) {
	// A simulated site with a good reading of the simulator. Then a real
	// solar site is made, on an evcc whose inverter has stopped.
	r := newLiveRun(t)
	f := newFakeEvcc(t, "stopped-both-zero.json")
	r.srv = r.unsettled(r.sup, Config{
		StaleAfter:      15 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000},
		Evcc:            &evcc.Client{URL: f.srv.URL},
	})
	step(t, r.srv)
	if reading := r.tick(); reading.GetError() != "" {
		t.Fatalf("the simulator's read failed: %s", reading.GetError())
	}
	if stale, _ := r.status()["stale"].(bool); stale {
		t.Fatalf("with the simulator read the supply is stale")
	}

	r.makeSite("live")
	r.set(t, "site.place", "solar_battery", "site.rated_ac", "3000", "site.battery_max_discharge", "3000", "site.battery_reserve", "20",
		"site.evcc_url", f.srv.URL)
	// The tick that brings the settings has read the simulator before it
	// knows: it stores no reading. From the next one the supply is
	// evcc's, and evcc has no reading: the simulator's last one is a few
	// seconds old, and is not gone on with.
	before := len(r.readings(t))
	step(t, r.srv)
	if n := len(r.readings(t)); n != before {
		t.Errorf("the tick that learnt of the real site stored %d readings, want none", n-before)
	}
	reading := r.tick()
	r.wantReadError("a stopped inverter", evcc.WordStale)
	st := r.status()
	if stale, _ := st["stale"].(bool); !stale {
		t.Errorf("/status stale = false one tick after the site became a real one with no reading, want true")
	}
	if has, _ := st["has_supply"].(bool); has {
		t.Errorf("/status still has the simulator's supply: %v", st["supply"])
	}
	if reading.GetBudgetMw() != 0 && reading.BudgetMw != nil {
		t.Errorf("the failed reading has a budget of %d mW, want none", reading.GetBudgetMw())
	}
	r.wantLimits(t, "a real site with no reading yet", 150_000, 300_000)
}

// An EV charging site is never a real site: evcc cannot say when a
// charger stops answering. With an evcc that answers too, its read
// fails, and every GPU goes to its safe limit.
func TestARealEVChargingSiteFailsItsReadWithEvccSetToo(t *testing.T) {
	r, _ := newSolarRun(t, "battery-size.json")
	if reading := r.tick(); reading.GetError() != "" {
		t.Fatalf("the solar site's read failed: %s", reading.GetError())
	}
	r.set(t, "site.place", "shared", "site.connection_limit", "3000")
	r.tick()
	r.tick()
	r.wantReadError("a real EV charging site with evcc set", "site_type_unknown")
	r.wantSource("a real EV charging site with evcc set", "none")
	if r.sup.reads != 0 {
		t.Errorf("the simulator was read %d times, want never", r.sup.reads)
	}
}

// evccCheck is the Supervisor's POST /evcc/check for an address.
func evccCheck(t *testing.T, v *Supervisor, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	v.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/evcc/check", strings.NewReader(body)))
	var out map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return rec.Code, out
}

func TestTheCheckReadsAnAddressOnceAndStoresNothing(t *testing.T) {
	r := newLiveRun(t)
	side := r.unsettled(r.sup, Config{StaleAfter: 15 * time.Second, Evcc: &evcc.Client{Timeout: time.Second}})
	v := NewSupervisor(side, nil, nil, 0, log.New(io.Discard, "", 0))

	f := newFakeEvcc(t, "day.json")
	code, out := evccCheck(t, v, `{"url": "`+f.srv.URL+`"}`)
	says, _ := out["evcc"].(map[string]any)
	if code != http.StatusOK || says["ok"] != true || says["has_solar"] != true || says["has_battery"] != true || says["url"] != f.srv.URL {
		t.Fatalf("the check of an evcc that answers = %d %v", code, out)
	}
	if out["supply_stale_after"] != "15s" {
		t.Errorf("supply_stale_after = %v, want 15s", out["supply_stale_after"])
	}
	if f.times() != 1 {
		t.Errorf("evcc was asked %d times, want once", f.times())
	}

	// Each state that is no reading has the word a loop would give it.
	for file, word := range map[string]string{"nothing.json": evcc.WordNoSolar, "no-battery.json": evcc.WordNoBattery, "fatal.json": evcc.WordDeviceFailed} {
		f.serve(file)
		_, out := evccCheck(t, v, `{"url": "`+f.srv.URL+`"}`)
		if says, _ := out["evcc"].(map[string]any); says["ok"] != false || says["word"] != word {
			t.Errorf("%s: the check says %v, want the word %s", file, out, word)
		}
	}

	// Nothing answers at the address.
	f.srv.Close()
	code, out = evccCheck(t, v, `{"url": "`+f.srv.URL+`"}`)
	if says, _ := out["evcc"].(map[string]any); code != http.StatusOK || says["ok"] != false || says["word"] != evcc.WordUnreachable {
		t.Errorf("the check of an address where nothing answers = %d %v, want %s", code, out, evcc.WordUnreachable)
	}

	// What is no address is refused, and nothing is asked.
	for _, body := range []string{`{"url": ""}`, `{"url": "evcc:7070"}`, `{"url": "file:///etc/passwd"}`, `not json`} {
		if code, out := evccCheck(t, v, body); code != http.StatusBadRequest {
			t.Errorf("%s: the check answers %d %v, want 400", body, code, out)
		}
	}

	// The simulated side's loop asks no evcc, and its status has none.
	step(t, side)
	if got, _ := side.Status()["evcc"].(map[string]any); got["url_set"] != false {
		t.Errorf("the simulated side's /status evcc = %v, want no address", got)
	}
}
