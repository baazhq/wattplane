// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// evccStatus makes the fake controller's /status say what it read of
// evcc. pairs are the keys of "evcc" after url_set and ok.
func (tc *testConsole) evccStatus(evcc map[string]any) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.status == nil {
		tc.status = map[string]any{}
	}
	tc.status["evcc"] = evcc
}

// evccConnected is an evcc that answers with solar and a battery: 5.2 kW
// of sun, a battery at 64%, and its size when sizeWh is above 0.
func evccConnected(sizeWh float64) map[string]any {
	out := map[string]any{
		"url_set": true, "ok": true, "read_at": "2026-12-27T10:00:00Z", "interval_seconds": 10.0,
		"device_failed": false, "has_solar": true, "has_battery": true,
		"pv_w": 5200.0, "battery_w": -1500.0, "soc_pct": 64.0,
	}
	if sizeWh > 0 {
		out["capacity_wh"] = sizeWh
	}
	return out
}

// made follows the real site that was just made, so that the fake's
// stored settings are its own, and returns a browser on its pages.
func (tc *testConsole) made(t *testing.T, b *browser, a answer) *browser {
	t.Helper()
	reals := tc.reals()
	if len(reals) != 1 {
		t.Fatalf("Create site = %d, %d real sites: %s", a.status, len(reals), a.body)
	}
	id := reals[0].GetId()
	if a.status != http.StatusSeeOther || a.location != pageOf(id, "/gpus/add") {
		t.Fatalf("Create site = %d to %q, want 303 to %s", a.status, a.location, pageOf(id, "/gpus/add"))
	}
	nodes := tc.nodes.nodes
	tc.inv.follow(id)
	tc.nodes.set(nodes, nil)
	return b.on(id)
}

// solarForm is New site filled in for a real solar site.
func solarForm(token string) url.Values {
	return url.Values{
		"token": {token}, "source": {_sourceLive}, "place": {_placeSolar}, "name": {"Rooftop"},
		"live_inverter": {"5"}, "battery_power": {"3"}, "live_reserve": {"10"},
		"battery_until": {"08:15"}, "ready_by": {"13:30"},
		"evcc_url": {_testEvccURL}, "time_zone": {"Europe/Berlin"},
	}
}

// _testEvccURL is the evcc address the test install offers.
const _testEvccURL = "http://evcc.internal:7070"

func (tc *testConsole) stored(key string) string {
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	return tc.inv.stored[key]
}

