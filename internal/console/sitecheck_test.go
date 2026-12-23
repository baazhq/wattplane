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

// lookOf is the look of the line under a form's fields, as the page
// draws it: "plain", "warn" or "error", and which of its three marks is
// shown.
func lookOf(t *testing.T, body string) (look, mark string) {
	t.Helper()
	i := strings.Index(body, "data-site-check")
	if i < 0 {
		t.Fatal("the page has no line under the fields")
	}
	line := body[i:]
	line = line[:strings.Index(line, "</div>")]
	look = textBetween(line, `data-look="`, `"`)
	for _, part := range strings.Split(line, "<svg ")[1:] {
		if !strings.Contains(part[:strings.Index(part, ">")], "display: none") {
			mark += textBetween(part, `data-site-check-mark="`, `"`)
		}
	}
	return look, mark
}

func textBetween(s, from, to string) string {
	i := strings.Index(s, from)
	if i < 0 {
		return ""
	}
	s = s[i+len(from):]
	if j := strings.Index(s, to); j >= 0 {
		return s[:j]
	}
	return s
}

// The site form checks its numbers against each other and against the
// GPUs: 4 GPUs of 120 to 400 W on two servers of 200 W, which draw 0.9 kW
// at their lowest and 2 kW at full power. Each row of the rules, with the
// line's look, on New site.
func TestNewSiteChecksItsNumbers(t *testing.T) {
	const errorColours = "background: var(--bad-tint); color: var(--bad)"
	for _, c := range []struct {
		name   string
		fields url.Values
		// status is what "Create site" answers, text the line under the
		// fields or under a field, and look the line's look.
		status     int
		text, look string
	}{
		{"a charger peak above the grid connection", url.Values{"place": {_placeShared}, "limit": {"3"}, "peak_kw": {"3.5"}},
			http.StatusBadRequest, "Charger peak cannot be above the grid connection.", ""},
		{"a grid connection below the lowest", url.Values{"place": {_placeShared}, "limit": {"0.6"}, "peak_kw": {"0.2"}},
			http.StatusBadRequest, "The grid connection gives only 0.6 kW. The GPUs need 0.9 kW at their lowest.", "error"},
		{"a rack below the lowest", url.Values{"place": {_placeRack}, "rack_kw": {"0.5"}},
			http.StatusBadRequest, "The rack gives only 0.5 kW. The GPUs need 0.9 kW at their lowest.", "error"},
		{"a breaker below the lowest", url.Values{"place": {_placeRoom}, "amps": {"4"}, "volts": {"230"}, "share": {"80"}, "supply": {_supplySingle}},
			http.StatusBadRequest, "The breaker gives only 0.7 kW. The GPUs need 0.9 kW at their lowest.", "error"},
		{"an inverter below the lowest", url.Values{"place": {_placeSolar}, "pv": {"10"}, "inverter": {"0.8"}, "battery": {"32"}, "reserve": {"10"}},
			http.StatusBadRequest, "The inverter gives only 0.8 kW. The GPUs need 0.9 kW at their lowest.", "error"},
		{"less left at charger peak than the lowest", url.Values{"place": {_placeShared}, "limit": {"3"}, "peak_kw": {"2.5"}},
			http.StatusSeeOther, "At charger peak only 0.5 kW is left. The GPUs need 0.9 kW at their lowest, so the site goes over in those hours.", "warn"},
		{"a connection that never holds", url.Values{"place": {_placeShared}, "limit": {"5"}, "peak_kw": {"1"}},
			http.StatusSeeOther, "Your GPUs draw at most 2 kW, so this connection never holds them back.", "warn"},
		{"a field of 1,000 kW or more", url.Values{"place": {_placeRack}, "rack_kw": {"5000"}},
			http.StatusSeeOther, "That is 5 MW. These fields are in kW.", "warn"},
		{"a rack between", url.Values{"place": {_placeRack}, "rack_kw": {"1.5"}},
			http.StatusSeeOther, "4 GPUs and their servers draw 0.9 to 2 kW. The rack gives them 1.5 kW.", "plain"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc, b := newReplayConsole(t)
			page := b.get("/sites/new")
			form := url.Values{"token": {b.token(page)}, "name": {"North yard"}}
			for key, values := range c.fields {
				form[key] = values
			}
			before := len(tc.inv.siteList())
			got := b.post("/sites/new", form)
			if got.status != c.status {
				t.Fatalf("Create site = %d, want %d: %s", got.status, c.status, got.body)
			}
			stored := len(tc.inv.siteList()) - before
			if c.status == http.StatusSeeOther {
				if stored != 1 {
					t.Fatalf("%d sites were stored, want one", stored)
				}
				// The Site page of the site just made draws the same line.
				got = b.get("/site")
			} else if stored != 0 {
				t.Fatalf("%d sites were stored by a refused form, want none", stored)
			}
			says(t, got.body, c.text)
			if c.status == http.StatusBadRequest {
				// The form is drawn again with its fields as they were sent.
				for key, values := range c.fields {
					if key == "place" || key == "supply" {
						continue
					}
					says(t, got.body, `name="`+key+`" type="text" inputmode="decimal" value="`+values[0]+`"`)
				}
			}
			if c.look == "" {
				// The line is under "Charger peak", as a field's error.
				says(t, got.body, `id="peak-error"`)
				return
			}
			look, mark := lookOf(t, got.body)
			if look != c.look || mark != c.look {
				t.Errorf("the line's look is %q with the mark %q, want %q with its own mark", look, mark, c.look)
			}
			if has := strings.Contains(got.body[strings.Index(got.body, "data-site-check"):][:900], errorColours); has != (c.look == "error") {
				t.Errorf("the line has the colours of a field's error: %v, want %v", has, c.look == "error")
			}
		})
	}
}

