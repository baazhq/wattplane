package console

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestBreakerSums(t *testing.T) {
	for name, tc := range map[string]struct {
		amps, volts, share float64
		supply             string
		wantW              float64
		wantSum            string
	}{
		"a room on one phase":     {16, 230, 80, _supplySingle, 2944, "16 A × 230 V × 80% = 2.9 kW for your GPUs and servers"},
		"a venue on three phases": {32, 400, 80, _supplyThree, 17736, "1.732 × 400 V × 32 A × 80% = 17.7 kW for your GPUs and servers"},
		"the whole breaker":       {10, 120, 100, _supplySingle, 1200, "10 A × 120 V × 100% = 1.2 kW for your GPUs and servers"},
		"a round number of kW":    {25, 240, 50, _supplySingle, 3000, "25 A × 240 V × 50% = 3 kW for your GPUs and servers"},
	} {
		if got := breakerLimitW(tc.amps, tc.volts, tc.share, tc.supply); got < tc.wantW-0.5 || got >= tc.wantW+0.5 {
			t.Errorf("%s: limit %v W, want %v W to the nearest watt", name, got, tc.wantW)
		}
		if got := breakerSum(tc.amps, tc.volts, tc.share, tc.supply); got != tc.wantSum {
			t.Errorf("%s: sum %q, want %q", name, got, tc.wantSum)
		}
	}
}

// A site with no place stored is shown as the place that matches its
// kind, and so is one whose place and kind do not go together.
func TestPlaceOfASiteWithNoneStored(t *testing.T) {
	for _, tc := range []struct{ place, kind, want string }{
		{"", "", _placeSolar},
		{"", _kindSolar, _placeSolar},
		{"", _kindGrid, _placeShared},
		{_placeRack, _kindGrid, _placeRack},
		{_placeRoom, _kindGrid, _placeRoom},
		{_placeVenue, _kindGrid, _placeVenue},
		{_placeRack, _kindSolar, _placeSolar},
		{_placeSolar, _kindGrid, _placeShared},
		{"garage", _kindGrid, _placeShared},
	} {
		if got := placeOf(tc.place, tc.kind).Value; got != tc.want {
			t.Errorf("place %q on a %q site is shown as %q, want %q", tc.place, tc.kind, got, tc.want)
		}
	}

	// A solar site made before places were stored opens as "Solar and
	// battery", and a grid site as a shared connection.
	tc := newTestConsole(t)
	b := tc.signedIn()
	tc.inv.mu.Lock()
	tc.inv.stored[_keySiteName] = "North yard"
	tc.inv.mu.Unlock()
	says(t, b.get("/settings").body, `name="place" value="solar_battery" checked`, `data-place-fields="shared" hidden`)
	tc.gridSite("1800")
	says(t, b.get("/settings").body, `name="place" value="shared" checked`, `data-place-fields="solar_battery" hidden`)
}

func TestEachPlaceCanBeChosenOnCreateSite(t *testing.T) {
	for place, tcase := range map[string]struct {
		fields url.Values
		want   string
	}{
		_placeRack: {url.Values{"rack_kw": {"3"}}, "site.connection_limit=3000 site.kind=grid site.name=North yard site.place=rack"},
		_placeRoom: {url.Values{"amps": {"16"}, "volts": {"230"}, "supply": {"single_phase"}, "share": {"80"}},
			"site.breaker_amps=16 site.breaker_share=80 site.connection_limit=2944 site.kind=grid site.name=North yard site.place=room site.supply=single_phase site.voltage=230"},
		_placeVenue: {url.Values{"amps": {"32"}, "volts": {"400"}, "supply": {"three_phase"}, "share": {"80"}},
			"site.breaker_amps=32 site.breaker_share=80 site.connection_limit=17736 site.kind=grid site.name=North yard site.place=venue site.supply=three_phase site.voltage=400"},
		_placeShared: {url.Values{"limit": {"4.5"}}, "site.connection_limit=4500 site.kind=grid site.name=North yard site.place=shared"},
		_placeSolar: {url.Values{"pv": {"8"}, "inverter": {"5"}, "battery": {"20"}, "reserve": {"15"}},
			"site.battery_capacity=20000 site.battery_reserve=15 site.kind=solar_battery site.name=North yard site.place=solar_battery site.pv_peak=8000 site.rated_ac=5000"},
	} {
		t.Run(place, func(t *testing.T) {
			tc := newTestConsole(t)
			b := tc.signedIn()
			page := b.get("/create-site")
			p, _ := placeNamed(place)
			says(t, page.body, "Where are your GPUs?", `name="place" value="`+place+`"`, ">"+p.Name+"<", ">"+p.Line+"<")
			v := tcase.fields
			v.Set("token", b.token(page))
			v.Set("name", "North yard")
			v.Set("place", place)
			a := b.post("/create-site", v)
			if a.status != http.StatusSeeOther || a.location != "/gpus/add" {
				t.Fatalf("Create site = %d to %q, want 303 to /gpus/add: %s", a.status, a.location, a.body)
			}
			if got := tc.inv.storedSettings(); got != tcase.want {
				t.Errorf("stored %q\n  want %q", got, tcase.want)
			}
			says(t, b.get("/settings").body, `name="place" value="`+place+`" checked`)
		})
	}
}