func TestNewSiteOfARealSolarSite(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.srv.cfg.EvccURL = _testEvccURL
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400), nil)
	tc.evccStatus(evccConnected(13_500))

	// The page offers the type to a real site, with its own fields, which
	// open empty, and the box.
	page := b.get("/sites/new?type=solar_battery")
	says(t, page.body, `name="place" value="solar_battery" checked`,
		`data-place-fields="solar_battery" data-source-fields="live" hidden`,
		`>Inverter</label>`, "The most it can deliver at once.",
		`>Battery power</label>`, "The most the battery can give at once.",
		`>Reserve</label>`, "Where your inverter stops using the battery.",
		`>Battery must last until</label>`, "When the sun alone can run the GPUs again. HH:MM, optional.",
		`>Battery ready by</label>`, "When it should hold the night&#39;s energy. HH:MM, optional.",
		`name="live_inverter" type="text" inputmode="decimal" value=""`, `name="live_reserve" type="text" inputmode="decimal" value=""`,
		`name="battery_until" type="text" value=""`,
		`data-evcc-box data-src="/sites/new/evcc"`, `data-evcc-state="connected" data-size-kwh="13.5"`,
		`>evcc address</label>`, `name="evcc_url"`, `value="`+_testEvccURL+`"`, "data-evcc-check", ">Check<", `name="time_zone"`,
		">Inverter and battery<", ">Connected<", ">Solar now<", ">5.2 kW<", ">Battery now<", ">64%<", ">Battery size<", ">13.5 kWh<")
	saysNot(t, page.body, "Connect evcc")
	token := b.token(page)

	// The box alone, as "Check" reads it.
	part := b.get("/sites/new/evcc?url=" + url.QueryEscape(_testEvccURL))
	if part.status != http.StatusOK {
		t.Fatalf("GET /sites/new/evcc = %d", part.status)
	}
	says(t, part.body, `data-evcc-state="connected"`, ">Connected<", ">13.5 kWh<")
	saysNot(t, part.body, "<html", "<form")

	// An empty reserve is refused: nothing fills it.
	form := solarForm(token)
	form.Set("live_reserve", "")
	a := b.post("/sites/new", form)
	if a.status != http.StatusBadRequest || len(tc.reals()) != 0 {
		t.Fatalf("an empty reserve = %d, %d real sites: want 400 and none", a.status, len(tc.reals()))
	}
	says(t, a.body, "Enter a percentage from 0 to 50.", `name="source" value="live" checked`, `name="live_inverter" type="text" inputmode="decimal" value="5"`)

	// The times are checked when typed.
	form = solarForm(token)
	form.Set("battery_until", "8.15")
	says(t, b.post("/sites/new", form).body, "Enter a time such as 07:30.")
	form = solarForm(token)
	form.Set("ready_by", "08:45")
	says(t, b.post("/sites/new", form).body, "Enter a time at least an hour after &#34;Battery must last until&#34;.")
	form = solarForm(token)
	form.Set("battery_until", "")
	says(t, b.post("/sites/new", form).body, "Enter &#34;Battery must last until&#34; too.")

	// New site says nothing of what GPUs draw: a real site has no GPU
	// servers until it is made, so no limit is refused for them.
	form = solarForm(token)
	form.Set("name", "")
	a = b.post("/sites/new", form)
	saysNot(t, a.body, "GPUs and their servers draw", "A full battery runs them")

	// Stored: what a person typed, and the two times. Not the size: evcc
	// gives it.
	a = b.post("/sites/new", solarForm(token))
	b = tc.made(t, b, a)
	for key, want := range map[string]string{
		_keySiteEvccURL: _testEvccURL, _keySiteTimeZone: "Europe/Berlin",
		_keySiteSource: _sourceLive, _keySitePlace: _placeSolar, _keySiteKind: _kindSolar, _keySiteName: "Rooftop",
		_keySiteRatedAC: "5000", _keySiteMaxDischarge: "3000", _keySiteReserve: "10",
		_keyBatteryUntil: "08:15", _keyReadyBy: "13:30", _keySiteBattery: "", _keySitePVPeak: "",
	} {
		if got := tc.stored(key); got != want {
			t.Errorf("stored %s = %q, want %q", key, got, want)
		}
	}

	// The Site page has the same fields with what is stored, and the box.
	site := b.get("/site").body
	says(t, site, "data-real-site", `data-source="live"`, `name="live_inverter" type="text" inputmode="decimal" value="5"`,
		`name="battery_power" type="text" inputmode="decimal" value="3"`, `name="live_reserve" type="text" inputmode="decimal" value="10"`,
		`name="battery_until" type="text" value="08:15"`, `name="ready_by" type="text" value="13:30"`, ">Inverter and battery<", ">Connected<")
	// With its own servers on it, an inverter that gives less than the
	// GPUs need at their lowest is refused: four GPUs and two servers
	// draw 0.9 kW at their lowest.
	low := solarForm(b.token(b.get("/site")))
	low.Set("live_inverter", "0.5")
	a = b.post("/site", low)
	if a.status != http.StatusBadRequest || tc.stored(_keySiteRatedAC) != "5000" {
		t.Fatalf("an inverter under the lowest draw = %d, stored %q", a.status, tc.stored(_keySiteRatedAC))
	}
	says(t, a.body, `data-look="error"`, "The inverter gives only 0.5 kW. The GPUs need 0.9 kW at their lowest.")
	a = b.post("/site", url.Values{"token": {b.token(b.get("/site"))}, "name": {"Rooftop"},
		"live_inverter": {"6"}, "battery_power": {"4"}, "live_reserve": {"15"}, "battery_until": {""}, "ready_by": {""},
		"evcc_url": {_testEvccURL}, "time_zone": {"Europe/Berlin"}})
	if a.status != http.StatusSeeOther {
		t.Fatalf("Save the site = %d: %s", a.status, a.body)
	}
	if got := tc.stored(_keySiteRatedAC) + " " + tc.stored(_keySiteMaxDischarge) + " " + tc.stored(_keySiteReserve) + " [" + tc.stored(_keyBatteryUntil) + tc.stored(_keyReadyBy) + "]"; got != "6000 4000 15 []" {
		t.Errorf("after Save the site stores %q, want 6000 4000 15 []", got)
	}
}

