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

// siteArticle is the card of the site named name on the Sites page, with
// its tags taken out.
func siteArticle(t *testing.T, body, name string) string {
	t.Helper()
	for _, part := range strings.Split(body, "<article")[1:] {
		if end := strings.Index(part, "</article>"); end >= 0 {
			part = part[:end]
		}
		if strings.Contains(part, ">"+name+"<") {
			return _spaceRE.ReplaceAllString(stripTags(part), " ")
		}
	}
	t.Fatalf("no card of the site %q on the page", name)
	return ""
}

// TestTheDemosGarageTakesItsSizesFromTheConfig: the garage of a larger
// simulated fleet has that fleet's grid connection and charger peak.
func TestTheDemosGarageTakesItsSizesFromTheConfig(t *testing.T) {
	tc, _ := newReplayConsole(t)
	tc.inv.mu.Lock()
	tc.inv.sites = nil
	tc.inv.mu.Unlock()
	tc.seed, tc.garageLimitW, tc.garagePeakW = true, 40000, 24000
	tc.start()
	b := tc.browser()
	b.signIn(_testEmail, _testPassword)
	garage := siteArticle(t, b.get("/sites").body, "Apartment garage")
	for _, want := range []string{"Grid connection 40 kW", "Charger peak 24 kW"} {
		if !strings.Contains(garage, want) {
			t.Errorf("the garage's card has no %q: %q", want, garage)
		}
	}
}

func TestTheDemosTwoSites(t *testing.T) {
	tc, _ := newReplayConsole(t)
	tc.inv.mu.Lock()
	tc.inv.sites = nil
	tc.inv.mu.Unlock()
	tc.seed = true
	tc.start()
	b := tc.browser()
	b.signIn(_testEmail, _testPassword)

	// With no site, the console makes the demo's two and opens the
	// garage.
	page := b.get("/sites")
	if page.status != http.StatusOK {
		t.Fatalf("GET /sites = %d to %q", page.status, page.location)
	}
	says(t, page.body, "<title>WattPlane Console: Sites</title>", `href="/sites/new"`, "New site",
		"The 4 GPUs here are simulated. Nothing real is touched. Sites share them, and one replay runs at a time.", "data-strip", "data-mode", ">Simulation<", "Install on real GPUs")
	saysNot(t, page.body, `href="/replay"`, `href="/results"`, `href="/gpus"`)
	garage, rooftop := siteArticle(t, page.body, "Apartment garage"), siteArticle(t, page.body, "Rooftop")
	for _, want := range []string{"EV charging site", "Grid connection 5 kW", "Charger peak 3.5 kW", "GPUs 4", "No replay yet"} {
		if !strings.Contains(garage, want) {
			t.Errorf("the garage's card has no %q: %q", want, garage)
		}
	}
	for _, want := range []string{"Solar &#43; battery", "Solar 8 kW", "Battery 20 kWh", "GPUs 4", "No replay yet"} {
		if !strings.Contains(rooftop, want) {
			t.Errorf("the rooftop's card has no %q: %q", want, rooftop)
		}
	}
	if strings.Index(page.body, ">Apartment garage<") > strings.Index(page.body, ">Rooftop<") {
		t.Error("the garage is not the first card")
	}
	if got := tc.inv.stored[_keySiteName]; got != "Apartment garage" {
		t.Errorf("the open site is %q, want the garage", got)
	}
	// They are made once.
	b.get("/sites")
	if n := len(tc.inv.sites); n != 2 {
		t.Errorf("%d sites after a second look, want 2", n)
	}

	// Inside the garage: its name and type are in the menu, and the
	// menu has the site's pages.
	replay := b.get("/replay")
	says(t, replay.body, "Apartment garage", "EV charging site", `href="/sites"`, `href="/results"`, `href="/gpus"`, `href="/site"`)
}

