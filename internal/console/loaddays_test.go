// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// sharedSite stores a site on a shared connection with a limit and the
// other load's peak, both in watts: an empty peak stores none.
func (tc *testConsole) sharedSite(limitW, peakW string) {
	tc.gridSite(limitW)
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	tc.inv.stored[_keySitePlace] = _placeShared
	delete(tc.inv.stored, _keySitePeak)
	if peakW != "" {
		tc.inv.stored[_keySitePeak] = peakW
	}
}

func TestAnEVChargingSiteListsDaysOfChargerLoad(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.sharedSite("6000", "4000")

	// The page opens on the first source's first day: the toggle names
	// the charger sources, and an office is not one.
	page := b.get("/replay").body
	says(t, page, "Charger data", `aria-current="true" style="flex: 1; text-align: center">Apartment charging<`,
		// One caption for the source, with its link.
		"Meter of apartment charging, a town. Hourly. CC0.", `<a href="`+_testSourceURL+`" target="_blank" rel="noopener noreferrer"`, "Source",
		// The days: name, date, length, the single day before the week.
		`data-day="`+_testLoadDay+`" aria-current="true"`, ">Typical weekday<", ">Tue 5 Mar 2019<", ">1 day<",
		`data-day="`+_testLoadWeek+`"`, ">Typical week<", ">5 to 11 Mar 2019<", ">7 days<",
		// The chosen day: three figures, worked out from the day and the
		// fleet, the chart and the real size.
		"data-day-shown", ">Highest charger load<", ">4 kW<", ">Charger energy<", ">40.0 kWh<",
		">Over the limit at full power<", ">0 h<",
		">Chargers<", ">GPUs at full power<", "Grid connection 6 kW",
		"The recorded site peaks at 21 kW. This site&#39;s chargers peak at 4 kW, so the day is shown 5.2 times smaller. Only the size is changed.",
		"Charger load, and the servers and GPUs at full power on top of it, over the day, as recorded",
		// The bar at the foot.
		"One day replays in", ">5 min<", ">10 min<", ">20 min<", "data-options-button", ">Options<", "Start replay",
		"Reclaim power from idle GPUs", "External cap")
	saysNot(t, page, "Office building", "Busiest day", "Nothing else", "Show this day", "Solar power", "data-over", ">Over the limit<",
		"Starts at", "data-no-servers")
	if i, j := strings.Index(page, ">Typical weekday<"), strings.Index(page, ">Typical week<"); i > j {
		t.Error("the week is listed before the day")
	}
	if i, j := strings.Index(page, ">5 min<"), strings.Index(page, ">20 min<"); i > j {
		t.Error("the speeds do not start with the fastest")
	}

	// A smaller connection: the chargers and the fleet's 2 kW at full
	// power are above 5 kW for the two hours the chargers are at 4 kW,
	// and that is drawn in red.
	tc.sharedSite("5000", "4000")
	page = b.get("/replay?use=" + url.QueryEscape("apartment charging")).body
	says(t, page, ">Over the limit at full power<", ">2 h<", "data-over", ">Over the limit<", "Grid connection 5 kW")

	// The week is drawn over its seven days.
	page = b.get("/replay?day=" + _testLoadWeek).body
	says(t, page, `data-day="`+_testLoadWeek+`" aria-current="true"`, ">Typical week<", ">5 to 11 Mar 2019<", ">Tue<", ">Mon<", "over the seven days", ">14 h<")

	// With no peak stored the day has nothing to be scaled to.
	tc.sharedSite("6000", "")
	page = b.get("/replay?day=" + _testLoadDay).body
	says(t, page, "Nothing to scale the day to", ">100%<", "The site has no charger peak")
	saysNot(t, page, "data-real-size")
	v := url.Values{"token": {b.token(b.get("/replay"))}, "day": {_testLoadDay}, "speed": {"144"}}
	if got := b.post("/replay/start", v); got.status != http.StatusUnprocessableEntity || !strings.Contains(got.body, "charger peak") {
		t.Errorf("start with no peak stored = %d, want 422 naming the setting", got.status)
	}

	// With no server connected the bar asks for one.
	tc.sharedSite("6000", "4000")
	tc.nodes.set(nil, nil)
	page = b.get("/replay").body
	says(t, page, "data-no-servers", "No GPU server is connected yet.", `href="/gpus/add"`, ">Add servers<")
	saysNot(t, page, "Start replay")
}