func TestNewSiteWarnsOfNoNightTimes(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.srv.cfg.EvccURL = _testEvccURL
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400), nil)
	tc.evccStatus(evccConnected(13_500))
	form := solarForm(b.token(b.get("/sites/new")))
	form.Set("battery_until", "")
	form.Set("ready_by", "")
	form.Set("name", "")
	a := b.post("/sites/new", form)
	says(t, a.body, `data-look="warn"`, "No night times. The GPUs use the battery freely until its reserve.")
	// It warns, and is stored with it.
	form.Set("name", "Rooftop")
	tc.made(t, b, b.post("/sites/new", form))
	if tc.stored(_keyBatteryUntil) != "" || tc.stored(_keyReadyBy) != "" {
		t.Errorf("night times stored: %q %q", tc.stored(_keyBatteryUntil), tc.stored(_keyReadyBy))
	}
}

func TestABatterySizeEvccDoesNotGiveIsAsked(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.srv.cfg.EvccURL = _testEvccURL
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400), nil)
	tc.evccStatus(evccConnected(0))
	page := b.get("/sites/new?type=solar_battery")
	says(t, page.body, `data-evcc-state="connected" data-size-kwh="0"`, ">Solar now<", ">Battery now<", `>Battery</label>`, `name="live_battery"`, `aria-describedby="live-batt-help"`, "The total it can store, in kWh.")
	saysNot(t, page.body, ">Battery size<")

	form := solarForm(b.token(page))
	a := b.post("/sites/new", form)
	if a.status != http.StatusBadRequest {
		t.Fatalf("no size typed = %d, want 400", a.status)
	}
	says(t, a.body, "Enter a number of kWh above 0.")
	form.Set("live_battery", "20")
	form.Set("name", "Rooftop")
	tc.made(t, b, b.post("/sites/new", form))
	if got := tc.stored(_keySiteBattery); got != "20000" {
		t.Errorf("stored site.battery_capacity = %q, want 20000", got)
	}
}

