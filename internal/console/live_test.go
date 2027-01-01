// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// realSiteConsole is a console whose open site is a real one: a rack of
// rackW watts, on servers that report real power in a limit mode.
func realSiteConsole(t *testing.T, rackW string, mode inventoryv1.LimitMode) (*testConsole, *browser) {
	t.Helper()
	tc, b := newReplayConsole(t)
	b = b.on(tc.realSite())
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

// realSite makes a real site the only site and the fake's data site: its
// settings are the fake's stored ones. It returns the site's id.
func (tc *testConsole) realSite() int64 {
	tc.inv.mu.Lock()
	tc.inv.sites = nil
	tc.inv.mu.Unlock()
	id := tc.inv.realSite(nil)
	tc.inv.follow(id)
	return id
}

// reals returns the real sites.
func (tc *testConsole) reals() []*inventoryv1.Site {
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	var out []*inventoryv1.Site
	for _, st := range tc.inv.sites {
		if st.GetReal() {
			out = append(out, st)
		}
	}
	return out
}

// settingsOf returns what a site that is not the data site stores, as
// "key=value" words in order.
func (tc *testConsole) settingsOf(id int64) string {
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	var out []string
	for key, value := range tc.inv.farLocked(id).stored {
		out = append(out, key+"="+value)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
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
	a := b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Yard"}, "place": {_placeShared}, "limit": {"4.5"}, "time_zone": {"Europe/Berlin"}})
	if a.status != http.StatusBadRequest || len(tc.reals()) != 0 {
		t.Fatalf("a real EV charging site = %d, %d real sites: want 400 and none", a.status, len(tc.reals()))
	}
	says(t, a.body, `name="source" value="live" checked`, `name="place" value="rack" checked`)

	// A real site asks its time zone, and offers the install's.
	says(t, page.body, `name="time_zone"`, `value="Etc/GMT-3"`, ">Time zone</label>", "The site&#39;s own clock.")
	a = b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Lab rack"}, "place": {_placeRack}, "rack_kw": {"3"}, "time_zone": {"Mars/Base"}})
	if a.status != http.StatusBadRequest || len(tc.reals()) != 0 {
		t.Fatalf("a time zone that is none = %d, %d real sites: want 400 and none", a.status, len(tc.reals()))
	}
	says(t, a.body, "Enter a time zone such as Europe/Berlin or UTC.")

	// A real rack is made beside the open site, which stays open, and
	// leads to its own Add GPU servers.
	tc.inv.changed()
	a = b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Lab rack"}, "place": {_placeRack}, "rack_kw": {"3"}, "time_zone": {"Europe/Berlin"}})
	reals := tc.reals()
	if len(reals) != 1 {
		t.Fatalf("Create a real site = %d, %d real sites: %s", a.status, len(reals), a.body)
	}
	id := reals[0].GetId()
	if a.status != http.StatusSeeOther || a.location != pageOf(id, "/gpus/add") {
		t.Fatalf("Create a real site = %d to %q, want 303 to %s", a.status, a.location, pageOf(id, "/gpus/add"))
	}
	if got := tc.settingsOf(id); got != "site.connection_limit=3000 site.kind=grid site.name=Lab rack site.place=rack site.source=live site.time_zone=Europe/Berlin" {
		t.Errorf("stored %q", got)
	}
	if got := tc.inv.storedSettings(); strings.Contains(got, "Lab rack") || strings.Contains(got, _sourceLive) {
		t.Errorf("the open site took the real site's settings: %q", got)
	}
	for _, call := range tc.inv.changed() {
		if strings.HasPrefix(call, "OpenSite") {
			t.Errorf("making a real site made the call %s", call)
		}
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

// With a real site live, the simulated sites stay as they were: one
// opens, one is made and a replay starts. The real site's pages carry
// it in their address.
func TestARealSiteLeavesTheOthersOpen(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.inv.mu.Lock()
	first := tc.inv.sites[0].GetId()
	tc.inv.mu.Unlock()
	page := b.get("/sites/new")
	a := b.post("/sites/new", url.Values{"token": {b.token(page)}, "source": {_sourceLive}, "name": {"Lab rack"}, "place": {_placeRack}, "rack_kw": {"3"}, "time_zone": {"Europe/Berlin"}})
	if a.status != http.StatusSeeOther || len(tc.reals()) != 1 {
		t.Fatalf("Create a real site = %d to %q", a.status, a.location)
	}
	id := tc.reals()[0].GetId()
	base := pageOf(id, "")

	// The console opens on Sites, after sign-in too, and the simulated
	// site's pages are where they were.
	if a := b.get("/"); a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Errorf("GET / = %d to %q, want 303 to /sites", a.status, a.location)
	}
	if a := tc.browser().signIn(_testEmail, _testPassword); a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Errorf("sign-in with a real site = %d to %q, want 303 to /sites", a.status, a.location)
	}
	for _, path := range []string{"/replay", "/results", "/replay/upload", "/site", "/gpus"} {
		if a := b.get(path); a.status != http.StatusOK {
			t.Errorf("GET %s beside a real site = %d to %q, want 200", path, a.status, a.location)
		}
	}

	// The real site's pages carry it in their address, and so do their
	// links. Its side menu has Live in place of Replay and Results.
	live := b.get(base + "/live")
	if live.status != http.StatusOK {
		t.Fatalf("GET %s/live = %d to %q", base, live.status, live.location)
	}
	says(t, live.body, "<title>WattPlane Console: Live</title>", `<a href="`+base+`/live" `, `<a href="`+base+`/gpus" `, `<a href="`+base+`/site" `,
		`href="`+base+`/settings"`, `data-src="`+base+`/live/live"`, ">Lab rack<")
	saysNot(t, live.body, `<a href="/replay" `, `<a href="/results" `, `href="/live"`, `href="/gpus"`)
	for _, path := range []string{"/gpus", "/site", "/settings", "/gpus/add", "/gpus/set-limits", "/site/delete"} {
		a := b.get(base + path)
		if a.status != http.StatusOK && a.location != base+"/gpus" {
			t.Errorf("GET %s%s = %d to %q", base, path, a.status, a.location)
		}
		saysNot(t, a.body, `href="/live"`, `href="/gpus"`, `href="/site"`, `action="/site"`, `action="/gpus/`)
	}
	// A page the site does not have leads to its Live, and a site that
	// is none to Sites.
	if a := b.get(base + "/replay"); a.status != http.StatusSeeOther || a.location != base+"/live" {
		t.Errorf("GET %s/replay = %d to %q, want 303 to its Live", base, a.status, a.location)
	}
	if a := b.get("/sites/999999/live"); a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Errorf("the Live page of no site = %d to %q, want 303 to /sites", a.status, a.location)
	}
	if a := b.get("/sites/999999/live/live"); a.status != http.StatusNoContent {
		t.Errorf("the Live part of no site = %d, want 204", a.status)
	}

	// Sites lists the real site first and the simulated sites after it,
	// open as before, with "New site".
	sites := b.get("/sites").body
	says(t, sites, "data-real-sites", "data-real-site", "data-simulated-sites", `<a href="/sites/new"`, ">Real sites<", ">Simulated sites<", `href="`+base+`/gpus/add"`, ">Add GPU servers<", "Waiting for servers")
	saysNot(t, sites, "Closed while")
	if strings.Index(sites, ">Lab rack<") > strings.Index(sites, "data-simulated-sites") {
		t.Error("the real site is not listed first")
	}

	// Choosing the real site changed nothing.
	tc.inv.changed()
	b.get(base + "/live")
	b.get(base + "/site")
	b.get(base + "/gpus")
	if calls := tc.inv.changed(); len(calls) != 0 {
		t.Errorf("opening the real site's pages made the calls %v", calls)
	}

	// A simulated site is made, another opens, and a replay starts.
	token := b.token(b.get("/settings"))
	if a := b.post("/sites/new", url.Values{"token": {token}, "name": {"Yard"}, "place": {_placeRack}, "rack_kw": {"3"}}); a.status != http.StatusSeeOther {
		t.Errorf("make a simulated site beside a real one = %d, want 303", a.status)
	}
	if a := b.post("/sites/open", url.Values{"token": {token}, "site": {strconv.FormatInt(first, 10)}}); a.status != http.StatusSeeOther {
		t.Errorf("open another site = %d: want 303", a.status)
	}
	if a := b.startReplay(_testDay, "144"); a.status != http.StatusSeeOther || a.location != "/replay/run" {
		t.Errorf("Start replay beside a real site = %d to %q, want 303 to /replay/run", a.status, a.location)
	}
	if tc.srv.live() == nil {
		t.Error("no replay started beside a real site")
	}

	// While the replay runs the real site is deleted from its own Site
	// page, and Sites lists the others as they were.
	page = b.get(base + "/site/delete")
	says(t, page.body, "Delete Lab rack?", "data-kept-real", `action="`+base+`/site/delete"`)
	saysNot(t, page.body, "data-delete-running")
	before := len(tc.inv.sites)
	if a := b.post(base+"/site/delete", url.Values{"token": {token}}); a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Fatalf("Delete the real site = %d to %q: %s", a.status, a.location, a.body)
	}
	if len(tc.reals()) != 0 || len(tc.inv.sites) != before-1 || tc.srv.live() == nil {
		t.Errorf("after the delete: %d real sites, %d sites (were %d), replay going %t", len(tc.reals()), len(tc.inv.sites), before, tc.srv.live() != nil)
	}
	sites = b.get("/sites").body
	saysNot(t, sites, "Lab rack", "data-real-sites")
	says(t, sites, ">Yard<", `<a href="/sites/new"`)
	if a := b.get(base + "/live"); a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Errorf("the deleted site's Live = %d to %q, want 303 to /sites", a.status, a.location)
	}
}

