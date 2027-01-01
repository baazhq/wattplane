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

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// twoRealSites is a console with two real sites live: "Lab rack", a rack
// of 3 kW on the servers rack-a and rack-b, and "Expo hall", a venue on
// the servers hall-a and hall-b. Both only recommend. It returns their
// ids.
func twoRealSites(t *testing.T) (tc *testConsole, b *browser, rack, hall int64) {
	t.Helper()
	tc, b = realSiteConsole(t, "3000", inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND)
	rack = tc.inv.dataSite
	hall = tc.inv.realSite(map[string]string{
		_keySiteName: "Expo hall", _keySitePlace: _placeVenue, _keySiteKind: "grid", _keySiteLimit: "8000",
	})
	nodes := realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400)
	nodes[0].Info.Name, nodes[1].Info.Name = "hall-a", "hall-b"
	tc.inv.mu.Lock()
	tc.inv.farLocked(hall).nodes = nodes
	tc.inv.mu.Unlock()
	b.site = ""
	return tc, b, rack, hall
}

// Two real sites are live: each page of one shows only its own servers,
// GPUs, settings and tokens, and each site's pages keep it in their
// address, so two tabs show two sites and a reload keeps each.
func TestEachRealSiteHasItsOwnPages(t *testing.T) {
	tc, b, rack, hall := twoRealSites(t)
	onRack, onHall := pageOf(rack, ""), pageOf(hall, "")

	// Sites: both cards, real sites first, with the sum beside the heading.
	sites := b.get("/sites").body
	says(t, sites, ">Real sites<", "8 GPUs, drawing ", ">Lab rack<", ">Expo hall<", `href="`+onRack+`/live"`, `href="`+onHall+`/live"`,
		">Limit now<", ">GPU power<", ">GPUs<", ">Recommend only<", `data-state="live"`, ">2 servers<")
	if strings.Count(sites, "data-real-site ") != 2 && strings.Count(sites, "data-real-site") < 2 {
		t.Errorf("Sites does not list two real sites")
	}

	// The side menu names the site in use and lists the other real site
	// first, then the simulated sites, then "All sites".
	live := b.get(onHall + "/live").body
	says(t, live, ">Expo hall<", `href="`+onRack+`/live" class="siteitem" data-real-site`, ">All sites<")
	saysNot(t, live, `href="`+onHall+`/live" class="siteitem" data-real-site`)

	// Choosing a site changes nothing, and two tabs keep their sites.
	tc.inv.changed()
	for range 2 {
		for _, c := range []struct{ base, own, other string }{{onRack, "Lab rack", "Expo hall</h"}, {onHall, "Expo hall", "Lab rack</h"}} {
			for _, path := range []string{"/live", "/gpus", "/site", "/settings", "/gpus/add", "/gpus/set-limits"} {
				a := b.get(c.base + path)
				if a.status != http.StatusOK {
					t.Fatalf("GET %s%s = %d to %q", c.base, path, a.status, a.location)
				}
				says(t, a.body, ">"+c.own+"<")
			}
		}
	}
	if calls := tc.inv.changed(); len(calls) != 0 {
		t.Errorf("looking at two real sites made the calls %v", calls)
	}

	// GPUs lists the site's own servers alone.
	says(t, b.get(onRack+"/gpus").body, ">rack-a<", ">rack-b<")
	saysNot(t, b.get(onRack+"/gpus").body, ">hall-a<", ">hall-b<")
	says(t, b.get(onHall+"/gpus").body, ">hall-a<", ">hall-b<")
	saysNot(t, b.get(onHall+"/gpus").body, ">rack-a<", ">rack-b<")

	// Settings and Stop setting limits name the site.
	says(t, b.get(onHall+"/settings").body, "data-settings-of", "Expo hall's settings.")
	says(t, b.get(onHall+"/settings").body, "wattplane-ctl --site "+strconv.FormatInt(hall, 10)+"</span>")
	saysNot(t, b.get("/settings").body, "data-settings-of", "--site")

	// Add GPU servers: the site's own command with its own token, and
	// its own servers below it.
	token := func(body string) string {
		t.Helper()
		i := strings.Index(body, "site.token=")
		if i < 0 {
			t.Fatalf("no token in the command")
		}
		rest := body[i+len("site.token="):]
		return rest[:strings.IndexAny(rest, " <\\\n&")]
	}
	addRack, addHall := b.get(onRack+"/gpus/add").body, b.get(onHall+"/gpus/add").body
	says(t, addHall, "Add GPU servers to Expo hall", "data-token-of", "This token is Expo hall&#39;s.</span> A server that sends it joins Expo hall and no other site. It starts in Recommend only.",
		"hall-a", `href="`+onHall+`/gpus/add?cluster=shared"`)
	saysNot(t, addHall, "rack-a", "Lab rack&#39;s")
	if token(addRack) == token(addHall) || token(addRack) == token(b.get("/gpus/add").body) {
		t.Error("two sites show one token for GPU servers")
	}
	shared := b.get(onHall + "/gpus/add?cluster=shared").body
	says(t, shared, "kubectl label node &lt;server&gt; &lt;server&gt; wattplane-site=expo-hall", "helm install wattplane-agent-expo-hall ", "--set nodeSelector.wattplane-site=expo-hall")

	// The cap token is the site's own too, and hidden until "Show".
	capToken := func(body string) string {
		t.Helper()
		i := strings.Index(body, `<span id="cap-token" hidden>`)
		if i < 0 {
			t.Fatal("no cap token on the Site page")
		}
		rest := body[i+len(`<span id="cap-token" hidden>`):]
		return rest[:strings.Index(rest, "<")]
	}
	siteRack, siteHall := b.get(onRack+"/site").body, b.get(onHall+"/site").body
	says(t, siteHall, `data-cap="none"`, ">External cap<", ">None in force<", "data-cap-token", "data-cap-show", ">Copy<",
		"WATTPLANE_BUDGET_TOKEN=&lt;cap token&gt; \\", "wattplane-ctl budget set 20kW --for 30m --source ems",
		"Removes Expo hall and its history. Its GPU servers must then be added to another site.", `name="time_zone"`)
	if a, c := capToken(siteRack), capToken(siteHall); a == c || a == "" || a == token(addRack) {
		t.Errorf("the cap tokens of two sites: %q and %q, want two of their own", a, c)
	}
	if strings.Count(siteHall, capToken(siteHall)) != 1 {
		t.Error("the cap token is on the page outside its hidden part")
	}
}

