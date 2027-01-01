// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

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

func TestCreateAnEVChargingSite(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()
	page := b.get("/sites/new?type=shared")
	says(t, page.body, "Site type", `name="place" value="shared" checked`, `name="place" value="solar_battery"`,
		"EV charging site", "Solar &#43; battery",
		">Grid connection<", "The most the site may draw from the grid.", ">Charger peak<", "The most all chargers draw together. A recorded day is resized to it.",
		`data-place-fields="solar_battery" data-source-fields="simulation" hidden`, `src="/static/site.js"`, `href="/sites"`, ">Cancel<")
	token := b.token(page)

	// An EV charging site needs its grid connection, and none of the
	// four numbers of a solar site.
	bad := b.post("/sites/new", url.Values{"token": {token}, "name": {"North yard"}, "place": {"shared"}, "limit": {"0"}})
	if bad.status != http.StatusBadRequest {
		t.Fatalf("Create site with a limit of 0 = %d, want 400", bad.status)
	}
	says(t, bad.body, "Enter a number of kW above 0.", `name="place" value="shared" checked`, `data-place-fields="solar_battery" data-source-fields="simulation" hidden`)
	if got := tc.inv.storedSettings(); got != "" {
		t.Errorf("a refused form stored %q", got)
	}

	// The line under the fields warns and never refuses: 4 GPUs and two
	// servers draw 0.5 to 1.6 kW.
	for _, c := range []struct{ limit, peak, want string }{
		{"3", "2", "4 GPUs and their servers draw 0.5 to 1.6 kW. At charger peak, 1 kW is left for them."},
		{"3", "2.8", "At charger peak only 0.2 kW is left. The GPUs need 0.5 kW at their lowest, so the site goes over in those hours."},
		{"5", "1", "Your GPUs draw at most 1.6 kW, so this connection never holds them back."},
		{"5000", "1", "That is 5 MW. These fields are in kW."},
	} {
		f := &siteForm{Place: _placeShared, Limit: c.limit, Peak: c.peak, Fleet: newFleet(testNodes())}
		if got := f.Check(); got.Text != c.want || got.Warn != (c.limit != "3" || c.peak != "2") {
			t.Errorf("a connection of %s kW and a charger peak of %s kW: %+v, want %q", c.limit, c.peak, got, c.want)
		}
	}

	a := b.post("/sites/new", url.Values{"token": {token}, "name": {"North yard"}, "place": {"shared"}, "limit": {"1.8"}, "peak_kw": {"1.2"}})
	if a.status != http.StatusSeeOther || a.location != "/replay" {
		t.Fatalf("Create site = %d to %q, want 303 to /replay", a.status, a.location)
	}
	if got, want := tc.inv.storedSettings(), "site.connection_limit=1800 site.kind=grid site.name=North yard site.other_load_peak=1200 site.place=shared site.source=simulation"; got != want {
		t.Errorf("stored %q, want %q", got, want)
	}

	// The Site page shows the type and the numbers. No page of the site
	// says "Other load".
	site := b.get("/site")
	says(t, site.body, ">EV charging site</span>", `id="limit" name="limit" type="text" inputmode="decimal" value="1.8"`,
		`id="peak" name="peak_kw" type="text" inputmode="decimal" value="1.2"`)
	for _, path := range []string{"/site", "/replay", "/results", "/gpus", "/sites"} {
		saysNot(t, b.get(path).body, "Other load", "other load")
	}
}