func TestOpenASiteAndKeepEachSitesSettingsAndRuns(t *testing.T) {
	tc, b := newReplayConsole(t)
	// The first site is a solar one with a finished replay.
	page := b.get("/site")
	if a := b.post("/site", siteValues(b.token(page), "Yard", "8", "5", "20", "15")); a.status != http.StatusSeeOther {
		t.Fatalf("Save the first site = %d", a.status)
	}

	// A second one, an EV charging site, is opened as it is made.
	page = b.get("/sites/new?type=shared")
	says(t, page.body, `href="/sites"`, ">Cancel<")
	a := b.post("/sites/new", url.Values{"token": {b.token(page)}, "name": {"Garage"}, "place": {"shared"}, "limit": {"5"}, "peak_kw": {"3.5"}})
	if a.status != http.StatusSeeOther || a.location != "/replay" {
		t.Fatalf("Create site = %d to %q", a.status, a.location)
	}
	if got := tc.inv.stored[_keySiteName]; got != "Garage" {
		t.Fatalf("the open site is %q, want Garage", got)
	}
	if _, has := tc.inv.stored[_keySitePVPeak]; has {
		t.Error("the garage has the yard's solar")
	}

	page = b.get("/sites")
	yard, garage := siteArticle(t, page.body, "Yard"), siteArticle(t, page.body, "Garage")
	if !strings.Contains(yard, "Solar 8 kW") || !strings.Contains(garage, "Charger peak 3.5 kW") {
		t.Errorf("the cards:\n%q\n%q", yard, garage)
	}

	// Open the yard again: its numbers are back, the garage's are gone.
	var yardID string
	for _, st := range tc.inv.sites {
		if !st.GetOpen() {
			yardID = number(float64(st.GetId()))
		}
	}
	token := b.token(page)
	if a := b.post("/sites/open", url.Values{"site": {yardID}}); a.status != http.StatusForbidden {
		t.Errorf("Open without the token = %d, want 403", a.status)
	}
	a = b.post("/sites/open", url.Values{"token": {token}, "site": {yardID}})
	if a.status != http.StatusSeeOther || a.location != "/replay" {
		t.Fatalf("Open = %d to %q", a.status, a.location)
	}
	if got := tc.inv.stored[_keySiteName]; got != "Yard" {
		t.Errorf("the open site is %q, want Yard", got)
	}
	if got := tc.inv.stored[_keySitePVPeak]; got != "8000" {
		t.Errorf("the yard's solar is %q, want 8000", got)
	}
	if _, has := tc.inv.stored[_keySiteLimit]; has {
		t.Error("the yard has the garage's connection")
	}

	// While a replay runs, no other site is opened and none is made.
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d", got.status)
	}
	var garageID string
	for _, st := range tc.inv.sites {
		if !st.GetOpen() {
			garageID = number(float64(st.GetId()))
		}
	}
	a = b.post("/sites/open", url.Values{"token": {token}, "site": {garageID}})
	if a.status != http.StatusConflict {
		t.Fatalf("Open another site during a replay = %d, want 409", a.status)
	}
	// The page says why, and where the replay is.
	says(t, a.body, "data-replay-closes", "A replay is running on Yard. Every site shares the same GPUs",
		"so the other sites stay closed until it ends.", `href="/replay/run"`)
	if strings.Contains(a.body, "A replay is running. Stop it first.") {
		t.Error("the refused Open still has the short line")
	}
	if got := tc.inv.stored[_keySiteName]; got != "Yard" {
		t.Errorf("the open site is %q during the replay, want Yard", got)
	}
	// Sites says so before anyone presses "Open": the other site's card
	// has no button, and the replaying site's still has.
	sites := b.get("/sites").body
	says(t, sites, "data-replay-closes", "A replay is running on Yard.")
	says(t, siteArticle(t, sites, "Yard"), "Replaying", "Open")
	if n := strings.Count(sites, `aria-label="Open `); n != 1 {
		t.Errorf("%d Open buttons on Sites during a replay, want the replaying site's only", n)
	}
	if other := siteArticle(t, sites, "Garage"); !strings.Contains(other, "Closed while a replay runs") {
		t.Errorf("the other site's card during a replay: %s", other)
	}
	// The open one opens again: that changes nothing.
	if a := b.post("/sites/open", url.Values{"token": {token}, "site": {yardID}}); a.status != http.StatusSeeOther {
		t.Errorf("Open the open site during a replay = %d, want 303", a.status)
	}
	page = b.get("/sites/new?type=shared")
	a = b.post("/sites/new", url.Values{"token": {b.token(page)}, "name": {"Third"}, "place": {"shared"}, "limit": {"5"}})
	if a.status != http.StatusConflict {
		t.Errorf("Create site during a replay = %d, want 409", a.status)
	}
	says(t, a.body, "A replay is running. Stop it first.")
	if n := len(tc.inv.sites); n != 2 {
		t.Errorf("%d sites, want 2", n)
	}

	// A site that is gone, and no site named.
	if a := b.post("/sites/open", url.Values{"token": {token}, "site": {"x"}}); a.status != http.StatusBadRequest {
		t.Errorf("Open a site with no number = %d, want 400", a.status)
	}
}