// Set limits on one real site leaves another in Recommend only.
func TestSetLimitsIsForOneRealSite(t *testing.T) {
	tc, b, rack, hall := twoRealSites(t)
	onRack, onHall := pageOf(rack, ""), pageOf(hall, "")

	page := b.get(onHall + "/gpus/set-limits")
	says(t, page.body, "Set limits on Expo hall&#39;s 4 GPUs", "It never stops or moves your work, and no other site changes.",
		">Site<", "Expo hall, Temporary venue", "hall-a, hall-b", "Every GPU of Expo hall falls to ")
	tc.inv.changed()
	a := b.post(onHall+"/gpus/set-limits", url.Values{"token": {b.token(page)}})
	if a.status != http.StatusSeeOther || a.location != onHall+"/gpus" {
		t.Fatalf("Set limits = %d to %q", a.status, a.location)
	}
	if calls := strings.Join(tc.inv.changed(), " "); calls != "UpdateSettings="+strconv.FormatInt(hall, 10) {
		t.Errorf("Set limits made the calls %q, want one for the site alone", calls)
	}
	if got := tc.settingsOf(hall); !strings.Contains(got, _keyLimitMode+"="+_limitAutonomous) {
		t.Errorf("Expo hall stores %q, want limits set", got)
	}
	if got := tc.limitMode(); got != "" {
		t.Errorf("Lab rack stores the limit mode %q, want none", got)
	}
	// The agents of the one site take the mode.
	tc.inv.mu.Lock()
	for _, n := range tc.inv.farLocked(hall).nodes {
		n.Info.LimitMode = inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS
	}
	tc.inv.mu.Unlock()
	tc.srv.forgetRealSites()
	sites := b.get("/sites").body
	hallAt, rackAt := strings.Index(sites, ">Expo hall<"), strings.Index(sites, ">Lab rack<")
	card := func(at int) string { return sites[at:min(len(sites), at+6000)] }
	if !strings.Contains(card(hallAt)[:strings.Index(card(hallAt), "data-state-text")], "Setting limits") {
		t.Error("Expo hall's card does not say Setting limits")
	}
	if !strings.Contains(card(rackAt)[:strings.Index(card(rackAt), "data-state-text")], "Recommend only") {
		t.Error("Lab rack's card does not say Recommend only")
	}

	// Stop setting limits names the site, and a replay does not hold it.
	stop := b.get(onHall + "/gpus/stop-limits")
	says(t, stop.body, "Stop setting limits on Expo hall&#39;s GPUs")
	says(t, b.get(onRack+"/gpus/stop-limits").body, "Stop setting limits on Lab rack&#39;s GPUs")

	// The site is not deleted while its limits are set; the other is.
	if a := b.post(onHall+"/site/delete", url.Values{"token": {b.token(page)}}); a.status != http.StatusConflict {
		t.Errorf("delete a site whose limits are set = %d, want 409", a.status)
	}
	if a := b.post(onRack+"/site/delete", url.Values{"token": {b.token(page)}}); a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Errorf("delete the other site = %d to %q, want 303 to /sites", a.status, a.location)
	}
	sites = b.get("/sites").body
	says(t, sites, ">Expo hall<", "Setting limits")
	saysNot(t, sites, ">Lab rack<")
}