func TestReplayPageOfAGridSite(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.gridSite("1800")
	// The site stores no charger peak: a recorded day has nothing to be
	// scaled to, and the page says so beside "Start replay".
	page := b.get("/replay").body
	says(t, page, "Replay a day", "Charger data", "Typical weekday", ">Chargers<", ">GPUs at full power<",
		"Nothing to scale the day to", "The site has no charger peak to scale a recorded day to.",
		"One day replays in", "data-options-button", "Reclaim power from idle GPUs", "External cap", "Caps servers and GPUs between two times each day.",
		"Start replay")
	saysNot(t, page, "Solar data", "Clear day", "Solar power", "fixed limits", "data-limit-missing")

	// With no day of charger load the day is one on which nothing else
	// draws.
	tc.sim.mu.Lock()
	tc.sim.onlyMore = true
	tc.sim.mu.Unlock()
	page = b.get("/replay").body
	says(t, page, "Nothing else draws on this day", "Start replay")
	saysNot(t, page, "Charger data", "Nothing to scale the day to")

	// With no connection limit the page says what WattPlane does then.
	tc.gridSite("")
	says(t, b.get("/replay").body, "data-limit-missing", "No grid connection is stored, so every GPU is held at its safe limit.")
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
	says(t, page, "Replaying", ">EV charging site<", "Waiting for the first reading", "data-figures", ">Charger load<", "No meter reading yet",
		">Available to GPUs<", "Of the 1.8 kW grid connection", ">GPU power<", "100% of full power", ">Overshoots<", "None so far", "Nothing yet.")
	saysNot(t, page, "Sun now", ">Battery<", "Downtime", "What WattPlane is doing now")

	// The connection carries the servers and 1,400 W of GPU limits.
	step := func(n int, hhmm string, gap time.Duration, otherW float64, firmW, flexW int64) {
		tc.budgetStep(tick{site: tc.gridTime(n, hhmm), meter: true, otherW: otherW, ceilingW: 1800, firmW: firmW, limitW: flexW, rule: "supply"}, gap)
	}
	step(1, "14:00", 0, 0, 400, 300)
	page = b.get("/replay/run").body
	says(t, page, "14:00 at the site", ">0 kW<", "Steady since the start", ">1.8 kW<", "90% of full power", "Grid connection 1.8 kW",
		"serve-rack-a", "batch-rack-b", ">300 W<")
	saysNot(t, page, "Sun now", "The sun", "battery", "Night")
	says(t, b.get("/replay/run/live").body, ">Available to GPUs<", ">1.8 kW<")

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

	over := b.get("/results")
	if over.status != http.StatusOK {
		t.Fatalf("GET / = %d", over.status)
	}
	says(t, over.body, `data-verdict="good"`, "Limit held", "The site stayed under its 1.8 kW grid connection all day.", "Nothing else drawing, ", "New replay",
		`data-card="over"`, "Overshoots", ">None<",
		`data-card="energy"`, "GPU energy", "of full power",
		`data-card="firm"`, "Firm work", `data-card="share"`, "Spare capacity used", "servers included",
		`id="grid-chart"`, "Power through the day", ">Chargers<", "Grid connection 1.8 kW", "data-limit ",
		`data-card="budget"`, ">1,000 W<", "data-budget-band")
	saysNot(t, over.body, `id="result-charts"`, "Downtime", "Lowest battery charge", "data-ways", "fixed limit", "Battery", ">Solar<",
		"three ways", "data-limit-missing", `data-card="dark"`, `data-card="charge"`, "data-grid-now", "data-overshoots", "Workloads")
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
			// For four hours of the site's day something else takes 300 W
			// of the connection and the GPUs' limits have not come down.
			// On the wall clock that is the two seconds to the next
			// reading.
			other = 300
		}
		tc.step(tick{site: tc.gridTime(1, hhmm), meter: true, otherW: other, ceilingW: 1800, firmW: 400, limitW: 300, rule: "supply"})
	}
	says(t, b.get("/replay/run").body, ">Overshoots<", ">1<", "Longest 2 s",
		"Under the limit again after 2 s", "Charger load fell to 0 kW", "Charger load rose to 0.3 kW")
	tc.step(tick{site: tc.gridTime(2, "14:00"), meter: true, ceilingW: 1800, firmW: 400, limitW: 300, rule: "supply"})
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}
	// Back under within ten seconds: the limit held.
	page := b.get("/results").body
	says(t, page, `data-verdict="good"`, "Limit held", "The limits let the site draw more than its 1.8 kW grid connection once. WattPlane lowered them within 2 s.",
		"data-overshoots-note", "Counted on the limits the GPUs enforce, not on what they drew. The chart shows what they drew.",
		"Longest 2 s", "data-overshoots", "data-overshoot", ">18:00<", "0 to 0.3 kW", ">0.3 kW<", ">2 s<")
	saysNot(t, page, "Over the limit<", "4 h")
	g := tc.inv.lastRun().GetNumbers().GetGrid()
	if g.GetOverLimitReadings() != 1 || g.GetLongestOverSeconds() != 4*3600 || g.GetOvershoots() != 1 || g.GetLongestOverWallSeconds() != 2 || g.GetOverWallSeconds() != 2 {
		t.Errorf("grid numbers = %v, want one reading over: four hours of the site's day, two seconds of the wall clock", g)
	}
}

