package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// gridTime is a time of day on day n, from 1, of a grid run started now:
// the day with nothing else on the connection is on a UTC clock.
func (tc *testConsole) gridTime(n int, hhmm string) time.Time {
	tc.t.Helper()
	at, err := time.Parse("15:04", hhmm)
	if err != nil {
		tc.t.Fatal(err)
	}
	now := tc.clock.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day()+n-1, at.Hour(), at.Minute(), 0, 0, time.UTC)
}

// gridSite stores a site on a grid connection with a limit in watts: zero
// stores none.
func (tc *testConsole) gridSite(limitW string) {
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	tc.inv.stored[_keySiteName], tc.inv.stored[_keySiteKind] = "North yard", _kindGrid
	delete(tc.inv.stored, _keySiteLimit)
	if limitW != "" {
		tc.inv.stored[_keySiteLimit] = limitW
	}
}

// gridFields is the Replay page's form of a grid site, with the budget
// switch on when w is given.
func gridFields(b *browser, from, to, w string) url.Values {
	page := b.get("/replay?speed=144")
	v := url.Values{"token": {b.token(page)}, "day": {""}, "speed": {"144"}}
	if w != "" {
		v.Set("budget", "on")
		v.Set("budget_from", from)
		v.Set("budget_to", to)
		v.Set("budget_w", w)
	}
	return v
}

func TestCreateASiteOnASharedConnection(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()
	page := b.get("/create-site")
	says(t, page.body, "Where are your GPUs?", `name="place" value="solar_battery" checked`, `name="place" value="shared"`,
		"Shared connection", "Solar and battery",
		"Connection limit, kW", "The most your GPUs, servers and everything else on this connection may draw together.",
		`data-place-fields="shared" hidden`, `src="/static/site.js"`)
	token := b.token(page)

	// A shared connection needs its one number, and none of the four of
	// a solar site.
	bad := b.post("/create-site", url.Values{"token": {token}, "name": {"North yard"}, "place": {"shared"}, "limit": {"0"}})
	if bad.status != http.StatusBadRequest {
		t.Fatalf("Create site with a limit of 0 = %d, want 400", bad.status)
	}
	says(t, bad.body, "Enter a number of kW above 0.", `name="place" value="shared" checked`, `data-place-fields="solar_battery" hidden`)
	if got := tc.inv.storedSettings(); got != "" {
		t.Errorf("a refused form stored %q", got)
	}

	a := b.post("/create-site", url.Values{"token": {token}, "name": {"North yard"}, "place": {"shared"}, "limit": {"1.8"}})
	if a.status != http.StatusSeeOther || a.location != "/gpus/add" {
		t.Fatalf("Create site = %d to %q, want 303 to /gpus/add", a.status, a.location)
	}
	if got, want := tc.inv.storedSettings(), "site.connection_limit=1800 site.kind=grid site.name=North yard site.place=shared"; got != want {
		t.Errorf("stored %q, want %q", got, want)
	}

	// Settings shows the choice and the limit, and can change the site
	// back to solar and battery: the limit stays stored.
	settings := b.get("/settings")
	says(t, settings.body, "Where are your GPUs?", `name="place" value="shared" checked`, `id="limit" name="limit" type="text" inputmode="decimal" value="1.8"`)
	a = b.post("/settings", url.Values{
		"token": {b.token(settings)}, "name": {"North yard"}, "place": {"solar_battery"},
		"pv": {"8"}, "inverter": {"5"}, "battery": {"20"}, "reserve": {"15"},
	})
	if a.status != http.StatusSeeOther {
		t.Fatalf("Save changes = %d, want 303: %s", a.status, a.body)
	}
	if got := tc.inv.storedSettings(); !strings.Contains(got, "site.kind=solar_battery") || !strings.Contains(got, "site.place=solar_battery") ||
		!strings.Contains(got, "site.connection_limit=1800") {
		t.Errorf("stored %q after the change back to solar", got)
	}
	says(t, b.get("/replay").body, "Choose a day to replay")

	// A form that names the kind and no place, as one sent before places
	// were asked for, is a shared connection.
	settings = b.get("/settings")
	a = b.post("/settings", url.Values{"token": {b.token(settings)}, "name": {"North yard"}, "kind": {"grid"}, "limit": {"2"}})
	if got := tc.inv.storedSettings(); a.status != http.StatusSeeOther || !strings.Contains(got, "site.place=shared") || !strings.Contains(got, "site.connection_limit=2000") {
		t.Errorf("a form with kind=grid and no place = %d, stored %q", a.status, got)
	}
}