func TestOnlyASharedConnectionListsRecordedDays(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.sharedSite("6000", "4000")
	tc.inv.mu.Lock()
	tc.inv.stored[_keySitePlace] = _placeRack
	tc.inv.mu.Unlock()
	page := b.get("/replay?day=" + _testLoadDay).body
	says(t, page, "Nothing else draws on this day")
	saysNot(t, page, "Charger data", "Typical weekday", "data-day-shown", "Apartment charging")
	v := url.Values{"token": {b.token(b.get("/replay"))}, "day": {_testLoadDay}, "speed": {"144"}}
	if got := b.post("/replay/start", v); got.status != http.StatusUnprocessableEntity || !strings.Contains(got.body, "Only an EV charging site") {
		t.Errorf("a rack starting a recorded day = %d, want 422: it has nothing else on it", got.status)
	}
	// And a solar site does not list them among its days of sun.
	tc.inv.mu.Lock()
	tc.inv.stored[_keySiteKind], tc.inv.stored[_keySitePlace] = _kindSolar, _placeSolar
	tc.inv.mu.Unlock()
	saysNot(t, b.get("/replay").body, "Typical weekday", "Apartment charging")
}

func TestTheSitePageAsksAnEVChargingSiteForItsChargerPeak(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.sharedSite("6000", "")
	page := b.get("/site")
	says(t, page.body, ">Charger peak<", "The most all chargers draw together. A recorded day is resized to it.", `name="peak_kw"`)
	form := func(peak string) url.Values {
		return url.Values{"token": {b.token(b.get("/site"))}, "name": {"North yard"}, "place": {_placeShared}, "limit": {"6"}, "peak_kw": {peak}}
	}
	if got := b.post("/site", form("4")); got.status != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", got.status, got.body)
	}
	if got := tc.inv.storedSettings(); !strings.Contains(got, _keySitePeak+"=4000") || !strings.Contains(got, _keySiteLimit+"=6000") {
		t.Errorf("stored: %q, want a peak of 4000 W and a limit of 6000 W", got)
	}
	says(t, b.get("/site").body, `name="peak_kw" type="text" inputmode="decimal" value="4"`)
	if got := b.post("/site", form("-1")); got.status != http.StatusBadRequest || !strings.Contains(got.body, "Enter a number of kW above 0.") {
		t.Errorf("a peak of -1 = %d, want 400 with a line under the field", got.status)
	}
	// Left empty, none is stored.
	if got := b.post("/site", form("")); got.status != http.StatusSeeOther {
		t.Fatalf("save with no peak = %d: %s", got.status, got.body)
	}
	if got := tc.inv.storedSettings(); strings.Contains(got, _keySitePeak+"=") {
		t.Errorf("stored: %q, want no peak", got)
	}
}