func TestSitesSaysWhatTheGPUsAre(t *testing.T) {
	const share = "Sites share these GPUs, and one replay runs at a time."
	strip := func(body string) string {
		t.Helper()
		return textBetween(body, "data-strip", "\n      </div>")
	}

	// Simulation: the tag, the sentence and the link to the docs, above
	// the cards.
	tc, b := newReplayConsole(t)
	page := b.get("/sites").body
	says(t, strip(page), ">Simulation<", "The 4 GPUs here are simulated. Nothing real is touched. Sites share them, and one replay runs at a time.",
		`target="_blank"`, "Install on real GPUs")
	if strings.Index(page, "data-strip") > strings.Index(page, "data-site=") {
		t.Error("the strip is under the cards")
	}
	saysNot(t, page, "Sites share this cluster", "data-no-site")

	// Real GPUs: what the bar on the GPUs page says, and its button.
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400), nil)
	got := strip(b.get("/sites").body)
	says(t, got, ">Real GPUs<", "Nothing is set on these GPUs. "+share, `<a href="/gpus/set-limits"`, ">Set limits<")
	saysNot(t, got, "Install on real GPUs", "Simulation")

	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 400, 400), nil)
	got = strip(b.get("/sites").body)
	says(t, got, ">Real GPUs<", "WattPlane sets the limit of 4 GPUs. "+share, `<a href="/gpus/stop-limits"`, ">Stop setting limits<")

	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RESTORE, 250, 250), nil)
	got = strip(b.get("/sites").body)
	says(t, got, ">Real GPUs<", "Putting 4 GPUs back to their default limit. "+share)
	saysNot(t, got, "<a href=")
	if bar := b.get("/gpus").body; !strings.Contains(bar, "Putting 4 GPUs back to their default limit.") {
		t.Error("the GPUs page's bar does not say what the strip says")
	}
}

func TestSitesWithAServerAndNoSite(t *testing.T) {
	tc, _ := newReplayConsole(t)
	tc.inv.mu.Lock()
	tc.inv.sites = nil
	tc.inv.mu.Unlock()
	tc.start()
	b := tc.browser()
	b.signIn(_testEmail, _testPassword)

	page := b.get("/sites")
	if page.status != http.StatusOK {
		t.Fatalf("GET /sites with no site = %d to %q, want the page", page.status, page.location)
	}
	says(t, page.body, "<title>WattPlane Console: Sites</title>", "data-strip", ">Simulation<", "The 4 GPUs here are simulated.",
		"data-no-site", "No site yet.",
		"A site is one place where your GPUs get their power: a rack, a room, a venue, a charging site or a solar site.")
	if n := strings.Count(page.body, `href="/sites/new"`); n != 1 {
		t.Errorf("the page has %d links to New site, want the card's one", n)
	}
	if strings.Index(page.body, "data-strip") > strings.Index(page.body, "data-no-site") {
		t.Error("the strip is under the card")
	}
	saysNot(t, page.body, "Get started", "data-site=")
	// New site has its way back.
	says(t, b.get("/sites/new").body, `<a href="/sites"`, ">Cancel<")
}