func TestReplayPageOfAGridSite(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.gridSite("1800")
	page := b.get("/replay").body
	says(t, page, "Replay a day on the connection", "This day has nothing else on the connection",
		"Speed: one day takes", "Release power from idle GPUs", "Apply a budget from outside", "what the connection has left",
		">Connection limit<", ">1.8 kW<", ">0 W all day<", ">Servers and GPUs at full power<", ">2 kW<", ">0.88 kW<", "Start replay")
	saysNot(t, page, "Choose a day to replay", "Dataset", "Bring your own data", "Clear day", "Solar power", "fixed limits", "data-limit-missing")

	// With no connection limit the page says what WattPlane does then.
	tc.gridSite("")
	says(t, b.get("/replay").body, "data-limit-missing", "holds every GPU at its safe limit", ">None stored<")
}

func TestARunOnAGridConnection(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.gridSite("1800")
	tc.inv.mu.Lock()
	tc.inv.stored[_keyBatteryUntil] = "07:15"
	tc.inv.mu.Unlock()

	if got := b.post("/replay/start", gridFields(b, "10:00", "12:00", "1000")); got.status != http.StatusSeeOther || got.location != "/replay/run" {
		t.Fatalf("Start replay = %d to %q, want 303 to /replay/run: %s", got.status, got.location, got.body)
	}
	run := tc.inv.lastRun()
	if s := run.GetSite(); s.GetKind() != _kindGrid || s.GetConnectionLimitW() != 1800 || s.GetRatedAcW() != 0 || run.GetTrace() != _gridTrace || run.GetDays() != 1 {
		t.Fatalf("the run = %v", run)
	}
	r := tc.sim.get().replay
	if r == nil || r.Kind != _kindGrid || r.Trace != "" || r.Site.ConnectionLimitW == nil || *r.Site.ConnectionLimitW != 1800 || r.Site.Battery != nil || r.Start != "14:00" {
		t.Fatalf("the simulator's replay = %+v", r)
	}
	// The battery's times do not apply: the run stores none.
	if got := tc.inv.storedSettings(); strings.Contains(got, _keyBatteryUntil) || strings.Contains(got, _keyReadyBy) {
		t.Errorf("stored during the run: %q", got)
	}

	// Before the first reading the tiles show what the run started with.
	page := b.get("/replay/run").body
	says(t, page, "Replay running", ">Shared connection<", ">Connection limit<", ">1.8 kW<", ">Other load<", ">Left for compute<", ">GPU power<")
	saysNot(t, page, "Sun now", ">Battery<", "Time without power")

	// The connection carries the servers and 1,400 W of GPU limits.
	step := func(n int, hhmm string, gap time.Duration, otherW float64, firmW, flexW int64) {
		tc.budgetStep(tick{site: tc.gridTime(n, hhmm), meter: true, otherW: otherW, ceilingW: 1800, firmW: firmW, limitW: flexW, rule: "supply"}, gap)
	}
	step(1, "14:00", 0, 0, 400, 300)
	page = b.get("/replay/run").body
	says(t, page, "Site time 14:00", "The connection may carry 1.8 kW and the other load takes 0 kW, which leaves 1.8 kW for the servers and their GPUs.",
		"WattPlane is holding the GPUs at 1.4 kW to stay under it.", "Firm work keeps 400 W per GPU.", "Flexible work is at 300 W.",
		"The replay started", "Connection limit 1.8 kW.", "The servers and GPUs draw 1.8 kW now", "Everything else on the connection")
	saysNot(t, page, "Sun now", "The sun", "battery", "Night")
	says(t, b.get("/replay/run/live").body, ">Left for compute<", ">1.8 kW<")

	step(1, "22:00", 2*time.Second, 0, 400, 300)
	if n := len(tc.budgets.sets); n != 0 {
		t.Fatalf("%d budgets handed in before 10:00", n)
	}
	// At 10:00 of the next day the budget window opens.
	step(2, "10:00", 2*time.Second, 0, 400, 300)
	if n := len(tc.budgets.sets); n != 1 || tc.budgets.sets[0].GetBudgetMw() != 1_000_000 {
		t.Fatalf("budgets handed in at 10:00 = %v, want one of 1,000 W", tc.budgets.sets)
	}
	half := 12500 * time.Millisecond // 30 site minutes
	step(2, "10:30", half, 0, 180, 120)
	step(2, "12:30", 4*half, 0, 400, 300)
	step(2, "14:00", 3*half, 0, 400, 300)
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}

	// The run is kept with its grid numbers, and nothing was asked of
	// the fixed limits.
	run = tc.inv.lastRun()
	g := run.GetNumbers().GetGrid()
	if run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED || g.GetLimitReadings() != 6 || g.GetOverLimitReadings() != 0 || g.GetSpareEnergyWh() <= 0 {
		t.Errorf("the run ended %v with grid numbers %v", run.GetOutcome(), g)
	}
	if run.GetNumbers().GetDarkSeconds() != 0 || run.GetNumbers().GetLowestChargePct() != 0 {
		t.Errorf("a grid run has dark time or a charge: %v", run.GetNumbers())
	}
	if holds := tc.sim.get().holds; len(holds) != 0 {
		t.Errorf("%d fixed limits asked of the simulator for a grid run", len(holds))
	}
	if got := tc.inv.storedSettings(); !strings.Contains(got, _keyBatteryUntil+"=07:15") {
		t.Errorf("stored after the run: %q, want the battery's time back", got)
	}

	over := b.get("/")
	if over.status != http.StatusOK {
		t.Fatalf("GET / = %d", over.status)
	}
	says(t, over.body, "The site stayed under the connection limit.", ">Shared connection<",
		`data-card="over"`, "Readings over the limit", ">0 of 6<", ">Stayed under the connection limit<",
		`data-card="energy"`, "At full power for the whole run the GPUs take",
		`data-card="firm"`, `data-card="share"`, "Share of spare power used", "The connection had ",
		`id="grid-chart"`, "Power on the connection", "Other load", "Servers and GPUs", "Connection limit, 1.8 kW", "data-limit ",
		`data-card="budget"`, ">1,000 W<", "data-budget-band", "Where the energy went",
		"data-grid-now")
	saysNot(t, over.body, `id="result-charts"`, "Time without power", "Lowest battery charge", "data-ways", "fixed limit", "Battery", ">Sun<",
		"three ways", "data-limit-missing", `data-card="dark"`, `data-card="charge"`)
}

