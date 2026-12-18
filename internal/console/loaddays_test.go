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

func TestASharedConnectionListsRecordedDaysOfOtherLoad(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.sharedSite("6000", "4000")

	// The page opens on the day with nothing else, and names each use.
	page := b.get("/replay").body
	says(t, page, "Other load on the connection", "What shares the connection", ">Nothing else<", ">Apartment charging<", ">Office building<",
		"Nothing else on the connection", "This day has nothing else on the connection", ">0 W all day<", ">14:00<")
	saysNot(t, page, "data-load-shape", "A typical weekday", "Bring your own data", "Solar power", ">Region<")

	// A use lists its days: the single day before the week, each tagged
	// with what it is and its source's step.
	page = b.get("/replay?use=" + url.QueryEscape("apartment charging")).body
	says(t, page, ">A typical weekday<", ">A typical week<", "Tuesday 5 March 2019", "Tue 5 Mar to Mon 11 Mar 2019", ">Recorded · Hourly<",
		`value="`+_testLoadDay+`" checked`, "data-load-shape", "A typical weekday, 5 Mar 2019", "Apartment charging · a town · one reading every hour",
		">Other load<", ">Other load at its highest<", ">4 kW<", "100% of the peak of 4 kW", ">Energy of the other load<", ">40.0 kWh<",
		">Left for compute at that moment<", ">2 kW<", ">00:00, the day", ">As recorded, up to 4 kW<",
		"Source: "+_testLoadSource+".", `href="`+_testSourceURL+`"`, "Original dataset", "The other load over the day, as recorded")
	saysNot(t, page, "The busiest day", "This day has nothing else on the connection", "Too little sun")
	if i, j := strings.Index(page, ">A typical weekday<"), strings.Index(page, ">A typical week<"); i > j {
		t.Error("the week is listed before the day")
	}
	// The shape is drawn flat from one reading to the next: the step up at
	// 08:00 is a vertical line, at a third of the chart's width.
	if !strings.Contains(page, "L333.3,183L333.3,126") {
		t.Errorf("the chart has no vertical step at 08:00:\n%s", page[strings.Index(page, "data-load-shape"):][:1800])
	}

	// The week is drawn over its seven days.
	page = b.get("/replay?day=" + _testLoadWeek).body
	says(t, page, "A typical week, from 5 Mar 2019", ">Days<", "7, to midnight after Mon 11 Mar", ">Tue<", ">Mon<", "over the seven days")

	// With no peak stored the day has nothing to be scaled to.
	tc.sharedSite("6000", "")
	page = b.get("/replay?day=" + _testLoadDay).body
	says(t, page, "Nothing to scale the day to", "Set it in Settings.", ">100%<", ">As recorded, scaled to no peak yet<")
	v := url.Values{"token": {b.token(b.get("/replay"))}, "day": {_testLoadDay}, "speed": {"144"}}
	if got := b.post("/replay/start", v); got.status != http.StatusUnprocessableEntity || !strings.Contains(got.body, "Other load at its peak") {
		t.Errorf("start with no peak stored = %d, want 422 naming the setting", got.status)
	}
}

func TestOnlyASharedConnectionListsRecordedDays(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.sharedSite("6000", "4000")
	tc.inv.mu.Lock()
	tc.inv.stored[_keySitePlace] = _placeRack
	tc.inv.mu.Unlock()
	page := b.get("/replay?day=" + _testLoadDay).body
	says(t, page, "This day has nothing else on the connection", ">0 W all day<")
	saysNot(t, page, "Other load on the connection", "A typical weekday", "data-load-shape", "Apartment charging")
	v := url.Values{"token": {b.token(b.get("/replay"))}, "day": {_testLoadDay}, "speed": {"144"}}
	if got := b.post("/replay/start", v); got.status != http.StatusUnprocessableEntity || !strings.Contains(got.body, "Only a shared connection") {
		t.Errorf("a rack starting a recorded day = %d, want 422: it has nothing else on it", got.status)
	}
	// And a solar site does not list them among its days of sun.
	tc.inv.mu.Lock()
	tc.inv.stored[_keySiteKind], tc.inv.stored[_keySitePlace] = _kindSolar, _placeSolar
	tc.inv.mu.Unlock()
	saysNot(t, b.get("/replay").body, "A typical weekday", "Apartment charging")
}

func TestSettingsAskASharedConnectionForItsOtherLoad(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.sharedSite("6000", "")
	page := b.get("/settings")
	says(t, page.body, "Other load at its peak, kW", "Scales the recorded day to the size of what shares your connection.", `name="peak_kw"`)
	form := func(peak string) url.Values {
		return url.Values{"token": {b.token(b.get("/settings"))}, "name": {"North yard"}, "place": {_placeShared}, "limit": {"6"}, "peak_kw": {peak}}
	}
	if got := b.post("/settings", form("4")); got.status != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", got.status, got.body)
	}
	if got := tc.inv.storedSettings(); !strings.Contains(got, _keySitePeak+"=4000") || !strings.Contains(got, _keySiteLimit+"=6000") {
		t.Errorf("stored: %q, want a peak of 4000 W and a limit of 6000 W", got)
	}
	says(t, b.get("/settings").body, `name="peak_kw" type="text" inputmode="decimal" value="4"`)
	if got := b.post("/settings", form("-1")); got.status != http.StatusBadRequest || !strings.Contains(got.body, "Enter a number of kW above 0.") {
		t.Errorf("a peak of -1 = %d, want 400 with a line under the field", got.status)
	}
	// Left empty, none is stored.
	if got := b.post("/settings", form("")); got.status != http.StatusSeeOther {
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
	says(t, b.get("/replay/run").body, "Site time 00:00", "A typical weekday", "the other load takes 0.1 kW")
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

	// The result lists the spell with its start and its length, and says
	// where the other load is from.
	page := b.get("/").body
	says(t, page, "The site was over the connection limit at 1 reading.", "data-spells", "Spells over the limit",
		">Started<", ">Lasted<", ">18:00<", ">60 seconds<", ">Most over<", ">100 W<",
		"It replayed a recorded day, one reading every hour, scaled to a peak of 0.4 kW.", "Source: "+_testLoadSource+".",
		`href="`+_testSourceURL+`"`, ">00:00<")
	if n := strings.Count(page, "data-spell "); n != 1 {
		t.Errorf("%d spells listed, want 1", n)
	}
}