func TestLimitsBeingSetHoldARealSite(t *testing.T) {
	// A real site is not deleted while limits are being set.
	tc, b := realSiteConsole(t, "3000", inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS)
	page := b.get("/site/delete")
	says(t, page.body, "data-delete-limits", `<a href="/gpus/stop-limits"`, ">Stop setting limits</a>, then delete the site.")
	saysNot(t, page.body, `action="/site/delete"`)
	a := b.post("/site/delete", url.Values{"token": {b.token(b.get("/settings"))}})
	if a.status != http.StatusConflict || tc.source() != _sourceLive {
		t.Fatalf("delete a real site while limits are set = %d, source %q: want 409 and live", a.status, tc.source())
	}
	says(t, a.body, "data-delete-limits", ">Stop setting limits</a>, then delete the site.")

	// Simulated GPUs hold nothing.
	tc.nodes.set(replayNodes(400, 400), nil)
	saysNot(t, b.get("/site/delete").body, "data-delete-limits")
}

func TestTheTagOfARealSite(t *testing.T) {
	tc, b := realSiteConsole(t, "3000", inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND)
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
	tc, b := realSiteConsole(t, "1500", inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND)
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
	tc, b := realSiteConsole(t, "1500", inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS)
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
	tc, b := realSiteConsole(t, "9000", inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS)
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
	tc, b := realSiteConsole(t, "3000", inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND)
	page := b.get("/site")
	says(t, page.body, "data-real-site", ">Real site<", ">Data center rack</span>", "Reclaim power from idle GPUs", "Idle GPUs give their power to working ones.", "Used from the next reading.")
	saysNot(t, page.body, "Used from the next replay.", `name="source"`)

	a := b.post("/site", url.Values{"token": {b.token(page)}, "name": {"Lab rack"}, "place": {_placeRack}, "rack_kw": {"4"}, "idle_release": {"on"}, "time_zone": {"Europe/Berlin"}})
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
	tc, b := realSiteConsole(t, "3000", inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS)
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
