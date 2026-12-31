// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// realSite is a console whose open site is a real one: a rack of
// rackW watts, on servers that report real power in a limit mode.
func realSite(t *testing.T, rackW string, mode inventoryv1.LimitMode) (*testConsole, *browser) {
	t.Helper()
	tc, b := newReplayConsole(t)
	tc.nodes.set(realNodes(mode, 400, 400), nil)
	tc.inv.mu.Lock()
	tc.inv.stored[_keySiteSource], tc.inv.stored[_keySiteName] = _sourceLive, "Lab rack"
	tc.inv.stored[_keySitePlace], tc.inv.stored[_keySiteKind] = _placeRack, "grid"
	tc.inv.stored[_keySiteLimit] = rackW
	if mode == inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS {
		tc.inv.stored[_keyLimitMode] = _limitAutonomous
	}
	tc.inv.mu.Unlock()
	return tc, b
}

func (tc *testConsole) source() string {
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	return tc.inv.stored[_keySiteSource]
}

func TestNewSiteAsksSimulatedOrReal(t *testing.T) {
	tc, b := newReplayConsole(t)

	page := b.get("/sites/new")
	says(t, page.body, "data-site-source", ">Simulated or real<",
		">Simulated site<", "Replays a recorded day. Nothing real is read.",
		">Real site<", "Follows the site&#39;s power as it is now.",
		`name="source" value="simulation" checked`, `name="source" value="live" style`)
	if strings.Index(page.body, ">Simulated or real<") > strings.Index(page.body, ">Site type<") {
		t.Error("the type is asked before simulated or real")
	}

	// A real site of a type whose power moves is not made.
	a := b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Yard"}, "place": {_placeShared}, "limit": {"4.5"}})
	if a.status != http.StatusBadRequest || tc.source() != "" {
		t.Fatalf("a real EV charging site = %d, stored source %q: want 400 and none", a.status, tc.source())
	}
	says(t, a.body, `name="source" value="live" checked`, `name="place" value="rack" checked`)

	// A real rack is made, and opens on Live.
	a = b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Lab rack"}, "place": {_placeRack}, "rack_kw": {"3"}})
	if a.status != http.StatusSeeOther || a.location != "/live" {
		t.Fatalf("Create a real site = %d to %q, want 303 to /live: %s", a.status, a.location, a.body)
	}
	if got := tc.inv.storedSettings(); got != "site.connection_limit=3000 site.kind=grid site.name=Lab rack site.place=rack site.source=live site.time_zone=Etc/GMT-3" {
		t.Errorf("stored %q", got)
	}
}

func TestASimulatedSiteStoresItsSource(t *testing.T) {
	tc, b := newReplayConsole(t)
	page := b.get("/sites/new")
	a := b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceSimulation}, "name": {"Yard"}, "place": {_placeRack}, "rack_kw": {"3"}})
	if a.status != http.StatusSeeOther || a.location != "/replay" {
		t.Fatalf("Create a simulated site = %d to %q, want 303 to /replay", a.status, a.location)
	}
	if got := tc.source(); got != _sourceSimulation {
		t.Errorf("stored source %q, want simulation", got)
	}
	// It has no Live page.
	if a := b.get("/live"); a.status != http.StatusSeeOther || a.location != "/replay" {
		t.Errorf("GET /live on a simulated site = %d to %q, want 303 to /replay", a.status, a.location)
	}
	if a := b.get("/live/live"); a.status != http.StatusNoContent {
		t.Errorf("GET /live/live on a simulated site = %d, want 204", a.status)
	}
	saysNot(t, b.get("/replay").body, `href="/live"`)
}