// An overshoot that lasts longer than ten seconds on the wall clock is a
// limit that did not hold.
func TestAGridRunOverItsLimitForLong(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.gridSite("1800")
	if got := b.post("/replay/start", gridFields(b, "", "", "")); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303: %s", got.status, got.body)
	}
	step := func(n int, hhmm string, gap time.Duration, otherW float64) {
		tc.budgetStep(tick{site: tc.gridTime(n, hhmm), meter: true, otherW: otherW, ceilingW: 1800, firmW: 400, limitW: 300, rule: "supply"}, gap)
	}
	step(1, "14:00", 0, 0)
	step(1, "18:00", 2*time.Second, 300)
	step(1, "22:00", 12*time.Second, 0)
	step(2, "14:00", 2*time.Second, 0)
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}
	page := b.get("/results").body
	says(t, page, `data-verdict="bad"`, "Over the limit", "The limits let the site draw more than its 1.8 kW grid connection for 12 s in all.", "Longest 12 s", ">12 s<")
	saysNot(t, page, "Limit held")
	if g := tc.inv.lastRun().GetNumbers().GetGrid(); g.GetOvershoots() != 1 || g.GetLongestOverWallSeconds() != 12 {
		t.Errorf("grid numbers = %v, want one overshoot of twelve seconds", g)
	}
}

func TestAGridSiteWithNoConnectionLimit(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.gridSite("")
	tc.mu.Lock()
	tc.supply, tc.limitMissing = map[string]any{"meter": true, "other_load_mw": 0}, true
	tc.mu.Unlock()

	// With no replay yet Results says only that; the Replay page says why
	// the GPUs are at their safe limit.
	page := b.get("/results").body
	says(t, page, "No replay yet", "Replay a day")
	saysNot(t, page, "Run a day of solar data", "Lowest battery charge", "data-grid-now")
	says(t, b.get("/replay").body, "data-limit-missing", "No grid connection is stored, so every GPU is held at its safe limit.")

	// Such a site can still be replayed: the run shows it.
	if got := b.post("/replay/start", gridFields(b, "", "", "")); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303: %s", got.status, got.body)
	}
	if r := tc.sim.get().replay; r == nil || r.Site.ConnectionLimitW != nil {
		t.Fatalf("the simulator's replay = %+v, want no connection limit", r)
	}
	tc.step(tick{site: tc.gridTime(1, "14:00"), meter: true, limitW: 150, rule: "connection_limit_missing"})
	says(t, b.get("/replay/run").body, ">Available to GPUs<", "No grid connection is stored", ">150 W<")
	tc.step(tick{site: tc.gridTime(2, "14:00"), meter: true, limitW: 150, rule: "connection_limit_missing"})
	says(t, b.get("/results").body, `data-verdict="plain"`, "No limit set", "Every GPU was held at its safe limit all day.", "No grid connection was stored")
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
	if !tc.srv.settle(ctx, st, f, 0) {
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
	if tc.srv.settle(ctx, st, f, 0) {
		t.Error("settle held a limit with the fleet under the connection limit")
	}
	st.ConnectionLimitW = 0
	if tc.srv.settle(ctx, st, f, 0) {
		t.Error("settle held a limit with no connection limit stored")
	}
}

