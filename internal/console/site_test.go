// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// siteValues is the form of "Create your site" and Settings.
func siteValues(token, name, pv, inverter, battery, reserve string) url.Values {
	return url.Values{
		"token": {token}, "name": {name}, "pv": {pv}, "inverter": {inverter}, "battery": {battery}, "reserve": {reserve},
	}
}

// stripTags takes the tags out of a part of a page.
func stripTags(html string) string {
	var out strings.Builder
	in := false
	for _, r := range html {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
			out.WriteRune(' ')
		case !in:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func TestANewSiteOpensOnReplay(t *testing.T) {
	tc := newTestConsole(t)
	tc.inv.sites = nil
	tc.nodes.set(replayNodes(400, 400), nil)
	b := tc.browser()

	// Sign-in leads to Sites, and with no site that is New site, filled
	// in from the simulator's site.
	if a := b.signIn(_testEmail, _testPassword); a.location != "/sites" {
		t.Fatalf("sign-in leads to %q, want /sites", a.location)
	}
	if a := b.get("/sites"); a.status != http.StatusOK || !strings.Contains(a.body, "No site yet.") {
		t.Fatalf("GET /sites with no site = %d to %q", a.status, a.location)
	}
	if a := b.get("/create-site"); a.status != http.StatusSeeOther || a.location != "/sites/new" {
		t.Errorf("the old address of New site = %d to %q", a.status, a.location)
	}
	page := b.get("/sites/new")
	if page.status != http.StatusOK {
		t.Fatalf("GET /sites/new = %d", page.status)
	}
	says(t, page.body, "<title>WattPlane Console: New site</title>", "New site", "Site type",
		`name="place" value="solar_battery" checked`, `name="place" value="shared"`,
		"Solar &#43; battery", "What the sun and battery can give.", "EV charging site", "What the chargers leave unused.",
		// Five types in two groups, each one to be chosen.
		">The limit is fixed<", ">The limit moves<",
		"Data center rack", "A set amount of power per rack.", "Room or closet", "One wall circuit behind a breaker.",
		"Temporary venue", "The power you are given.",
		`name="place" value="rack"`, `name="place" value="room"`, `name="place" value="venue"`,
		">Rack power<", ">Breaker, amps<", ">Breaker share<",
		`id="site-name" name="name" type="text" value=""`,
		`id="pv" name="pv" type="text" inputmode="decimal" value="8"`,
		`id="inv" name="inverter" type="text" inputmode="decimal" value="5"`,
		`id="batt" name="battery" type="text" inputmode="decimal" value="20"`,
		`id="reserve" name="reserve" type="text" inputmode="decimal" value="15"`,
		">Grid connection<", ">Charger peak<", ">kW<", ">kWh<",
		// The line under the fields, from the fleet: 4 GPUs of 120 to
		// 400 W on two servers of 200 W.
		"4 GPUs and their servers draw 0.9 to 2 kW. A full battery runs them at full power for about 9 hours.",
		`<a href="/sites" aria-current="page"`, `href="https://docs.example/README.md"`)
	// No type is held back, and the side menu holds no page of a site.
	saysNot(t, page.body, "Coming soon", "Data centre rack", "Room or venue", `href="/replay"`, `href="/site"`,
		"Other load", "Where are your GPUs")

	// Each number must be above zero, the reserve from 0 to 50, and the
	// site must have a name. Nothing is stored until all are right.
	token := b.token(page)
	a := b.post("/sites/new", siteValues(token, " ", "0", "-1", "many", "51"))
	if a.status != http.StatusBadRequest {
		t.Fatalf("a form with no right value = %d, want 400", a.status)
	}
	says(t, a.body, "Give the site a name.", "Enter a number of kW above 0.", "Enter a number of kWh above 0.",
		"Enter a percentage from 0 to 50.", `aria-invalid="true"`, `aria-describedby="pv-error pv-help"`,
		`value="many"`, `value="51"`)
	if got := tc.inv.storedSettings(); got != "" || len(tc.inv.sites) != 0 {
		t.Errorf("a refused form stored %q and %d sites", got, len(tc.inv.sites))
	}
	if a := b.post("/sites/new", siteValues(token, strings.Repeat("x", 61), "1", "1", "1", "0")); !strings.Contains(a.body, "Keep the name to 60 characters.") {
		t.Errorf("a name of 61 characters: %d", a.status)
	}
	// A rack with no power is refused with a line under its field.
	rack := siteValues(token, "Rack", "1", "1", "1", "0")
	rack.Set("place", "rack")
	rack.Set("rack_kw", "0")
	if a := b.post("/sites/new", rack); a.status != http.StatusBadRequest || !strings.Contains(a.body, `aria-describedby="rack-error`) {
		t.Errorf("a rack of 0 kW = %d, want 400 and a line under the field", a.status)
	}

	// Kilowatts are stored as watts, kilowatt-hours as watt-hours, and
	// the new site opens on Replay.
	a = b.post("/sites/new", siteValues(token, "  North yard ", "12.5", "6", "40.25", "0"))
	if a.status != http.StatusSeeOther || a.location != "/replay" {
		t.Fatalf("Create site = %d to %q, want 303 to /replay", a.status, a.location)
	}
	want := "site.battery_capacity=40250 site.battery_reserve=0 site.kind=solar_battery site.name=North yard site.place=solar_battery site.pv_peak=12500 site.rated_ac=6000 site.source=simulation"
	if got := tc.inv.storedSettings(); got != want {
		t.Errorf("stored %q, want %q", got, want)
	}
	page = b.get("/replay")
	says(t, page.body, "North yard", "Solar &#43; battery", `<details class="sitebox" data-site-box`, `<a href="/sites" class="siteitem"`,
		`<a href="/replay" aria-current="page"`, `<a href="/results" style=`, `<a href="/gpus" style=`, `<a href="/site" style=`,
		`<a href="/settings"`)
	saysNot(t, page.body, `aria-current="step"`, "Choose data")

	// The run is the stored site's.
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d", got.status)
	}
	if r := tc.sim.get().replay; r.Site.PVPeakW != 12500 || r.Site.RatedACW != 6000 || r.Site.Battery.CapacityWh != 40250 || r.Site.Battery.ReservePct != 0 {
		t.Errorf("POST /replay site = %+v, want the stored sizes", r.Site)
	}
	if s := tc.inv.lastRun().GetSite(); s.GetPvPeakW() != 12500 || s.GetBatteryCapacityWh() != 40250 {
		t.Errorf("the run's site = %v", s)
	}
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
	tc.step(tick{site: siteTime(t, 2, "14:00"), pvW: 2100, loadW: 2000, chargePct: 97, limitW: 400, rule: "supply"})
	if tc.inv.lastRun().GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatalf("the run is %s", tc.inv.lastRun().GetOutcome())
	}
	// The fixed limits it is compared with were worked out for the same
	// site.
	for _, h := range tc.sim.get().holds {
		if h.Site.Battery.CapacityWh != 40250 || h.Site.PVPeakW != 12500 {
			t.Errorf("POST /hold site = %+v, want the stored sizes", h.Site)
		}
	}
}

