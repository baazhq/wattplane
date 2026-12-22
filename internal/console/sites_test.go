// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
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
		"Sites share this cluster&#39;s 4 simulated GPUs. One replay runs at a time.", "data-mode", ">Simulation<")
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
	says(t, a.body, "A replay is running. Stop it first.")
	if got := tc.inv.stored[_keySiteName]; got != "Yard" {
		t.Errorf("the open site is %q during the replay, want Yard", got)
	}
	says(t, siteArticle(t, b.get("/sites").body, "Yard"), "Replaying")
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