func TestTheBoxSaysWhatEvccHas(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.srv.cfg.EvccURL = _testEvccURL
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400), nil)
	answers := func(solar, battery bool) map[string]any {
		return map[string]any{"url_set": true, "ok": false, "word": "evcc_no_solar", "interval_seconds": 10.0,
			"device_failed": false, "has_solar": solar, "has_battery": battery}
	}
	const typed = "http://192.168.7.20:7070"
	for _, c := range []struct {
		name         string
		evcc         map[string]any
		state, title string
		line         string
	}{
		{"no solar and no battery", answers(false, false), "not-found", "Not found yet", "Add your inverter and battery in evcc. WattPlane reads them from there."},
		{"no battery", answers(true, false), "not-found", "Not found yet", "Add your battery in evcc. WattPlane reads it from there."},
		{"no solar", answers(false, true), "not-found", "Not found yet", "Add your solar in evcc. WattPlane reads it from there."},
		{"a device it could not start", map[string]any{"url_set": true, "ok": false, "word": "evcc_device_failed", "device_failed": true, "has_solar": false, "has_battery": false},
			"failed", "Not working", "evcc could not start a device. Open evcc to see which."},
		{"does not answer", map[string]any{"url_set": true, "ok": false, "word": "evcc_unreachable"}, "down", "Not answering",
			"Nothing answers at this address. The site can still be made, and it reads nothing until evcc answers."},
		{"refreshes too slowly", map[string]any{"url_set": true, "ok": false, "word": "evcc_interval", "interval_seconds": 30.0, "has_solar": true, "has_battery": true},
			"failed", "Too slow", "evcc refreshes every 30 s. WattPlane needs 15 s or less."},
	} {
		tc.evccStatus(c.evcc)
		// The address the install offers is checked when the page opens,
		// and an address typed when "Check" is pressed. Neither stores
		// anything.
		tc.mu.Lock()
		tc.checked = nil
		tc.mu.Unlock()
		tc.inv.changed()
		page := b.get("/sites/new?type=solar_battery")
		says(t, page.body, `data-evcc-state="`+c.state+`"`, ">Inverter and battery<", c.title+"</span>", c.line)
		saysNot(t, page.body, ">Solar now<", ">Connected<", "Connect evcc")
		part := b.get("/sites/new/evcc?url=" + url.QueryEscape(typed))
		says(t, part.body, `data-evcc-state="`+c.state+`"`, c.title+"</span>", c.line)
		tc.mu.Lock()
		checked := strings.Join(tc.checked, " ")
		tc.mu.Unlock()
		if checked != _testEvccURL+" "+typed {
			t.Errorf("%s: the controller checked %q, want the address offered and then the one typed", c.name, checked)
		}
		if calls := tc.inv.changed(); len(calls) != 0 {
			t.Errorf("%s: the check made the calls %v", c.name, calls)
		}
		if strings.Contains(c.line, "Open evcc") || c.state == "not-found" {
			says(t, part.body, `<a href="`+typed+`"`, ">Open evcc<", `target="_blank"`)
		}

		// The site is made all the same: it reads nothing until evcc
		// answers with what a site needs.
		form := solarForm(b.token(page))
		form.Set("evcc_url", typed)
		form.Set("live_battery", "20")
		a := b.post("/sites/new", form)
		reals := tc.reals()
		if a.status != http.StatusSeeOther || len(reals) != 1 {
			t.Fatalf("%s: Create site = %d, %d real sites: want 303 and one", c.name, a.status, len(reals))
		}
		if got := tc.settingsOf(reals[0].GetId()); !strings.Contains(got, "site.evcc_url="+typed+" ") {
			t.Errorf("%s: the site stores %q, want the address typed", c.name, got)
		}
		if a := b.post(pageOf(reals[0].GetId(), "/site/delete"), url.Values{"token": {b.token(page)}}); a.status != http.StatusSeeOther {
			t.Fatalf("%s: delete the site = %d", c.name, a.status)
		}
	}

	// With no address the box has not checked, and no real solar site
	// is made.
	tc.srv.cfg.EvccURL = ""
	page := b.get("/sites/new?type=solar_battery")
	says(t, page.body, `data-evcc-state="unset"`, "Not checked yet</span>", "Type this site&#39;s evcc address and press Check.")
	form := solarForm(b.token(page))
	form.Set("evcc_url", "")
	a := b.post("/sites/new", form)
	if a.status != http.StatusBadRequest || len(tc.reals()) != 0 {
		t.Errorf("a solar site with no evcc address = %d, %d real sites: want 400 and none", a.status, len(tc.reals()))
	}
	says(t, a.body, "Enter this site&#39;s evcc address.")
	form.Set("evcc_url", "evcc.example:7070")
	if a := b.post("/sites/new", form); a.status != http.StatusBadRequest || len(tc.reals()) != 0 {
		t.Errorf("an address that is none = %d, %d real sites: want 400 and none", a.status, len(tc.reals()))
	}

	// A simulated site, and a real rack, are made whatever evcc says.
	a = b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Lab rack"}, "place": {_placeRack}, "rack_kw": {"1.5"}, "time_zone": {"UTC"}})
	if a.status != http.StatusSeeOther {
		t.Fatalf("a real rack with no evcc = %d: %s", a.status, a.body)
	}
}

