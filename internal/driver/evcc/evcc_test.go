// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package evcc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/site"
)

// The files under testdata are answers of evcc 0.321.1 to GET /api/state,
// saved as they came:
//
//	day.json, night.json      evcc reading wattplane-sim through its
//	                          SunSpec hybrid inverter entry: no battery size
//	stopped-both-zero.json    the same after the simulator was stopped
//	stopped-battery-late.json the same on another run, one reading earlier
//	fatal.json                a device evcc could not start
//	battery-size.json         evcc's demo devices, a battery of 13.5 kWh
//	solar-below-battery.json  the same with the solar at 1,480 W and the
//	                          battery taking 1,500 W
//	two-batteries.json        two demo batteries, one with a size
//	no-battery.json, no-solar.json, nothing.json
//	                          demo devices with one or both left out

// serve answers GET /api/state with a saved state.
func serve(t *testing.T, file string) *Client {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	return serveBody(t, http.StatusOK, string(body))
}

func serveBody(t *testing.T, status int, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/state" {
			t.Errorf("evcc was asked %s %s, want GET /api/state", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &Client{URL: srv.URL + "/", Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}
}

const _staleAfter = 15 * time.Second

// read is one read of a saved state and its check.
func read(t *testing.T, file string) (State, error) {
	t.Helper()
	state, err := serve(t, file).Read(context.Background())
	if err != nil {
		return state, err
	}
	return state, state.Check(_staleAfter)
}

func wantWord(t *testing.T, what string, err error, word string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: no error, want %s", what, word)
	}
	if got := WordOf(err); got != word {
		t.Fatalf("%s: the word is %q, want %q: %v", what, got, word, err)
	}
	if !strings.HasPrefix(err.Error(), word+": ") {
		t.Errorf("%s: the error %q does not start with %q", what, err, word+": ")
	}
}

func TestGoodStates(t *testing.T) {
	for _, tc := range []struct {
		name, file             string
		pv, battery, soc, load float64
		capacityWh             float64
		state                  site.BatteryState
	}{
		// By day the sun gives 6,300 W and the battery takes 6,000 W.
		{"by day", "day.json", 6300, -6000, 50.39, 300, 0, site.BatteryCharging},
		// By night the battery gives the 300 W the site draws.
		{"by night", "night.json", 0, 300, 49.99, 300, 0, site.BatteryDischarging},
		// The solar a little below what the battery takes: a load of 0.
		{"solar below the battery", "solar-below-battery.json", 1480, -1500, 71, 0, 13_500, site.BatteryCharging},
		// A battery size set in evcc, in kWh.
		{"a battery size", "battery-size.json", 5200, -1500, 64, 3700, 13_500, site.BatteryCharging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, err := read(t, tc.file)
			if err != nil {
				t.Fatal(err)
			}
			if state.Interval != 10*time.Second || !state.HasSolar || !state.HasBattery || state.DeviceFailed {
				t.Errorf("state = %+v, want an interval of 10 s with solar and a battery", state)
			}
			if !state.At.Equal(time.Unix(1_800_000_000, 0)) {
				t.Errorf("the state is stamped %s, want the client's clock", state.At)
			}
			r := state.Reading()
			if r.PVW != tc.pv || r.BatteryW != tc.battery || r.SoCPct != tc.soc || r.LoadW != tc.load || r.CapacityWh != tc.capacityWh || r.BatteryState != tc.state {
				t.Errorf("reading = PV %g W, battery %g W, charge %g%%, load %g W, size %g Wh, %s; want %g, %g, %g, %g, %g, %s",
					r.PVW, r.BatteryW, r.SoCPct, r.LoadW, r.CapacityWh, r.BatteryState,
					tc.pv, tc.battery, tc.soc, tc.load, tc.capacityWh, tc.state)
			}
			// What a person types is not the reader's.
			if r.ReservePct != 0 || r.RatedACW != 0 || r.MaxDischargeW != 0 || r.MaxChargeW != 0 || !r.SiteTime.IsZero() || r.Meter {
				t.Errorf("the reading carries more than evcc gave: %+v", r)
			}
		})
	}
}