func TestARealSiteClosesTheOthers(t *testing.T) {
	tc, b := garage(t)
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400), nil)
	tc.inv.mu.Lock()
	var other int64
	for _, st := range tc.inv.sites {
		if !st.GetOpen() {
			other = st.GetId()
		}
	}
	tc.inv.mu.Unlock()
	page := b.get("/sites/new")
	a := b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Lab rack"}, "place": {_placeRack}, "rack_kw": {"3"}})
	if a.status != http.StatusSeeOther || a.location != "/live" {
		t.Fatalf("Create a real site = %d to %q", a.status, a.location)
	}

	// The console opens on Live, and the pages of a simulated site lead
	// there.
	for _, path := range []string{"/", "/replay", "/results", "/results/compare", "/replay/run", "/replay/upload"} {
		if a := b.get(path); a.status != http.StatusSeeOther || a.location != "/live" {
			t.Errorf("GET %s on a real site = %d to %q, want 303 to /live", path, a.status, a.location)
		}
	}
	token := b.token(b.get("/settings"))
	if a := b.post("/replay/start", url.Values{"token": {token}, "day": {_testLoadDay}, "speed": {"144"}}); a.status != http.StatusSeeOther || a.location != "/live" {
		t.Errorf("Start replay on a real site = %d to %q, want 303 to /live", a.status, a.location)
	}
	if tc.srv.live() != nil || tc.inv.lastRun() != nil {
		t.Error("a replay started on a real site")
	}

	// Sign-in leads there too.
	if a := tc.browser().signIn(_testEmail, _testPassword); a.status != http.StatusSeeOther || a.location != "/live" {
		t.Errorf("sign-in with a real site = %d to %q, want 303 to /live", a.status, a.location)
	}

	// The side menu has Live in place of Replay and Results, and its
	// box lists no other site.
	live := b.get("/live")
	if live.status != http.StatusOK {
		t.Fatalf("GET /live = %d", live.status)
	}
	says(t, live.body, "<title>WattPlane Console: Live</title>", `<a href="/live" `, `data-mode="live"`, ">Lab rack<")
	saysNot(t, live.body, `<a href="/replay" `, `<a href="/results" `, `aria-label="Switch to `)

	// Sites lists the real site first; the others are closed.
	sites := b.get("/sites").body
	says(t, sites, "data-real-site", "data-closed", "Closed while Lab rack is live")
	saysNot(t, sites, `<a href="/sites/new"`)
	if strings.Index(sites, ">Lab rack<") > strings.Index(sites, "Closed while Lab rack is live") {
		t.Error("the real site is not the first card")
	}

	// No other site opens, and none is made.
	want := "Lab rack is a real site and runs these GPUs. The other sites stay closed until it is deleted."
	a = b.post("/sites/open", url.Values{"token": {token}, "site": {strconv.FormatInt(other, 10)}})
	if a.status != http.StatusConflict || !strings.Contains(a.body, want) {
		t.Errorf("open another site = %d, want 409 with %q", a.status, want)
	}
	if a := b.get("/sites/new"); a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Errorf("GET /sites/new with a real site = %d to %q, want 303 to /sites", a.status, a.location)
	}
	a = b.post("/sites/new", url.Values{"token": {token}, "name": {"Yard"}, "place": {_placeRack}, "rack_kw": {"3"}})
	if a.status != http.StatusConflict || !strings.Contains(a.body, want) {
		t.Errorf("make a site with a real site = %d, want 409 with %q", a.status, want)
	}
	if got := tc.source(); got != _sourceLive {
		t.Fatalf("the open site's source is %q, want live", got)
	}

	// Deleted, the others open again.
	if a := b.post("/site/delete", url.Values{"token": {token}}); a.status != http.StatusSeeOther {
		t.Fatalf("Delete the real site = %d: %s", a.status, a.body)
	}
	if a := b.post("/sites/open", url.Values{"token": {token}, "site": {strconv.FormatInt(other, 10)}}); a.status != http.StatusSeeOther || a.location == "/live" {
		t.Errorf("open a site after the delete = %d to %q", a.status, a.location)
	}
	says(t, b.get("/sites").body, `<a href="/sites/new"`)
}

func TestLimitsBeingSetHoldARealSite(t *testing.T) {
	// Limits are being set on real GPUs of a simulated site: no real
	// site is made.
	tc, b := newReplayConsole(t)
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 400, 400), nil)
	tc.inv.mu.Lock()
	tc.inv.stored[_keyLimitMode] = _limitAutonomous
	tc.inv.mu.Unlock()
	page := b.get("/sites/new")
	says(t, page.body, "data-source-refused", "Stop setting limits first.", `name="source" value="live" disabled`, `name="source" value="simulation" checked`)
	saysNot(t, page.body, "Follows the site&#39;s power as it is now.")
	a := b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Lab rack"}, "place": {_placeRack}, "rack_kw": {"3"}})
	if a.status != http.StatusConflict || tc.source() != "" {
		t.Fatalf("a real site while limits are set = %d, stored source %q: want 409 and none", a.status, tc.source())
	}
	says(t, a.body, "Stop setting limits first.")

	// And a real site is not deleted.
	tc, b = realSite(t, "3000", inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS)
	page = b.get("/site/delete")
	says(t, page.body, "data-delete-limits", `<a href="/gpus/stop-limits"`, ">Stop setting limits</a>, then delete the site.")
	saysNot(t, page.body, `action="/site/delete"`)
	a = b.post("/site/delete", url.Values{"token": {b.token(b.get("/settings"))}})
	if a.status != http.StatusConflict || tc.source() != _sourceLive {
		t.Fatalf("delete a real site while limits are set = %d, source %q: want 409 and live", a.status, tc.source())
	}
	says(t, a.body, "data-delete-limits", ">Stop setting limits</a>, then delete the site.")

	// Simulated GPUs hold nothing.
	tc.nodes.set(replayNodes(400, 400), nil)
	saysNot(t, b.get("/site/delete").body, "data-delete-limits")
}