func TestOpenEvccLeadsToTheLinkOfTheInstall(t *testing.T) {
	says1 := evccSays{URLSet: true}
	ok, yes := true, true
	pv, soc := 75_200.0, 83.0
	size := 320_000.0
	says1.OK, says1.HasSolar, says1.HasBattery, says1.PVW, says1.SoCPct, says1.CapacityWh = &ok, &yes, &yes, &pv, &soc, &size
	box := newEvccBox(says1, true, "http://192.168.1.20:7070", "https://docs.example/", "15s")
	if !box.Numbers() || box.NeedSize() || box.Solar != "75.2 kW" || box.Battery != "83%" || box.Size != "320 kWh" || box.OpenURL != "http://192.168.1.20:7070" {
		t.Errorf("box = %+v", box)
	}
	// An evcc_interval error without a parseable supply_stale_after falls back to a short message.
	slowSays := evccSays{URLSet: true, OK: new(bool), Word: _wordEvccInterval, IntervalSeconds: 30, HasSolar: &yes, HasBattery: &yes}
	slow := newEvccBox(slowSays, true, "http://192.168.1.20:7070", "", "")
	if slow.Numbers() || slow.Title != "Too slow" || slow.Line != "evcc refreshes too slowly." {
		t.Errorf("slow box = %+v", slow)
	}
	// A controller that does not answer.
	down := newEvccBox(evccSays{}, false, "http://192.168.1.20:7070", "", "")
	if down.Numbers() || down.Title != "Not answering" || !strings.Contains(down.Line, "site controller") {
		t.Errorf("box with no controller = %+v", down)
	}
	// With no evcc set there is nothing to open.
	unset := newEvccBox(evccSays{}, true, "http://192.168.1.20:7070", "", "")
	if unset.OpenURL != "" || unset.ConnectURL != "" || unset.Title != "Not connected" {
		t.Errorf("box with no evcc set = %+v", unset)
	}
}

// realSolarSite is a console whose open site is a real one of solar and
// batteries, on real GPUs that take limits, at 06:00 on the site's clock:
// the chart of Live is drawn by the time of day, so a test that started at
// the real one would read other numbers off the page from run to run.
func realSolarSite(t *testing.T) (*testConsole, *browser) {
	t.Helper()
	tc, _ := newReplayConsole(t)
	zone, err := time.LoadLocation(tc.zone)
	if err != nil {
		t.Fatal(err)
	}
	// The 06:00 of the next day: the clock only goes forward, since the
	// browsers' cookie jars go by the real one.
	local := tc.clock.Now().In(zone)
	tc.clock.Advance(time.Date(local.Year(), local.Month(), local.Day()+1, 6, 0, 0, 0, zone).Sub(local))
	site := tc.realSite()
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 400, 400), nil)
	tc.inv.mu.Lock()
	tc.inv.stored[_keySiteSource], tc.inv.stored[_keySiteName] = _sourceLive, "Rooftop"
	tc.inv.stored[_keySitePlace], tc.inv.stored[_keySiteKind] = _placeSolar, _kindSolar
	tc.inv.stored[_keyLimitMode] = _limitAutonomous
	tc.inv.stored[_keySiteEvccURL] = _testEvccURL
	tc.srv.cfg.EvccURL = _testEvccURL
	tc.inv.mu.Unlock()
	return tc, tc.signedIn().on(site)
}

// reads makes the fake controller say how its reads go: the last good
// one ago before now, and the word of the read that failed, empty when
// none did.
func (tc *testConsole) reads(ago time.Duration, failed string) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.status == nil {
		tc.status = map[string]any{}
	}
	tc.status["settings"] = map[string]any{"supply_stale_after": "30s"}
	tc.status["stale"], tc.status["last_read_error"] = failed != "", failed
	tc.status["last_read_at"] = tc.clock.Now().Add(-ago).UTC().Format(time.RFC3339)
}