func TestARoomAsksForItsBreaker(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()
	page := b.get("/create-site")
	says(t, page.body, "Breaker, amps", ">Voltage<", ">Supply<", "Single-phase", "Three-phase", "Share of the breaker to use, %",
		"A load that runs all day is usually kept to 80% of the breaker. Check the rule where you are.",
		`id="share" name="share" type="text" inputmode="decimal" value="80"`, `id="volts" name="volts" type="text" inputmode="decimal" value=""`,
		`data-place-fields="room venue" hidden`, "data-breaker-sum", "Power for the rack, kW")
	token := b.token(page)
	room := func(amps, volts, share string) url.Values {
		return url.Values{"token": {token}, "name": {"North yard"}, "place": {"room"},
			"amps": {amps}, "volts": {volts}, "supply": {"single_phase"}, "share": {share}}
	}

	for name, bad := range map[string]struct {
		form url.Values
		says string
	}{
		"no amps":       {room("0", "230", "80"), "Enter a number of amps above 0."},
		"amps below 0":  {room("-16", "230", "80"), "Enter a number of amps above 0."},
		"no volts":      {room("16", "", "80"), "Enter a number of volts above 0."},
		"volts below 0": {room("16", "-230", "80"), "Enter a number of volts above 0."},
		"no share":      {room("16", "230", "0"), "Enter a percentage from 1 to 100."},
		"a share over":  {room("16", "230", "101"), "Enter a percentage from 1 to 100."},
	} {
		got := b.post("/create-site", bad.form)
		if got.status != http.StatusBadRequest {
			t.Errorf("%s: Create site = %d, want 400", name, got.status)
		}
		says(t, got.body, bad.says, `name="place" value="room" checked`)
		if stored := tc.inv.storedSettings(); stored != "" {
			t.Errorf("%s: a refused form stored %q", name, stored)
		}
	}

	if a := b.post("/create-site", room("16", "230", "80")); a.status != http.StatusSeeOther {
		t.Fatalf("Create site = %d, want 303: %s", a.status, a.body)
	}
	if got := tc.inv.storedSettings(); !strings.Contains(got, "site.connection_limit=2944 ") {
		t.Errorf("stored %q, want a limit of 2944 W", got)
	}
	// Settings opens with the four inputs again, and shows the sum.
	settings := b.get("/settings").body
	says(t, settings, `name="place" value="room" checked`, `name="amps" type="text" inputmode="decimal" value="16"`,
		`name="volts" type="text" inputmode="decimal" value="230"`, `name="supply" value="single_phase" checked`,
		`name="share" type="text" inputmode="decimal" value="80"`, "16 A × 230 V × 80% = 2.9 kW for your GPUs and servers")
	saysNot(t, settings, `data-place-fields="room venue" hidden`)
}

// runToItsEnd starts a replay on the grid site stored and plays it to
// its end with the servers and GPUs under limitW.
func (tc *testConsole) runToItsEnd(t *testing.T, b *browser, limitW float64) {
	t.Helper()
	if got := b.post("/replay/start", gridFields(b, "", "", "")); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303: %s", got.status, got.body)
	}
	for _, at := range []struct {
		day  int
		hhmm string
	}{{1, "14:00"}, {1, "22:00"}, {2, "06:00"}, {2, "14:00"}} {
		tc.step(tick{site: tc.gridTime(at.day, at.hhmm), meter: true, ceilingW: limitW, firmW: 400, limitW: 300, rule: "supply"})
	}
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}
}