func TestTheTagOfARealSite(t *testing.T) {
	tc, b := realSite(t, "3000", inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND)
	page := b.get("/live").body
	says(t, page, `data-mode="live"`, "</span>Live</span>")
	saysNot(t, page, "Simulated site", "test switch", ">Simulation<")

	nodes := realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400)
	for _, n := range nodes {
		n.Info.TestSwitch = true
	}
	tc.nodes.set(nodes, nil)
	says(t, b.get("/gpus").body, `data-mode="live"`, "</span>Live (test switch)</span>")

	// A real site on simulated GPUs says so, and not in the good colours.
	tc.nodes.set(replayNodes(400, 400), nil)
	page = b.get("/live").body
	says(t, page, ">Live site, simulated GPUs<")
	saysNot(t, page, `data-mode="live"`)
}

func TestLivePageInRecommendOnly(t *testing.T) {
	// Four GPUs at 400 W and two servers of 200 W draw 2 kW on a rack of
	// 1.5 kW; WattPlane wants the flexible ones at 150 W.
	tc, b := realSite(t, "1500", inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND)
	nodes := realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400)
	for _, n := range nodes {
		n.Gpus[1].DesiredLimitMw = 150_000
	}
	tc.nodes.set(nodes, nil)

	page := b.get("/live")
	if page.status != http.StatusOK {
		t.Fatalf("GET /live = %d", page.status)
	}
	says(t, page.body, `data-src="/live/live"`, ">Fixed limit<", " at the site<",
		`data-limits="recommend"`, ">Recommend only<", "Nothing is set on these GPUs. WattPlane wants a lower limit on 2 GPUs.", `<a href="/gpus/set-limits"`, ">Set limits<",
		">Rack power<", ">1.5 kW<", ">Fixed<",
		">GPU power<", ">2 kW<", "0.5 kW over the rack&#39;s power",
		">WattPlane wants<", ">1.5 kW<", "Flexible GPUs at 150 W",
		">Power today<", "Nothing is set yet", ">Events<", "Nothing today.",
		">serve-rack-a<", ">batch-rack-b<")
	saysNot(t, page.body, ">Overshoots<", "data-all-gpus", "data-controller-down", "Firm work keeps power first")

	// The part that reloads carries the same.
	part := b.get("/live/live")
	if part.status != http.StatusOK {
		t.Fatalf("GET /live/live = %d", part.status)
	}
	says(t, part.body, `data-live="bars"`, `data-live="when"`, `data-live="body"`, ">WattPlane wants<")

	// A controller that does not answer is said, with nothing about safe
	// limits: nothing was set.
	tc.set(false, false)
	down := b.get("/live").body
	says(t, down, "data-controller-down", "The site controller is not responding.")
	saysNot(t, down, "Every GPU is at its safe limit.")
}

func TestLivePageWithLimitsSet(t *testing.T) {
	tc, b := realSite(t, "1500", inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS)
	// A few readings of the day: the GPUs draw 2 kW with their servers,
	// then follow 250 W each.
	for range 3 {
		tc.clock.Advance(10 * time.Second)
		tc.inv.record(tick{site: tc.clock.Now(), meter: true, ceilingW: 1500, limitW: 400})
	}
	for range 3 {
		tc.clock.Advance(10 * time.Second)
		tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 250, 250), nil)
		tc.inv.record(tick{site: tc.clock.Now(), meter: true, ceilingW: 1500, limitW: 250})
	}

	page := b.get("/live").body
	says(t, page, ">Fixed limit<", ">Rack power<", ">1.5 kW<", ">GPU power<", ">1.4 kW<",
		">Overshoots<", ">Today<", "Firm work keeps power first", ">Power today<", "<svg")
	saysNot(t, page, `data-limits="recommend"`, ">WattPlane wants<", "Nothing is set yet", ">Set limits<")
	if !strings.Contains(page, ">1<") && !strings.Contains(page, ">0<") {
		t.Error("the page shows no count of overshoots")
	}

	tc.set(false, false)
	says(t, b.get("/live").body, "data-controller-down", "The site controller is not responding. Every GPU is at its safe limit.")
}