func TestLivePageOfASolarSite(t *testing.T) {
	tc, b := realSolarSite(t)
	clock := func() string { return tc.clock.Now().In(tc.srv.zones[tc.inv.dataSite]).Format("15:04") }
	record := func(step time.Duration, tk tick) {
		tc.clock.Advance(step)
		tk.site = tc.clock.Now()
		tc.inv.record(tk)
	}

	// What the controller read before the site was made was another
	// site's: the day does not count it. Before the site's own first
	// reading the figures have no number.
	record(time.Minute, tick{limitW: 400, pvW: 9000, chargePct: 5})
	tc.clock.Advance(time.Minute)
	tc.inv.mu.Lock()
	tc.inv.sites[0].CreatedAt = timestamppb.New(tc.clock.Now())
	tc.inv.mu.Unlock()
	tc.reads(2*time.Second, "")
	page := b.get("/live").body
	says(t, page, ">Live<", "Updated 2 s ago", `data-updated="fresh"`, ">Solar<", ">Battery<", ">GPU power<", ">Lowest battery<",
		"No reading today", "GPUs at full power 2 kW", "Solar power and GPU power so far today: no reading yet.")
	saysNot(t, page, "Overshoots", "data-no-reading", "data-source style", "Fixed limit")

	// An hour without sun, the battery falling, and then the sun.
	for i := range 17 {
		record(4*time.Minute, tick{limitW: 400, chargePct: 40 - float64(i)})
	}
	low := clock()
	record(4*time.Minute, tick{limitW: 400, pvW: 3000, chargePct: 24.5})
	up := clock()
	record(4*time.Minute, tick{limitW: 400, pvW: 5200, chargePct: 26})
	peak := clock()
	record(time.Minute, tick{limitW: 400, pvW: 4800, chargePct: 26.2})
	tc.reads(4*time.Second, "")

	page = b.get("/live").body
	says(t, page, "Updated 4 s ago", "4.8 kW", "Peak today 5.2 kW at "+peak, "26%", "Falling about 6% an hour",
		"24%", "Today, at "+low, "100% of full power", up+"</div>\n            <div>Sun up<", ">Night<", "data-band",
		`aria-label="Solar power and GPU power so far today"`, ">GPUs<", ">Solar<", "Firm work keeps power first")
	if n := strings.Count(page, "Sun up"); n != 1 {
		t.Errorf("the sun's return is said %d times, want once", n)
	}
	if n := strings.Count(page, "font-size: 30px"); n != 4 {
		t.Errorf("the page has %d figures, want 4", n)
	}
	saysNot(t, page, "data-no-reading", "Last reading", "No reading", "9 kW", "5%")

	// The part that reloads carries the line beside the title.
	says(t, b.get("/live/live").body, `data-live="source"`, "Updated 4 s ago")
}