// A fleet that fits under the limit alone can still open the day over it:
// the day's first reading comes on top. A grid run counts that reading at
// this site's size before it starts, and holds the GPUs when the two
// together do not fit.
func TestAGridRunCountsTheDaysFirstReadingBeforeItStarts(t *testing.T) {
	tc, b := garage(t)
	tc.srv.cfg.SettleFor = 20 * time.Millisecond
	// The fleet is limited to 2 kW: 400 W of servers and four GPUs at
	// 400 W. The day opens at a quarter of the charger peak.
	garageOf := func(limitKW, peakKW string) {
		t.Helper()
		form := url.Values{"token": {b.token(b.get("/site"))}, "name": {"Apartment garage"}, "place": {_placeShared}, "limit": {limitKW}, "peak_kw": {peakKW}}
		if got := b.post("/site", form); got.status != http.StatusSeeOther {
			t.Fatalf("Save on the Site page = %d, want 303: %s", got.status, got.body)
		}
	}
	start := func() {
		t.Helper()
		tc.clock.Advance(7 * time.Minute)
		form := url.Values{"token": {b.token(b.get("/replay"))}, "day": {_testLoadDay}, "speed": {"144"}}
		if got := b.post("/replay/start", form); got.status != http.StatusSeeOther {
			t.Fatalf("Start replay = %d, want 303: %s", got.status, got.body)
		}
	}
	// end runs the day out with the GPUs at limitW and the chargers at
	// their first reading, and returns the run.
	end := func(limitW int64, otherW float64) *inventoryv1.Run {
		t.Helper()
		ceilingW := tc.srv.live().run.GetSite().GetConnectionLimitW()
		for _, at := range []time.Time{loadTime(1, "00:00"), loadTime(1, "12:00"), loadTime(2, "00:00")} {
			tc.step(tick{site: at, meter: true, otherW: otherW, ceilingW: ceilingW, limitW: limitW, rule: "supply"})
		}
		run := tc.inv.lastRun()
		if run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
			t.Fatalf("the replay ended %v", run.GetOutcome())
		}
		return run
	}

	// 2.5 kW with a 2.4 kW charger peak: 2 kW fits alone, and not with
	// the 600 W the day opens with. The GPUs are held at their lowest.
	garageOf("2.5", "2.4")
	tc.inv.mu.Lock()
	tc.inv.holds = nil
	tc.inv.mu.Unlock()
	start()
	held := func() string {
		tc.inv.mu.Lock()
		defer tc.inv.mu.Unlock()
		return strings.Join(tc.inv.holds, ",")
	}
	if got := held(); !strings.HasPrefix(got, "120") {
		t.Fatalf("limits held at the start: %q, want the GPUs held at their lowest limit, 120 W, first", got)
	}
	if got := tc.inv.storedSettings(); strings.Contains(got, _keyHoldLimit) {
		t.Errorf("stored during the run: %q, want the hold let go once the simulator serves the meter", got)
	}
	// Held, the GPUs enforce 120 W each: 880 W with the servers, and
	// 1,480 W with the chargers. The run has no overshoot at its first
	// reading.
	run := end(120, 600)
	if g := run.GetNumbers().GetGrid(); g.GetOvershoots() != 0 || g.GetOverLimitReadings() != 0 {
		t.Errorf("the run started held has %d overshoots in %d readings over the limit, want none", g.GetOvershoots(), g.GetOverLimitReadings())
	}

	// A lower first reading, 400 W of a 1.6 kW peak: 2.4 kW fits, and
	// nothing is held.
	garageOf("2.5", "1.6")
	tc.inv.mu.Lock()
	tc.inv.holds = nil
	tc.inv.mu.Unlock()
	start()
	if got := held(); strings.Contains(got, "120") {
		t.Errorf("limits held at the start: %q, want no GPU held with the first reading under the limit", got)
	}
	end(400, 400)

	// settle itself: the same fleet with each first reading.
	ctx := context.Background()
	settings, err := tc.srv.settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st := siteOf(settings)
	tc.nodes.set(replayNodes(400, 400), nil)
	f, err := tc.srv.fleet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !tc.srv.settle(ctx, st, f, 600_000) {
		t.Error("settle held nothing with the fleet and the first reading over the limit")
	}
	if tc.srv.settle(ctx, st, f, 400_000) {
		t.Error("settle held a limit with the fleet and the first reading under the limit")
	}
}

// "Over the limit by" is in whole watts below 100 W and never reads as
// nothing, and "Charger load" is one value when its two ends print the
// same.
func TestAnOvershootRowsNumbers(t *testing.T) {
	for w, want := range map[float64]string{0.2: "1 W", 1: "1 W", 43.4: "43 W", 99.4: "99 W", 99.6: "0.1 kW", 100: "0.1 kW", 312: "0.3 kW", 2500: "2.5 kW"} {
		if got := overBy(w); got != want {
			t.Errorf("overBy(%v) = %q, want %q", w, got, want)
		}
	}
	for _, c := range []struct {
		before, during float64
		want           string
	}{
		{1600, 2500, "1.6 to 2.5 kW"},
		{1500, 1500, "1.5 kW"},
		{1460, 1540, "1.5 kW"},
		{0, 300, "0 to 0.3 kW"},
	} {
		if got := loadRange(c.before, c.during); got != c.want {
			t.Errorf("loadRange(%v, %v) = %q, want %q", c.before, c.during, got, c.want)
		}
	}
}

// Replay of an EV charging site and Results of a run on a grid
// connection link to the docs page that shows the sums.
func TestTheLinkToHowTheNumbersAreWorkedOut(t *testing.T) {
	const link = `<a href="https://docs.example/charging-site-numbers.md" target="_blank" rel="noopener"`
	tc, b := garage(t)
	replay := b.get("/replay").body
	says(t, replay, "data-numbers", link, "How these numbers are worked out")
	tc.garageReplay(b, _testLoadDay, 1, nil)
	says(t, b.get("/results").body, "data-numbers", link, "How these numbers are worked out")

	// A solar site has neither.
	_, sb := newReplayConsole(t)
	saysNot(t, sb.get("/replay").body, "data-numbers", "How these numbers are worked out")
	if got, want := numbersURL("https://docs.example/console"), "https://docs.example/console/charging-site-numbers.md"; got != want {
		t.Errorf("numbersURL = %q, want %q", got, want)
	}
	if got := numbersURL(""); got != "" {
		t.Errorf("numbersURL with no docs = %q, want none", got)
	}
}