// A cap sent with one site's cap token shows on that site's Live and
// Site pages only.
func TestACapShowsOnItsOwnSiteAlone(t *testing.T) {
	tc, b, rack, hall := twoRealSites(t)
	onRack, onHall := pageOf(rack, ""), pageOf(hall, "")
	now := tc.clock.Now()
	tc.inv.mu.Lock()
	tc.inv.farLocked(hall).budgets = []*inventoryv1.OutsideBudget{{
		BudgetMw: 6_000_000, Source: "ems-hall",
		ReceivedAt: timestamppb.New(now.Add(-10 * time.Minute)), ValidUntil: timestamppb.New(now.Add(time.Hour)),
	}}
	tc.inv.mu.Unlock()
	zone, err := time.LoadLocation(tc.zone)
	if err != nil {
		t.Fatal(err)
	}
	until := now.Add(time.Hour).In(zone).Format("15:04")

	live := b.get(onHall + "/live").body
	says(t, live, "data-capped", ">External cap<", ">6 kW<", "Until "+until+", from ems-hall", "External cap 6 kW")
	site := b.get(onHall + "/site").body
	says(t, site, `data-cap="in-force"`, ">In force<", ">6 kW<", until, "ems-hall, at ")
	saysNot(t, site, "None in force")

	saysNot(t, b.get(onRack+"/live").body, "data-capped", "External cap")
	says(t, b.get(onRack+"/site").body, `data-cap="none"`, ">None in force<")
	saysNot(t, b.get(onRack+"/site").body, "ems-hall")
}

// Until a new site's loop answers, its pages say "Starting" where they
// would say that the controller does not answer.
func TestANewSiteIsStartingUntilItsLoopAnswers(t *testing.T) {
	tc, b, _, hall := twoRealSites(t)
	onHall := pageOf(hall, "")
	id := strconv.FormatInt(hall, 10)
	tc.mu.Lock()
	tc.noLoop = map[string]bool{id: true}
	tc.mu.Unlock()

	says(t, b.get("/sites").body, `data-state="starting"`, ">Starting<")
	live := b.get(onHall + "/live").body
	says(t, live, "Starting")
	saysNot(t, live, "The site controller is not responding.", "Controller not responding")

	// Its loop answers: the site is live. When the controller then
	// stops, the pages say so.
	tc.mu.Lock()
	tc.noLoop = nil
	tc.mu.Unlock()
	tc.srv.forgetRealSites()
	says(t, b.get("/sites").body, `data-state="live"`)
	saysNot(t, b.get(onHall+"/live").body, ">Starting<")
	tc.mu.Lock()
	tc.controllerUp = false
	tc.mu.Unlock()
	says(t, b.get(onHall+"/live").body, "The site controller is not responding.")
}