func TestLivePageOfASolarSiteWithNoReading(t *testing.T) {
	tc, b := realSolarSite(t)
	tc.srv.cfg.EvccLink = "https://evcc.example/"
	clock := func() string { return tc.clock.Now().In(tc.srv.zones[tc.inv.dataSite]).Format("15:04") }
	record := func(tk tick) {
		tc.clock.Advance(10 * time.Second)
		tk.site = tc.clock.Now()
		tc.inv.record(tk)
	}
	for range 3 {
		record(tick{limitW: 400, pvW: 5200, chargePct: 59})
	}
	tc.reads(time.Second, "")
	b.get("/live")
	last := clock()

	// The inverter stops: evcc answers, with no power from the sun or
	// the battery. After 30 s the reading is too old.
	const failed = "evcc_stale: solar power is 0 W and battery power is 0 W: a site that is running has one of them above 0"
	record(tick{limitW: 400, err: failed})
	record(tick{limitW: 400, err: failed})
	tc.reads(20*time.Second, "")
	saysNot(t, b.get("/live").body, "data-no-reading", "No reading")
	for range 3 {
		record(tick{limitW: 120, err: failed})
	}
	tc.reads(50*time.Second, failed)

	page := b.get("/live").body
	says(t, page, `data-no-reading role="alert"`, "evcc has no reading from the inverter. Every GPU is at its safe limit.",
		`<a href="https://evcc.example/"`, ">Open evcc<", `data-updated="stale"`, ">No reading<",
		"5.2 kW", "59%", "Last reading "+last, "Safe limit, 120 W per GPU", "Every GPU at its safe limit",
		"No reading. Every GPU to its safe limit", "The GPUs fell to their safe limit at ")
	if n := strings.Count(page, "Last reading "+last); n != 2 {
		t.Errorf("%d figures say when the last reading was, want 2", n)
	}
	if n := strings.Count(page, "No reading. Every GPU to its safe limit"); n != 1 {
		t.Errorf("the day says %d times that the readings stopped, want once", n)
	}
	// The GPUs' way down is that one event.
	saysNot(t, page, "lowered to", "Readings are back", "Updated ")

	// The site controller itself not answering is its own bar.
	tc.set(false, false)
	page = b.get("/live").body
	says(t, page, "data-controller-down", "The site controller is not responding. Every GPU is at its safe limit.", ">No reading<")
	saysNot(t, page, "data-no-reading")
	tc.set(true, false)

	// The inverter is back.
	for range 3 {
		record(tick{limitW: 400, pvW: 5000, chargePct: 58})
	}
	tc.reads(time.Second, "")
	page = b.get("/live").body
	says(t, page, "Readings are back", "Updated 1 s ago", "5 kW", "58%", "Sun covers the GPUs. Back to full power")
	saysNot(t, page, "data-no-reading", "Last reading", "fell to their safe limit")
	if n := strings.Count(page, "Readings are back"); n != 1 {
		t.Errorf("the day says %d times that the readings are back, want once", n)
	}

	// The day's event does not claim limits moved when in Recommend only.
	tcRec, bRec := realSolarSite(t)
	tcRec.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400), nil)
	tcRec.inv.mu.Lock()
	tcRec.inv.stored[_keyLimitMode] = _limitRecommend
	tcRec.inv.mu.Unlock()
	recTick := func(tk tick) {
		tcRec.clock.Advance(10 * time.Second)
		tk.site = tcRec.clock.Now()
		tcRec.inv.record(tk)
	}
	recTick(tick{limitW: 400, pvW: 5200, chargePct: 59})
	for range 4 {
		recTick(tick{limitW: 400, err: failed})
	}
	tcRec.reads(50*time.Second, failed)
	recPage := bRec.get("/live").body
	says(t, recPage, "<div>No reading.</div>")
	saysNot(t, recPage, "Every GPU to its safe limit", "Every GPU is at its safe limit.")
}

func TestTheBarOfEachFailedRead(t *testing.T) {
	now := time.Date(2026, 12, 24, 11, 42, 0, 0, time.UTC)
	for _, tt := range []struct{ failed, want, button, url string }{
		{"evcc_unreachable: Get \"http://evcc:7070/api/state\": connection refused", "No reading from evcc for 20 s.", "Open evcc", "https://evcc.example/"},
		{"evcc_not_set: evcc.url is empty", "evcc is not connected.", "Open evcc", "https://evcc.example/"},
		{"evcc_stale: solar power is 0 W", "evcc has no reading from the inverter.", "Open evcc", "https://evcc.example/"},
		{"evcc_device_failed: its state has a fatal list", "evcc could not start a device.", "Open evcc", "https://evcc.example/"},
		{"evcc_interval: evcc refreshes every 30s", "evcc refreshes every 30 s. WattPlane needs 15 s or less.", "Open evcc", "https://evcc.example/"},
		{"evcc_no_solar: no pvPower", "evcc reports no solar.", "Open evcc", "https://evcc.example/"},
		{"evcc_no_battery: battery is null", "evcc reports no battery.", "Open evcc", "https://evcc.example/"},
		{"number_missing: site.battery_max_discharge", "Battery power is not set.", "Open Site", "/site"},
		{"number_missing: site.rated_ac", "Inverter is not set.", "Open Site", "/site"},
		{"number_missing: site.battery_reserve", "Reserve is not set.", "Open Site", "/site"},
		{"number_missing: site.battery_capacity", "Battery is not set.", "Open Site", "/site"},
		{"site_type_unknown: something else", "No reading.", "Open evcc", "https://evcc.example/"},
		{"", "No reading.", "Open evcc", "https://evcc.example/"},
	} {
		ctl := liveControl{Up: true, EvccLink: "https://evcc.example/"}
		ctl.Says.Stale, ctl.Says.LastReadError, ctl.Says.LastReadAt = true, tt.failed, now.Add(-20*time.Second)
		ctl.Says.Settings.SupplyStaleAfter, ctl.Says.Evcc.IntervalSeconds = "15s", 30
		bar := newReadingBar(ctl, now, true)
		if want := tt.want + " Every GPU is at its safe limit."; bar.Text != want || bar.Button != tt.button || bar.URL != tt.url {
			t.Errorf("%q: the bar says %q with %q to %q, want %q with %q to %q", tt.failed, bar.Text, bar.Button, bar.URL, want, tt.button, tt.url)
		}
	}

	// With no address for evcc the bar has no button, and with nothing
	// set on the GPUs it does not say they are at their safe limit.
	ctl := liveControl{Up: true}
	ctl.Says.Stale, ctl.Says.LastReadError = true, "evcc_unreachable: timeout"
	if bar := newReadingBar(ctl, now, false); bar.Text != "No reading from evcc." || bar.Button != "" {
		t.Errorf("the bar says %q with the button %q, want no button", bar.Text, bar.Button)
	}
}

