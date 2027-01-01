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

func TestDeleteSiteLeadsBackToCreateYourSite(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.inv.mu.Lock()
	for key, value := range map[string]string{
		_keySiteName: "Yard", _keySitePVPeak: "8000", _keySiteRatedAC: "5000", _keySiteBattery: "20000", _keySiteReserve: "15",
		_keySitePlace: _placeSolar, "controller.hold_limit": "150",
	} {
		tc.inv.stored[key] = value
	}
	tc.inv.runs = []*inventoryv1.Run{{Id: 1, Outcome: inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED}}
	tc.inv.mu.Unlock()

	// A site that exists opens Settings in place of "Create your site",
	// and Settings leads to the page that deletes it.
	if a := b.get("/settings/delete"); a.status != http.StatusSeeOther || a.location != "/site/delete" {
		t.Fatalf("the old address of Delete site = %d to %q", a.status, a.location)
	}
	says(t, b.get("/site").body, "Delete site", `href="/site/delete"`)
	saysNot(t, b.get("/settings").body, "Delete site")

	page := b.get("/site/delete")
	if page.status != http.StatusOK {
		t.Fatalf("GET /site/delete = %d", page.status)
	}
	says(t, page.body, "Delete Yard?", "This cannot be undone.", "Every replay and its result",
		"Your GPU servers.", `action="/site/delete"`, "Delete site", "Cancel")
	saysNot(t, page.body, "data-delete-running")

	// A form without the session's token deletes nothing.
	if a := b.post("/site/delete", url.Values{"token": {"not-it"}}); a.status != http.StatusForbidden {
		t.Fatalf("delete without the token = %d, want 403", a.status)
	}
	if tc.inv.storedSettings() == "" {
		t.Fatal("a delete without the token removed the settings")
	}

	a := b.post("/site/delete", url.Values{"token": {b.token(page)}})
	if a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Fatalf("Delete site = %d to %q, want 303 to /sites", a.status, a.location)
	}
	tc.inv.mu.Lock()
	stored, runs := len(tc.inv.stored), len(tc.inv.runs)
	hold := tc.inv.stored["controller.hold_limit"]
	tc.inv.mu.Unlock()
	if stored != 1 || hold != "150" || runs != 0 {
		t.Errorf("after the delete: %d settings stored (hold limit %q) and %d runs, want only the hold limit and no run", stored, hold, runs)
	}

	// With no site left, Sites says so, the pages of a site lead to it,
	// and the servers are still there.
	if a := b.get("/sites"); a.status != http.StatusOK || !strings.Contains(a.body, "No site yet.") {
		t.Fatalf("GET /sites with no site = %d to %q, want the page with \"No site yet.\"", a.status, a.location)
	}
	for _, path := range []string{"/replay", "/results", "/gpus", "/site", "/site/delete"} {
		if a := b.get(path); a.status != http.StatusSeeOther || a.location != "/sites" {
			t.Errorf("GET %s with no site = %d to %q, want 303 to /sites", path, a.status, a.location)
		}
	}
	created := b.get("/sites/new")
	if created.status != http.StatusOK {
		t.Fatalf("GET /sites/new after the delete = %d", created.status)
	}
	says(t, created.body, "New site", ">Cancel<")
	saysNot(t, created.body, `value="Yard"`)
	a = b.post("/sites/new", siteValues(b.token(created), "Roof", "8", "5", "20", "15"))
	if a.status != http.StatusSeeOther || a.location != "/replay" {
		t.Fatalf("Create site after the delete = %d to %q", a.status, a.location)
	}
	says(t, b.get("/gpus").body, "Roof", "GPU 0")
}

func TestDeleteSiteWaitsForARunningReplay(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.inv.mu.Lock()
	tc.inv.stored[_keySiteName] = "Yard"
	tc.inv.mu.Unlock()
	if a := b.startReplay(_testDay, "144"); a.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d", a.status)
	}

	page := b.get("/site/delete")
	says(t, page.body, "data-delete-running", "A replay is running.", `href="/replay/run"`)
	saysNot(t, page.body, `action="/site/delete"`)
	a := b.post("/site/delete", url.Values{"token": {b.token(b.get("/settings"))}})
	if a.status != http.StatusConflict {
		t.Fatalf("delete while a replay runs = %d, want 409", a.status)
	}
	says(t, a.body, "A replay is running. Stop it, then delete the site.")
	tc.inv.mu.Lock()
	name, runs := tc.inv.stored[_keySiteName], len(tc.inv.runs)
	tc.inv.mu.Unlock()
	if name != "Yard" || runs != 1 {
		t.Errorf("a refused delete left name %q and %d runs", name, runs)
	}

	// Stopped, the site can go.
	if a := b.post("/replay/stop", url.Values{"token": {b.token(b.get("/settings"))}}); a.status != http.StatusSeeOther {
		t.Fatalf("Stop replay = %d", a.status)
	}
	a = b.post("/site/delete", url.Values{"token": {b.token(b.get("/settings"))}})
	if a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Fatalf("Delete site after the stop = %d to %q", a.status, a.location)
	}
}