func TestAddServersWaitsForTheFirstServer(t *testing.T) {
	tc := newTestConsole(t)
	tc.inv.stored[_keySiteName] = "Yard"
	tc.nodes.set(nil, nil)
	b := tc.signedIn()
	page := b.get("/gpus/add")
	says(t, page.body, "Waiting for the first server", "Continue once the first server reports.",
		`<span role="link" aria-disabled="true"`)
	saysNot(t, page.body, `<a href="/replay" style="display: inline-flex; align-items: center; min-height: 38px`)

	// A server that stopped reporting does not count.
	nodes := testNodes()
	nodes[0].Status, nodes[1].Status = inventoryv1.NodeStatus_NODE_STATUS_STALE, inventoryv1.NodeStatus_NODE_STATUS_STALE
	tc.nodes.set(nodes, nil)
	live := b.get("/gpus/add/live")
	says(t, live.body, "rack-a", "Not reporting", "Continue once the first server reports.")
	saysNot(t, live.body, "<aside", "Waiting for the first server")

	// The first one reports: the part that reloads lets the next step
	// start.
	nodes[1].Status = inventoryv1.NodeStatus_NODE_STATUS_LIVE
	live = b.get("/gpus/add/live")
	says(t, live.body, "1 server ready.", `href="/replay"`, ">Continue<")
	saysNot(t, live.body, "Continue to data")

	// The inventory manager down.
	tc.nodes.set(nil, errors.New("down"))
	says(t, b.get("/gpus/add/live").body, "The inventory manager did not answer. Trying again.")
}