// The Site page follows the same rules when its numbers are saved, and a
// site stored before them is left alone until someone saves it.
func TestTheSitePageChecksItsNumbers(t *testing.T) {
	tc, b := newReplayConsole(t)
	// A site stored with a connection below the lowest, as before the
	// rules: its pages open, and its Site page says so.
	tc.gridSite("600")
	tc.inv.mu.Lock()
	tc.inv.stored[_keySitePlace], tc.inv.stored[_keySitePeak] = _placeShared, "200"
	tc.inv.mu.Unlock()
	page := b.get("/site")
	if page.status != http.StatusOK {
		t.Fatalf("GET /site = %d, want 200", page.status)
	}
	says(t, page.body, "The grid connection gives only 0.6 kW. The GPUs need 0.9 kW at their lowest.")
	if look, mark := lookOf(t, page.body); look != "error" || mark != "error" {
		t.Errorf("the line's look is %q with the mark %q, want an error", look, mark)
	}
	if got := b.get("/replay"); got.status != http.StatusOK {
		t.Errorf("GET /replay of a site stored before the rules = %d, want 200", got.status)
	}

	save := func(limit, peak string) answer {
		t.Helper()
		return b.post("/site", url.Values{"token": {b.token(b.get("/site"))}, "name": {"North yard"}, "limit": {limit}, "peak_kw": {peak}})
	}
	stored := func() string { return tc.inv.storedSettings() }
	was := stored()
	// Saved as it is, it is refused, and nothing is stored.
	got := save("0.6", "0.2")
	if got.status != http.StatusBadRequest {
		t.Fatalf("Save with a connection below the lowest = %d, want 400", got.status)
	}
	says(t, got.body, "The grid connection gives only 0.6 kW. The GPUs need 0.9 kW at their lowest.", `name="limit" type="text" inputmode="decimal" value="0.6"`)
	if look, mark := lookOf(t, got.body); look != "error" || mark != "error" {
		t.Errorf("the refused form's line has the look %q with the mark %q, want an error", look, mark)
	}
	// A charger peak above the connection: refused under the field.
	got = save("3", "3.5")
	if got.status != http.StatusBadRequest {
		t.Fatalf("Save with a charger peak above the connection = %d, want 400", got.status)
	}
	says(t, got.body, `id="peak-error"`, "Charger peak cannot be above the grid connection.")
	if now := stored(); now != was {
		t.Errorf("the refused forms stored %q, want what was stored: %q", now, was)
	}
	// Less left at charger peak than the lowest: stored, with a warning.
	if got = save("3", "2.5"); got.status != http.StatusSeeOther {
		t.Fatalf("Save with little left at charger peak = %d, want 303: %s", got.status, got.body)
	}
	page = b.get("/site")
	says(t, page.body, "At charger peak only 0.5 kW is left. The GPUs need 0.9 kW at their lowest, so the site goes over in those hours.")
	if look, mark := lookOf(t, page.body); look != "warn" || mark != "warn" {
		t.Errorf("the line's look is %q with the mark %q, want a warning", look, mark)
	}
	// Numbers that fit: stored, and the Site page keeps its line to itself.
	if got = save("3", "1.5"); got.status != http.StatusSeeOther {
		t.Fatalf("Save with numbers that fit = %d, want 303: %s", got.status, got.body)
	}
	if !strings.Contains(stored(), "site.connection_limit=3000") {
		t.Errorf("stored %q, want the 3 kW connection", stored())
	}
}

// With no GPU server known, only a charger peak above the grid
// connection can be refused.
func TestTheSiteFormWithNoGPUServer(t *testing.T) {
	tc := newTestConsole(t)
	tc.nodes.set(nil, nil)
	b := tc.browser()
	b.signIn(_testEmail, _testPassword)
	post := func(fields url.Values) answer {
		t.Helper()
		form := url.Values{"token": {b.token(b.get("/sites/new"))}, "name": {"North yard"}}
		for key, values := range fields {
			form[key] = values
		}
		return b.post("/sites/new", form)
	}
	got := post(url.Values{"place": {_placeShared}, "limit": {"3"}, "peak_kw": {"3.5"}})
	if got.status != http.StatusBadRequest {
		t.Fatalf("a charger peak above the grid connection = %d, want 400", got.status)
	}
	says(t, got.body, "Charger peak cannot be above the grid connection.")
	if got = post(url.Values{"place": {_placeRack}, "rack_kw": {"0.1"}}); got.status != http.StatusSeeOther {
		t.Fatalf("a small rack with no GPU server known = %d, want 303: %s", got.status, got.body)
	}
}

// siteList is the sites the fake inventory keeps.
func (f *fakeInventory) siteList() []*inventoryv1.Site {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*inventoryv1.Site(nil), f.sites...)
}