func TestARunOfARecordedDayOfOtherLoad(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.sharedSite("2100", "400")
	start := func(from, to string) answer {
		v := url.Values{"token": {b.token(b.get("/replay"))}, "day": {_testLoadDay}, "speed": {"144"}}
		if from != "" {
			v.Set("budget", "on")
			v.Set("budget_from", from)
			v.Set("budget_to", to)
			v.Set("budget_w", "1000")
		}
		return b.post("/replay/start", v)
	}
	// The run ends at midnight: a budget in its last hour is refused, and
	// one over 14:00, where other runs end, is not.
	if got := start("22:30", "23:30"); got.status != http.StatusUnprocessableEntity || !strings.Contains(got.body, "The replay ends at midnight") {
		t.Fatalf("a budget to 23:30 = %d, want 422: %s", got.status, got.body)
	}
	if got := start("", ""); got.status != http.StatusSeeOther || got.location != "/replay/run" {
		t.Fatalf("Start replay = %d to %q, want 303 to /replay/run: %s", got.status, got.location, got.body)
	}
	run := tc.inv.lastRun()
	if s := run.GetSite(); run.GetTrace() != _testLoadDay || run.GetTitle() != "A typical weekday" || run.GetDays() != 1 ||
		s.GetKind() != _kindGrid || s.GetPlace() != _placeShared || s.GetOtherLoadPeakW() != 400 {
		t.Fatalf("the run = %v", run)
	}
	// The simulator plays the file from the day's first reading, scaled
	// to the site's peak.
	r := tc.sim.get().replay
	if r == nil || r.Kind != _kindGrid || r.Trace != _testLoadDay || r.Start != "00:00" || r.Site.OtherLoadPeakW == nil || *r.Site.OtherLoadPeakW != 400 {
		t.Fatalf("the simulator's replay = %+v", r)
	}

	// The other load is 100 W, then 200 W from 08:00, and 400 W from
	// 18:00, where the GPUs' limits take one reading to come down.
	step := func(n int, hhmm string, otherW float64, flexW int64) {
		tc.step(tick{site: loadTime(n, hhmm), meter: true, otherW: otherW, ceilingW: 2100, firmW: 400, limitW: flexW, rule: "supply"})
	}
	step(1, "00:00", 100, 300)
	says(t, b.get("/replay/run").body, "00:00 at the site", ">Replaying a typical weekday<", "Tue 5 Mar 2019, apartment charging in a town",
		">Charger load<", ">0.1 kW<", "Steady since the start")
	step(1, "08:00", 200, 300)
	step(1, "18:00", 400, 300)
	step(1, "18:01", 400, 200)
	step(1, "20:00", 100, 300)
	step(2, "00:00", 100, 300)
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}
	if run := tc.inv.lastRun(); run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED || run.GetNumbers().GetGrid().GetOverLimitReadings() != 1 {
		t.Fatalf("the run ended %v with %v", run.GetOutcome(), run.GetNumbers().GetGrid())
	}

	// The site was over for one reading, two seconds on the wall clock
	// whatever the site's time says: the limit held. The result lists
	// the overshoot, and says where the charger load is from.
	if g := tc.inv.lastRun().GetNumbers().GetGrid(); g.GetOvershoots() != 1 || g.GetLongestOverWallSeconds() != 2 || g.GetOverWallSeconds() != 2 {
		t.Errorf("stored of the overshoots: %v", g)
	}
	page := b.get("/results").body
	says(t, page, `data-verdict="good"`, ">Limit held<",
		"The limits let the site draw more than its 2.1 kW grid connection once. WattPlane lowered them within 2 s.",
		">Typical weekday, 5 Mar 2019<", ">New replay<",
		">Overshoots<", ">1<", "Longest 2 s", "data-overshoots",
		">Time<", ">Charger load<", ">Over the limit by<", ">Back under in<",
		">18:00<", ">0.2 to 0.4 kW<", ">0.1 kW<", ">2 s<",
		"Power through the day", ">GPUs<", ">Chargers<", "Grid connection 2.1 kW",
		"Charger data: meter of apartment charging, a town, hourly, CC0. Recorded peak 21 kW, shown at 0.4 kW.",
		`href="`+_testSourceURL+`"`, ">00:00<", ">24:00<")
	saysNot(t, page, ">Lasted<", ">Readings<", ">Workloads<", "data-grid-now", "Replay on a grid connection")
	if n := strings.Count(page, "data-overshoot>"); n != 1 {
		t.Errorf("%d overshoots listed, want 1", n)
	}
	// The site's card says the same.
	says(t, siteArticle(t, b.get("/sites").body, "North yard"), "Last replay: Typical weekday, 5 Mar 2019", "Limit held")
}
