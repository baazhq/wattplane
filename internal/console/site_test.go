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

// barSays checks the step bar of a page: each step's name with "done",
// "current" or "todo".
func barSays(t *testing.T, what, body string, want ...string) {
	t.Helper()
	start := strings.Index(body, `<ol style="list-style: none`)
	if start < 0 {
		t.Errorf("%s: no step bar", what)
		return
	}
	bar := body[start : start+strings.Index(body[start:], "</ol>")]
	var got []string
	for _, li := range strings.Split(bar, "<li")[1:] {
		if strings.HasPrefix(li, ` aria-hidden="true"`) {
			continue
		}
		text := strings.Join(strings.Fields(strings.NewReplacer(", done", "").Replace(stripTags(li[strings.Index(li, ">")+1:]))), " ")
		state := "todo"
		switch {
		case strings.HasPrefix(li, ` aria-current="step"`):
			state = "current"
		case strings.Contains(li, ", done"):
			state = "done"
		}
		// The number of a step not done is drawn in its circle.
		text = strings.TrimLeft(text, "0123456789> ")
		got = append(got, text+" "+state)
	}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("%s: step bar %q, want %q", what, got, want)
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

func TestFirstVisitLeadsThroughTheSteps(t *testing.T) {
	tc := newTestConsole(t)
	tc.nodes.set(replayNodes(400, 400), nil)
	b := tc.browser()

	// No name yet: sign-in leads to "Create your site", filled in from
	// the simulator's site.
	if a := b.signIn(_testEmail, _testPassword); a.location != "/create-site" {
		t.Fatalf("first sign-in leads to %q, want /create-site", a.location)
	}
	page := b.get("/create-site")
	if page.status != http.StatusOK {
		t.Fatalf("GET /create-site = %d", page.status)
	}
	says(t, page.body, "<title>WattPlane Console: Create your site</title>", "Create your site",
		`id="site-name" name="name" type="text" value=""`,
		`id="pv" name="pv" type="text" inputmode="decimal" value="8"`,
		`id="inv" name="inverter" type="text" inputmode="decimal" value="5"`,
		`id="batt" name="battery" type="text" inputmode="decimal" value="20"`,
		`id="reserve" name="reserve" type="text" inputmode="decimal" value="15"`,
		"You can change all of this later in Settings.", "What a site is", `href="https://docs.example/"`)
	// A page without the sidebar: there is no site to show yet.
	saysNot(t, page.body, "<aside", "switch between them")
	// The servers report already: that step is done.
	barSays(t, "create site", page.body, "Create site current", "Add servers done", "Choose data todo", "Run todo")

	// Each number must be above zero, the reserve from 0 to 50, and the
	// site must have a name. Nothing is stored until all are right.
	token := b.token(page)
	a := b.post("/create-site", siteValues(token, " ", "0", "-1", "many", "51"))
	if a.status != http.StatusBadRequest {
		t.Fatalf("a form with no right value = %d, want 400", a.status)
	}
	says(t, a.body, "Give the site a name.", "Enter a number of kW above 0.", "Enter a number of kWh above 0.",
		"Enter a percentage from 0 to 50.", `aria-invalid="true"`, `aria-describedby="pv-error pv-help"`,
		`value="many"`, `value="51"`)
	if got := tc.inv.storedSettings(); got != "" {
		t.Errorf("a refused form stored %q", got)
	}
	if a := b.post("/create-site", siteValues(token, strings.Repeat("x", 61), "1", "1", "1", "0")); !strings.Contains(a.body, "Keep the name to 60 characters.") {
		t.Errorf("a name of 61 characters: %d", a.status)
	}

	// Kilowatts are stored as watts, kilowatt-hours as watt-hours.
	a = b.post("/create-site", siteValues(token, "  North yard ", "12.5", "6", "40.25", "0"))
	if a.status != http.StatusSeeOther || a.location != "/gpus/add" {
		t.Fatalf("Create site = %d to %q, want 303 to /gpus/add", a.status, a.location)
	}
	want := "site.battery_capacity=40250 site.battery_reserve=0 site.kind=solar_battery site.name=North yard site.place=solar_battery site.pv_peak=12500 site.rated_ac=6000"
	if got := tc.inv.storedSettings(); got != want {
		t.Errorf("stored %q, want %q", got, want)
	}
	// Created: the page leads to Settings now.
	if a := b.get("/create-site"); a.status != http.StatusSeeOther || a.location != "/settings" {
		t.Errorf("GET /create-site with a name = %d to %q", a.status, a.location)
	}

	// Add servers: the two servers report, so the next step can start.
	page = b.get("/gpus/add")
	says(t, page.body, "<title>WattPlane Console: Add servers</title>", "North yard", "Add your GPU servers",
		`<a href="/gpus" style="display: inline-flex; align-items: center; min-height: 24px">GPUs</a>`,
		"Listening for more servers", "Reporting", "2 × Test GPU", "120 to 400 W",
		"4 GPUs on 2 servers", "are ready.", `<a href="/replay" style=`, "Continue to data",
		"What the agent does", `<pre id="install-command"`, installCommand(_testChart, "inventory.example:9090", tc.siteToken()),
		`data-copy="install-command"`, `<script src="/static/copy.js"></script>`, `data-src="/gpus/add/live"`)
	barSays(t, "add servers", page.body, "Create site done", "Add servers current", "Choose data todo", "Run todo")

	// Signed in again, the next step is to choose the data.
	b = tc.browser()
	if a := b.signIn(_testEmail, _testPassword); a.location != "/replay" {
		t.Errorf("sign-in with a name and servers leads to %q, want /replay", a.location)
	}
	page = b.get("/replay")
	barSays(t, "choose data", page.body, "Create site done", "Add servers done", "Choose data current", "Run todo")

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
	page = b.get("/replay/run")
	barSays(t, "run", page.body, "Create site done", "Add servers done", "Choose data done", "Run current")
	b = tc.browser()
	if a := b.signIn(_testEmail, _testPassword); a.location != "/replay/run" {
		t.Errorf("sign-in during a run leads to %q, want /replay/run", a.location)
	}

	// Once a run has finished the bar is gone for good, and sign-in opens
	// Overview.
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
	b = tc.browser()
	if a := b.signIn(_testEmail, _testPassword); a.location != "/" {
		t.Errorf("sign-in after a finished run leads to %q, want /", a.location)
	}
	for _, path := range []string{"/replay", "/gpus/add"} {
		saysNot(t, b.get(path).body, `aria-current="step"`, "Choose data")
	}
	// Even with no server reporting.
	tc.nodes.set(nil, nil)
	b = tc.browser()
	if a := b.signIn(_testEmail, _testPassword); a.location != "/" {
		t.Errorf("sign-in after a finished run, no server: %q, want /", a.location)
	}
}

func TestAddServersWaitsForTheFirstServer(t *testing.T) {
	tc := newTestConsole(t)
	tc.inv.stored[_keySiteName] = "Yard"
	tc.nodes.set(nil, nil)
	b := tc.browser()
	if a := b.signIn(_testEmail, _testPassword); a.location != "/gpus/add" {
		t.Fatalf("sign-in with no server leads to %q, want /gpus/add", a.location)
	}
	page := b.get("/gpus/add")
	says(t, page.body, "Waiting for the first server", "Continue once the first server reports.",
		`<span role="link" aria-disabled="true"`)
	saysNot(t, page.body, `<a href="/replay" style="display: inline-flex; align-items: center; min-height: 46px`)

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
	says(t, live.body, "2 GPUs on 1 server", "are ready.", "Continue to data")

	// The inventory manager down.
	tc.nodes.set(nil, errors.New("down"))
	says(t, b.get("/gpus/add/live").body, "The inventory manager did not answer. Trying again.")
}

func TestSettingsChangeTheNextReplay(t *testing.T) {
	tc, b := newReplayConsole(t)
	for key, value := range map[string]string{
		_keySiteName: "Yard", _keySitePVPeak: "8000", _keySiteRatedAC: "5000", _keySiteBattery: "20000", _keySiteReserve: "15",
	} {
		tc.inv.stored[key] = value
	}
	page := b.get("/settings")
	if page.status != http.StatusOK {
		t.Fatalf("GET /settings = %d", page.status)
	}
	says(t, page.body, "<title>WattPlane Console: Settings</title>", `<a href="/settings" aria-current="page"`,
		"The details of this site. Changes apply from the next replay.",
		`value="Yard"`, `id="pv" name="pv" type="text" inputmode="decimal" value="8"`, `id="batt" name="battery" type="text" inputmode="decimal" value="20"`,
		"Save changes", `<a href="/settings" style=`, "Discard",
		"Add more GPU servers", "--set site.token="+tc.siteToken(), "4 GPUs on 2 servers", "are connected now.", "See the GPUs",
		"What each number does", "All settings in the docs")
	// Settings has no hint under its fields, and no step bar.
	saysNot(t, page.body, "pv-help", `aria-current="step"`, "Saved.")

	token := b.token(page)
	a := b.post("/settings", siteValues(token, "Yard", "8", "5", "0", "15"))
	if a.status != http.StatusBadRequest {
		t.Fatalf("a battery of 0 kWh = %d, want 400", a.status)
	}
	says(t, a.body, "Enter a number of kWh above 0.", `value="0"`)
	if tc.inv.stored[_keySiteBattery] != "20000" {
		t.Errorf("a refused change stored battery %q", tc.inv.stored[_keySiteBattery])
	}

	a = b.post("/settings", siteValues(token, "Yard 2", "8", "5", "30", "15"))
	if a.status != http.StatusSeeOther || a.location != "/settings?saved=1" {
		t.Fatalf("Save changes = %d to %q", a.status, a.location)
	}
	page = b.get(a.location)
	says(t, page.body, "Saved. The next replay uses these values.", `value="Yard 2"`, `value="30"`)
	if tc.inv.stored[_keySiteBattery] != "30000" {
		t.Errorf("battery stored as %q, want 30000", tc.inv.stored[_keySiteBattery])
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
	a = b.post("/settings", siteValues(token, "Yard 3", "8", "5", "30", "15"))
	if a.status != http.StatusBadGateway {
		t.Errorf("a change not taken = %d, want 502", a.status)
	}
	says(t, a.body, "The changes could not be saved", `value="Yard 3"`)
}

func TestSiteNameIsShownEverywhere(t *testing.T) {
	tc := newTestConsole(t)
	tc.inv.stored[_keySiteName] = "Yard <b>"
	b := tc.signedIn()
	for _, path := range []string{"/", "/gpus", "/replay", "/settings"} {
		body := b.get(path).body
		says(t, body, "Yard &lt;b&gt;")
		saysNot(t, body, "Yard <b>", `<span style="font-size: 14px; font-weight: 600">Site</span>`)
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