func TestTheLoadIsWorkedOut(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pv, battery float64
		load        float64
		state       site.BatteryState
	}{
		{"no sun, the battery discharging", 0, 2400, 2400, site.BatteryDischarging},
		{"sun, the battery charging", 6300, -6000, 300, site.BatteryCharging},
		{"both 0", 0, 0, 0, site.BatteryHolding},
		{"a sum below 0", 1480, -1500, 0, site.BatteryCharging},
	} {
		r := State{HasSolar: true, HasBattery: true, PVW: tc.pv, BatteryW: tc.battery}.Reading()
		if r.LoadW != tc.load || r.BatteryState != tc.state {
			t.Errorf("%s: load %g W and %s, want %g W and %s", tc.name, r.LoadW, r.BatteryState, tc.load, tc.state)
		}
	}
}

func TestBatterySize(t *testing.T) {
	// One battery without a size: evcc's battery.capacity is 1 there, the
	// number of batteries. It is not taken as a size.
	state, err := read(t, "day.json")
	if err != nil {
		t.Fatal(err)
	}
	if state.CapacityWh != 0 {
		t.Errorf("a battery without a size reads %g Wh, want 0: battery.capacity is not a size", state.CapacityWh)
	}
	// Two batteries, one with a size: the size of the site is not known.
	state, err = read(t, "two-batteries.json")
	if err != nil {
		t.Fatal(err)
	}
	if state.CapacityWh != 0 {
		t.Errorf("two batteries, one without a size, read %g Wh, want 0", state.CapacityWh)
	}
	if state.BatteryW != 1500 || state.SoCPct != 63 {
		t.Errorf("two batteries read %g W at %g%%, want evcc's own 1500 W at 63%%", state.BatteryW, state.SoCPct)
	}
	// Every battery with a size: added up, in kWh.
	sized, err := parse([]byte(`{"interval":10,"pvPower":0,"battery":{"power":900,"soc":70,"capacity":23.5,
		"devices":[{"capacity":13.5},{"capacity":10}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if sized.CapacityWh != 23_500 {
		t.Errorf("two batteries of 13.5 and 10 kWh read %g Wh, want 23500", sized.CapacityWh)
	}
}

func TestStatesThatAreNoReading(t *testing.T) {
	for _, tc := range []struct{ name, file, word string }{
		{"no battery", "no-battery.json", WordNoBattery},
		{"no solar meter", "no-solar.json", WordNoSolar},
		// With neither, the solar is named first.
		{"no solar and no battery", "nothing.json", WordNoSolar},
		{"a fatal list", "fatal.json", WordDeviceFailed},
		// The inverter stopped answering: both powers at 0, the charge
		// kept.
		{"stopped, both powers 0", "stopped-both-zero.json", WordStale},
		// One reading earlier on another run: the battery still at
		// -6,000 W.
		{"stopped, the battery still charging", "stopped-battery-late.json", WordStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, err := read(t, tc.file)
			wantWord(t, tc.name, err, tc.word)
			var e *Error
			if !errors.As(err, &e) {
				t.Errorf("the error is a %T, want an *Error", err)
			}
			switch tc.file {
			case "nothing.json":
				if state.HasSolar || state.HasBattery {
					t.Errorf("state = %+v, want no solar and no battery", state)
				}
			case "no-solar.json":
				if state.HasSolar || !state.HasBattery {
					t.Errorf("state = %+v, want a battery and no solar", state)
				}
			case "no-battery.json":
				if !state.HasSolar || state.HasBattery {
					t.Errorf("state = %+v, want solar and no battery", state)
				}
			case "fatal.json":
				if !state.DeviceFailed {
					t.Errorf("state = %+v, want a failed device", state)
				}
			case "stopped-both-zero.json":
				if state.PVW != 0 || state.BatteryW != 0 || state.SoCPct != 51.19 {
					t.Errorf("state = %+v, want both powers 0 and the charge kept at 51.19", state)
				}
			case "stopped-battery-late.json":
				if state.PVW != 0 || state.BatteryW != -6000 {
					t.Errorf("state = %+v, want solar 0 and the battery at -6000 W", state)
				}
			}
		})
	}
}

func TestARunningSiteIsNotStale(t *testing.T) {
	for _, s := range []State{
		{PVW: 1, BatteryW: -1},   // a little sun
		{PVW: 0, BatteryW: 1},    // the battery discharging
		{PVW: -5, BatteryW: 300}, // an inverter's own use at night
	} {
		s.HasSolar, s.HasBattery, s.Interval = true, true, 10*time.Second
		if err := s.Check(_staleAfter); err != nil {
			t.Errorf("PV %g W, battery %g W: %v", s.PVW, s.BatteryW, err)
		}
	}
	for _, s := range []State{{PVW: 0, BatteryW: 0}, {PVW: -5, BatteryW: 0}, {PVW: 0, BatteryW: -6000}} {
		s.HasSolar, s.HasBattery, s.Interval = true, true, 10*time.Second
		wantWord(t, "both at 0 or below", s.Check(_staleAfter), WordStale)
	}
}

func TestAnIntervalLongerThanAReadingMayBeOld(t *testing.T) {
	state, err := serve(t, "day.json").Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// evcc refreshes every 10 s.
	wantWord(t, "5 s", state.Check(5*time.Second), WordInterval)
	if err := state.Check(10 * time.Second); err != nil {
		t.Errorf("an interval of 10 s with 10 s allowed: %v", err)
	}
	// The interval comes before the stopped inverter.
	stopped, err := serve(t, "stopped-both-zero.json").Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantWord(t, "stopped, 5 s", stopped.Check(5*time.Second), WordInterval)
}

func TestEvccThatCannotBeRead(t *testing.T) {
	ctx := context.Background()

	_, err := (&Client{}).Read(ctx)
	wantWord(t, "no address", err, WordNotSet)
	var none *Client
	_, err = none.Read(ctx)
	wantWord(t, "no client", err, WordNotSet)

	_, err = serveBody(t, http.StatusInternalServerError, `{"error":"x"}`).Read(ctx)
	wantWord(t, "status 500", err, WordUnreachable)

	_, err = serveBody(t, http.StatusOK, `<html>`).Read(ctx)
	wantWord(t, "not JSON", err, WordUnreachable)

	// A missing path or out-of-range value: battery without soc/power,
	// soc outside 0-100, and a missing or overflowing interval.
	for _, body := range []string{
		`{"interval":10,"pvPower":0,"battery":{"power":300}}`,
		`{"interval":10,"pvPower":0,"battery":{"soc":50}}`,
		`{"interval":10,"pvPower":0,"battery":{"power":300,"soc":-1}}`,
		`{"interval":10,"pvPower":0,"battery":{"power":300,"soc":101}}`,
		`{"pvPower":0,"battery":{"power":300,"soc":50}}`,
		`{"interval":0,"pvPower":0,"battery":{"power":300,"soc":50}}`,
		`{"interval":1e12,"pvPower":0,"battery":{"power":300,"soc":50}}`,
		`{"interval":1e20,"pvPower":0,"battery":{"power":300,"soc":50}}`,
	} {
		_, err = serveBody(t, http.StatusOK, body).Read(ctx)
		wantWord(t, body, err, WordUnreachable)
	}

	// Nothing listens.
	srv := httptest.NewServer(http.NotFoundHandler())
	address := srv.URL
	srv.Close()
	_, err = (&Client{URL: address}).Read(ctx)
	wantWord(t, "nothing listens", err, WordUnreachable)

	// A timeout.
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	start := time.Now()
	_, err = (&Client{URL: slow.URL, Timeout: 50 * time.Millisecond}).Read(ctx)
	wantWord(t, "a timeout", err, WordUnreachable)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("a read with a timeout of 50 ms took %s", took)
	}
}

func TestWordOf(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{failed(WordStale, "x"), WordStale},
		{errors.New("number_missing: site.battery_max_discharge"), "number_missing"},
		{errors.New("inverter 0: read failed"), ""},
		{errors.New("no colon"), ""},
	} {
		if got := WordOf(tc.err); got != tc.want {
			t.Errorf("WordOf(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