func TestAGridRunOverItsLimit(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.gridSite("1800")
	if got := b.post("/replay/start", gridFields(b, "", "", "")); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303: %s", got.status, got.body)
	}
	hours := []string{"14:00", "18:00", "22:00"}
	for i, hhmm := range hours {
		other := 0.0
		if i == 1 {
			// For four hours something else takes 300 W of the connection
			// and the GPUs' limits have not come down.
			other = 300
		}
		tc.step(tick{site: tc.gridTime(1, hhmm), meter: true, otherW: other, ceilingW: 1800, firmW: 400, limitW: 300, rule: "supply"})
	}
	says(t, b.get("/replay/run").body, "The site went over the connection limit", "up to 300 W above it, for 4 h")
	tc.step(tick{site: tc.gridTime(2, "14:00"), meter: true, ceilingW: 1800, firmW: 400, limitW: 300, rule: "supply"})
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}
	page := b.get("/").body
	says(t, page, "The site was over the connection limit at 1 reading.", ">1 of 4<", ">Went over<", "In 1 spell. The longest lasted 4 h.")
	if g := tc.inv.lastRun().GetNumbers().GetGrid(); g.GetOverLimitReadings() != 1 || g.GetLongestOverSeconds() != 4*3600 {
		t.Errorf("grid numbers = %v, want one reading over for four hours", g)
	}
}