func TestLivePageListsEightGPUs(t *testing.T) {
	tc, b := realSite(t, "9000", inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS)
	var nodes []*inventoryv1.Node
	for range 3 {
		nodes = append(nodes, realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 400, 400)...)
	}
	for i, n := range nodes {
		n.Info.Name = "rack-" + strconv.Itoa(i)
	}
	tc.nodes.set(nodes, nil)
	page := b.get("/live").body
	says(t, page, "data-all-gpus", ">All 12 GPUs<")
	body := page[strings.Index(page, "data-gpus"):strings.Index(page, "data-events")]
	if n := strings.Count(body, `<th scope="row"`); n != 8 {
		t.Errorf("the page lists %d GPUs, want 8", n)
	}
	if firm := strings.Count(body, ">Firm<"); firm != 4 {
		t.Errorf("%d of the rows are firm, want 4", firm)
	}
}

func TestSitePageOfARealSite(t *testing.T) {
	tc, b := realSite(t, "3000", inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND)
	page := b.get("/site")
	says(t, page.body, "data-real-site", ">Real site<", ">Data center rack</span>", "Reclaim power from idle GPUs", "Idle GPUs give their power to working ones.", "Used from the next reading.")
	saysNot(t, page.body, "Used from the next replay.", `name="source"`)

	a := b.post("/site", url.Values{"token": {b.token(page)}, "name": {"Lab rack"}, "place": {_placeRack}, "rack_kw": {"4"}, "idle_release": {"on"}})
	if a.status != http.StatusSeeOther && a.status != http.StatusOK {
		t.Fatalf("Save the real site = %d: %s", a.status, a.body)
	}
	tc.inv.mu.Lock()
	limit, release, source := tc.inv.stored[_keySiteLimit], tc.inv.stored[_keyIdleRelease], tc.inv.stored[_keySiteSource]
	tc.inv.mu.Unlock()
	if limit != "4000" || release != _on || source != _sourceLive {
		t.Errorf("stored limit %q, idle release %q, source %q: want 4000, on, live", limit, release, source)
	}

	// A simulated site has no such switch on its Site page.
	tc.inv.mu.Lock()
	delete(tc.inv.stored, _keySiteSource)
	tc.inv.mu.Unlock()
	saysNot(t, b.get("/site").body, "data-real-site", "Reclaim power from idle GPUs")
}

func TestLiveEventsOfABudgetFromOutside(t *testing.T) {
	// A rack of 3 kW: a budget from outside of 1.2 kW lowers the limit,
	// and ends.
	tc, b := realSite(t, "3000", inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS)
	record := func(tk tick) {
		tc.clock.Advance(10 * time.Second)
		tk.site, tk.meter, tk.ceilingW = tc.clock.Now(), true, 3000
		tc.inv.record(tk)
	}
	record(tick{limitW: 400})
	saysNot(t, b.get("/live").body, "External cap")

	// A budget above what the rack allows lowers nothing: no event.
	record(tick{limitW: 400, outsideID: 7, outsideW: 5000})
	saysNot(t, b.get("/live").body, "External cap")

	for range 3 {
		record(tick{limitW: 200, rule: _ruleOutside, outsideID: 8, outsideW: 1200})
	}
	page := b.get("/live").body
	says(t, page, "External cap of 1,200 W arrived")
	saysNot(t, page, "External cap ended")
	if n := strings.Count(page, "External cap of"); n != 1 {
		t.Errorf("the cap's arrival is said %d times, want once", n)
	}

	record(tick{limitW: 400})
	record(tick{limitW: 400})
	page = b.get("/live").body
	says(t, page, "External cap of 1,200 W arrived", "External cap ended")
	if n := strings.Count(page, "External cap ended"); n != 1 {
		t.Errorf("the cap's end is said %d times, want once", n)
	}
}