// The plan leaves the sun to the battery for the night: Events on Live
// say so once, and say when the battery is ready, as the running page
// does.
func TestLiveSaysWhenThePlanSavesForTheNight(t *testing.T) {
	tc, b := realSolarSite(t)
	record := func(tk tick) {
		tc.clock.Advance(time.Minute)
		tk.site = tc.clock.Now()
		tc.inv.record(tk)
	}
	tc.inv.mu.Lock()
	tc.inv.sites[0].CreatedAt = timestamppb.New(tc.clock.Now())
	tc.inv.mu.Unlock()

	// Under the rule, but with less sun than the fleet's lowest draw:
	// nothing is being saved, so nothing is said.
	record(tick{limitW: 100, pvW: 200, chargePct: 63, rule: _ruleNightSaving})
	tc.reads(time.Second, "")
	saysNot(t, b.get("/live").body, "Saving for the night", "Battery ready for the night")

	record(tick{limitW: 100, pvW: 5000, chargePct: 64.2, rule: _ruleNightSaving})
	record(tick{limitW: 100, pvW: 5000, chargePct: 66, rule: _ruleNightSaving})
	tc.reads(time.Second, "")
	page := b.get("/live").body
	says(t, page, "Saving for the night. Battery at 64%")
	saysNot(t, page, "Battery ready for the night")
	if n := strings.Count(page, "Saving for the night"); n != 1 {
		t.Errorf("the saving is said %d times, want once", n)
	}

	record(tick{limitW: 400, pvW: 5000, chargePct: 90, rule: "supply"})
	record(tick{limitW: 100, pvW: 5000, chargePct: 89, rule: _ruleNightSaving})
	tc.reads(time.Second, "")
	page = b.get("/live").body
	says(t, page, "Battery ready for the night")
	if n := strings.Count(page, "Saving for the night"); n != 1 {
		t.Errorf("after the battery was ready the saving is said %d times, want once a day", n)
	}
}

// An EV charging site is never a real site: with "Real site" chosen its
// tile cannot be chosen and says so, and a simulated site's tile does
// not.
func TestTheEVTileOfARealSiteSaysSimulatedSitesOnly(t *testing.T) {
	tc, _ := newReplayConsole(t)
	b := tc.signedIn()
	page := b.get("/sites/new")
	says(t, page.body, `hidden>Simulated sites only<`)
	saysNot(t, page.body, `value="shared" disabled`)
	if n := strings.Count(page.body, "Simulated sites only"); n != 1 {
		t.Errorf("%d tiles carry the tag, want only the EV charging site's", n)
	}

	a := b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Chargers"}, "place": {_placeShared}, "limit": {"40"}})
	if a.status != http.StatusBadRequest || len(tc.reals()) != 0 {
		t.Fatalf("a real EV charging site = %d, stored source %q: want 400 and none", a.status, tc.source())
	}
	says(t, a.body, `>Simulated sites only<`, `value="shared" disabled`)
	saysNot(t, a.body, `hidden>Simulated sites only<`)
}