func TestAGridSiteWithNoConnectionLimit(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.gridSite("")
	tc.mu.Lock()
	tc.supply, tc.limitMissing = map[string]any{"meter": true, "other_load_mw": 0}, true
	tc.mu.Unlock()

	// The Overview says why the GPUs are at their safe limit.
	page := b.get("/").body
	says(t, page, "data-limit-missing", "No connection limit is stored for this site", "holds every GPU at its safe limit",
		"data-grid-now", ">Connection limit<", ">None<", "Not known without a connection limit", "Start a replay")
	saysNot(t, page, "Run a day of solar data", "Lowest battery charge")

	// Such a site can still be replayed: the run shows it.
	if got := b.post("/replay/start", gridFields(b, "", "", "")); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303: %s", got.status, got.body)
	}
	if r := tc.sim.get().replay; r == nil || r.Site.ConnectionLimitW != nil {
		t.Fatalf("the simulator's replay = %+v, want no connection limit", r)
	}
	tc.step(tick{site: tc.gridTime(1, "14:00"), meter: true, limitW: 150, rule: "connection_limit_missing"})
	says(t, b.get("/replay/run").body, "No connection limit is stored for this site", "holds every GPU at its safe limit", ">None<")
	tc.step(tick{site: tc.gridTime(2, "14:00"), meter: true, limitW: 150, rule: "connection_limit_missing"})
	says(t, b.get("/").body, "The site had no connection limit.", ">No limit<", "WattPlane held every GPU at its safe limit for the whole run.")
}

func TestOverviewOfAGridSiteShowsTheConnection(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.gridSite("3000")
	tc.mu.Lock()
	tc.supply = map[string]any{"meter": true, "other_load_mw": 500_000, "connection_limit_mw": 3_000_000, "available_now_mw": 2_500_000}
	tc.mu.Unlock()
	page := b.get("/").body
	says(t, page, "data-grid-now", ">Connection limit<", ">3 kW<", ">Other load<", ">0.5 kW<", ">Left for compute<", ">2.5 kW<", ">GPU power<", ">1.6 kW<")
	saysNot(t, page, "data-limit-missing")

	// A solar site has no such tiles.
	tc.inv.mu.Lock()
	tc.inv.stored[_keySiteKind] = _kindSolar
	tc.inv.mu.Unlock()
	saysNot(t, b.get("/").body, "data-grid-now", "data-limit-missing")
}

// Between replays the simulator plays a solar site, on which the GPUs may
// sit above a grid connection's limit. A grid run holds them at their
// lowest limit before it starts, and lets go once the simulator serves the
// meter.
func TestAGridRunStartsWithTheGPUsUnderTheLimit(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.gridSite("1800")
	tc.srv.cfg.SettleFor = 20 * time.Millisecond
	ctx := context.Background()
	settings, err := tc.srv.settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st := siteOf(settings)
	f, err := tc.srv.fleet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Every GPU enforces 400 W, with the servers 2 kW: over the 1.8 kW.
	if f.BaseMW+f.GPULimitMW <= 1_800_000 {
		t.Fatalf("the test fleet is limited to %d mW, want it over the limit", f.BaseMW+f.GPULimitMW)
	}
	if !tc.srv.settle(ctx, st, f) {
		t.Fatal("settle held nothing with the fleet over the limit")
	}
	if got := tc.inv.storedSettings(); !strings.Contains(got, _keyHoldLimit+"=120 ") {
		t.Errorf("stored %q, want the GPUs held at their lowest limit, 120 W", got)
	}

	// The run lets go of the hold, after the simulator was started.
	if got := b.post("/replay/start", gridFields(b, "", "", "")); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303: %s", got.status, got.body)
	}
	if got := tc.inv.storedSettings(); strings.Contains(got, _keyHoldLimit) {
		t.Errorf("stored during the run: %q, want no held limit", got)
	}
	if r := tc.sim.get().replay; r == nil || r.Kind != _kindGrid {
		t.Fatalf("the simulator's replay = %+v", r)
	}

	// Under the limit already, or with no limit stored, nothing is held.
	st.ConnectionLimitW = 5000
	if tc.srv.settle(ctx, st, f) {
		t.Error("settle held a limit with the fleet under the connection limit")
	}
	st.ConnectionLimitW = 0
	if tc.srv.settle(ctx, st, f) {
		t.Error("settle held a limit with no connection limit stored")
	}
}