func TestTheSitePageChangesTheNextReplay(t *testing.T) {
	tc, b := newReplayConsole(t)
	for key, value := range map[string]string{
		_keySiteName: "Yard", _keySitePVPeak: "8000", _keySiteRatedAC: "5000", _keySiteBattery: "20000", _keySiteReserve: "15",
	} {
		tc.inv.stored[key] = value
	}
	page := b.get("/site")
	if page.status != http.StatusOK {
		t.Fatalf("GET /site = %d", page.status)
	}
	says(t, page.body, "<title>WattPlane Console: Site</title>", `<a href="/site" aria-current="page"`, "Details",
		">Solar &#43; battery</span>", `<form method="post" action="/site"`,
		`value="Yard"`, `id="pv" name="pv" type="text" inputmode="decimal" value="8"`, `id="batt" name="battery" type="text" inputmode="decimal" value="20"`,
		"Save", "Used from the next replay.", "Delete site", "Removes this site and its replays. GPU servers stay connected.")
	// The type was chosen when the site was made: the page shows it and
	// does not ask for it. The page has no hint under a solar site's
	// fields.
	saysNot(t, page.body, "Site type", `name="place"`, "pv-help", "Saved.", "Coming soon", "All settings")

	// The form that was on Settings is gone from there.
	settings := b.get("/settings")
	says(t, settings.body, "All settings", "GPU power limits")
	saysNot(t, settings.body, `<form method="post" action="/settings"`, `name="pv"`, "Add more GPU servers", "Delete site")

	token := b.token(page)
	a := b.post("/site", siteValues(token, "Yard", "8", "5", "0", "15"))
	if a.status != http.StatusBadRequest {
		t.Fatalf("a battery of 0 kWh = %d, want 400", a.status)
	}
	says(t, a.body, "Enter a number of kWh above 0.", `value="0"`)
	if tc.inv.stored[_keySiteBattery] != "20000" {
		t.Errorf("a refused change stored battery %q", tc.inv.stored[_keySiteBattery])
	}

	// The form cannot change the site's type.
	change := siteValues(token, "Yard 2", "8", "5", "30", "15")
	change.Set("place", "shared")
	change.Set("limit", "3")
	a = b.post("/site", change)
	if a.status != http.StatusSeeOther || a.location != "/site?saved=1" {
		t.Fatalf("Save = %d to %q", a.status, a.location)
	}
	page = b.get(a.location)
	says(t, page.body, "Saved. Used from the next replay.", `value="Yard 2"`, `value="30"`)
	if tc.inv.stored[_keySiteBattery] != "30000" || tc.inv.stored[_keySitePlace] != _placeSolar || tc.inv.stored[_keySiteLimit] != "" {
		t.Errorf("stored battery %q, place %q, limit %q; want 30000 on a solar site", tc.inv.stored[_keySiteBattery], tc.inv.stored[_keySitePlace], tc.inv.stored[_keySiteLimit])
	}

	// The next replay plays on the new battery, and the Replay page plans
	// with it.
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d", got.status)
	}
	if r := tc.sim.get().replay; r.Site.Battery.CapacityWh != 30000 || r.Site.PVPeakW != 8000 {
		t.Errorf("POST /replay site = %+v, want a 30,000 Wh battery", r.Site)
	}

	// The inventory manager does not take the change.
	tc.inv.settingsErr = errors.New("down")
	a = b.post("/site", siteValues(token, "Yard 3", "8", "5", "30", "15"))
	if a.status != http.StatusBadGateway {
		t.Errorf("a change not taken = %d, want 502", a.status)
	}
	says(t, a.body, "The changes could not be saved", `value="Yard 3"`)
}

func TestSiteNameIsShownEverywhere(t *testing.T) {
	tc := newTestConsole(t)
	tc.inv.stored[_keySiteName] = "Yard <b>"
	b := tc.signedIn()
	for _, path := range []string{"/results", "/gpus", "/replay", "/site", "/settings", "/sites"} {
		body := b.get(path).body
		says(t, body, "Yard &lt;b&gt;")
		saysNot(t, body, "Yard <b>")
	}
}

func TestSiteSizesThatAreNotStoredAreTheSimulators(t *testing.T) {
	st := siteOf(map[string]*inventoryv1.Setting{
		_keySiteBattery: {Value: "40000"}, _keySiteReserve: {Value: "0"},
	})
	var site simSite
	site.PVPeakW, site.RatedACW, site.Battery.CapacityWh, site.Battery.ReservePct, site.Battery.RestartMarginPct = 9000, 4000, 20000, 10, 5
	got := st.over(site)
	if got.PVPeakW != 9000 || got.RatedACW != 4000 || got.Battery.CapacityWh != 40000 || got.Battery.ReservePct != 0 || got.Battery.RestartMarginPct != 5 {
		t.Errorf("sizes = %+v", got)
	}
	// The form shows kW with at most three decimals.
	f := newSiteForm(siteSettings{}, simSite{PVPeakW: 1234.5678})
	if f.PV != "1.235" || f.Battery != "" || f.Reserve != "" {
		t.Errorf("form = %+v", f)
	}
}