func TestPagesAreWordedForThePlace(t *testing.T) {
	tc, b := newReplayConsole(t)
	settings := b.get("/settings")
	a := b.post("/settings", url.Values{"token": {b.token(settings)}, "name": {"North yard"}, "place": {"rack"}, "rack_kw": {"3"}})
	if a.status != http.StatusSeeOther {
		t.Fatalf("Save changes = %d, want 303: %s", a.status, a.body)
	}

	// The Replay page of a rack has the line about the day, with the
	// limit named for the place.
	page := b.get("/replay").body
	says(t, page, "This day has nothing else on the connection", "so the rack&#39;s power is all there is to share", ">Rack power<", ">3 kW<",
		"Speed: one day takes", "Release power from idle GPUs", "Apply a budget from outside")
	saysNot(t, page, "Choose a day to replay", ">Connection limit<")

	if got := b.post("/replay/start", gridFields(b, "", "", "")); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303: %s", got.status, got.body)
	}
	if got := tc.inv.lastRun().GetSite().GetPlace(); got != _placeRack {
		t.Fatalf("the run's place = %q, want rack", got)
	}
	tc.step(tick{site: tc.gridTime(1, "14:00"), meter: true, ceilingW: 3000, firmW: 400, limitW: 300, rule: "supply"})
	running := b.get("/replay/run").body
	says(t, running, ">Data centre rack<", ">Rack power<", "The rack may carry 3 kW", "Rack power 3 kW.")
	saysNot(t, running, ">Connection limit<", "the other load takes")
	for _, at := range []struct {
		day  int
		hhmm string
	}{{1, "22:00"}, {2, "06:00"}, {2, "14:00"}} {
		tc.step(tick{site: tc.gridTime(at.day, at.hhmm), meter: true, ceilingW: 3000, firmW: 400, limitW: 300, rule: "supply"})
	}
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}
	over := b.get("/").body
	says(t, over, ">Data centre rack<", "The site stayed under the rack&#39;s power.", ">Stayed under the rack&#39;s power<",
		"At every reading the servers and the GPUs&#39; limits were together at or under 3 kW.", "Rack power, 3 kW", ">Rack power<")
	saysNot(t, over, "Stayed under the connection limit", "Connection limit, 3 kW")
}

func TestARunKeepsThePlaceItRanOn(t *testing.T) {
	tc, b := newReplayConsole(t)
	settings := b.get("/settings")
	a := b.post("/settings", url.Values{"token": {b.token(settings)}, "name": {"North yard"}, "place": {"room"},
		"amps": {"16"}, "volts": {"230"}, "supply": {"single_phase"}, "share": {"80"}})
	if a.status != http.StatusSeeOther {
		t.Fatalf("Save changes = %d, want 303: %s", a.status, a.body)
	}
	tc.runToItsEnd(t, b, 2944)
	says(t, b.get("/").body, ">Room or closet<", ">Stayed under the breaker<", "The site stayed under the breaker.", "Breaker, 2.94 kW")

	// The room becomes a shared connection: the run is still the room's.
	settings = b.get("/settings")
	a = b.post("/settings", url.Values{"token": {b.token(settings)}, "name": {"North yard"}, "place": {"shared"}, "limit": {"2.944"}})
	if a.status != http.StatusSeeOther {
		t.Fatalf("Save changes = %d, want 303: %s", a.status, a.body)
	}
	over := b.get("/").body
	says(t, over, ">Room or closet<", ">Stayed under the breaker<", ">Connection limit<")
	saysNot(t, over, ">Shared connection<", "Stayed under the connection limit")
	if got := tc.inv.lastRun().GetSite().GetPlace(); got != _placeRoom {
		t.Errorf("the kept run's place = %q, want room", got)
	}
	// The breaker's inputs stay stored, for a change back.
	if got := tc.inv.storedSettings(); !strings.Contains(got, "site.breaker_amps=16") || !strings.Contains(got, "site.place=shared") {
		t.Errorf("stored %q after the change to a shared connection", got)
	}
}
