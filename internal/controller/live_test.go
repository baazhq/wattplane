// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/site"
)

// countingSupply is a simulator's reader that counts its reads.
type countingSupply struct {
	fakeSupply
	reads int
}

func (c *countingSupply) ReadAll(ctx context.Context) (site.Supply, error) {
	c.reads++
	return c.fakeSupply.ReadAll(ctx)
}

// liveRun is the test site with a controller whose config names a
// simulator, as every controller's does.
type liveRun struct {
	*testSite
	t   *testing.T
	sup *countingSupply
	srv *Server
}

func newLiveRun(t *testing.T) *liveRun {
	t.Helper()
	s := newTestSite(t)
	s.set(t, "controller.raise_cooldown", "0s")
	r := &liveRun{testSite: s, t: t, sup: &countingSupply{fakeSupply: fakeSupply{sup: site.Supply{AvailableNowMW: 3_000_000}}}}
	r.srv = s.controller(r.sup, Config{
		StaleAfter:      15 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000},
	})
	return r
}

// makeSite makes a site that follows source. A simulated site is opened.
// A real site has GPU servers and settings of its own, so the test's two
// servers move to it as servers do: once the simulated side has not heard
// from them for inventory.node_stale_after, they register with the real
// site. The test's calls are the real site's from then on, and the site
// gets the setting newLiveRun stores.
func (r *liveRun) makeSite(source string) int64 {
	r.t.Helper()
	resp, err := r.sites.CreateSite(context.Background(), &inventoryv1.CreateSiteRequest{Source: source})
	if err != nil {
		r.t.Fatalf("make a %q site: %v", source, err)
	}
	id := resp.GetSite().GetId()
	if source == "live" {
		r.real.Store(id)
		r.set(r.t, "controller.raise_cooldown", "0s")
		r.clock.Advance(6 * time.Second)
		r.registerNode(r.t, "node-a", "GPU-A", 4, 150_000)
		r.registerNode(r.t, "node-b", "GPU-B", 2, 300_000)
	}
	return id
}

// tick runs one control tick and returns the newest reading: its own,
// but for a tick that learns of another source, which stores none.
func (r *liveRun) tick() *inventoryv1.SupplyReading {
	r.t.Helper()
	r.clock.Advance(3 * time.Second)
	r.report(r.t, "node-a", 600_000)
	r.report(r.t, "node-b", 600_000)
	step(r.t, r.srv)
	if all := r.readings(r.t); len(all) > 0 {
		return all[0]
	}
	return &inventoryv1.SupplyReading{}
}

// status is the controller's GET /status.
func (r *liveRun) status() map[string]any {
	r.t.Helper()
	rec := httptest.NewRecorder()
	r.srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	var out map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *liveRun) wantSource(when, want string) {
	r.t.Helper()
	if got := r.status()["source"]; got != want {
		r.t.Errorf("%s: /status source = %v, want %s", when, got, want)
	}
}

// The test fleet draws 4,000 W at its fullest: 400 W of base power and six
// GPUs at 600 W. A rack of 3,000 W leaves 2,600 W for the GPUs.
func TestControllerFollowsAFixedLimitOnARealSite(t *testing.T) {
	r := newLiveRun(t)

	// A site with no site.source, and one that says simulation, read the
	// simulator, as before.
	reading := r.tick()
	if r.sup.reads != 1 || reading.GetAvailableNowMw() != 3_000_000 || reading.OtherLoadMw != nil {
		t.Fatalf("with no site: %d reads of the simulator, reading %v", r.sup.reads, reading)
	}
	r.wantSource("with no site", "simulator")
	r.wantLimits(t, "with no site", 412_000, 475_000)
	r.makeSite("simulation")
	r.set(t, "site.place", "rack", "site.connection_limit", "5000")
	r.tick()
	reading = r.tick()
	if r.sup.reads != 3 || reading.GetAvailableNowMw() != 3_000_000 || reading.OtherLoadMw != nil {
		t.Fatalf("on a simulated rack: %d reads of the simulator, reading %v", r.sup.reads, reading)
	}
	r.wantSource("on a simulated rack", "simulator")
	r.wantLimits(t, "on a simulated rack", 412_000, 475_000)

	// A real rack: the change takes effect one tick later, and from then
	// on nothing is read. The reading is a meter's with no other load,
	// under the stored rack power.
	if _, err := r.sites.DeleteSite(context.Background(), &inventoryv1.DeleteSiteRequest{}); err != nil {
		t.Fatal(err)
	}
	r.makeSite("live")
	r.set(t, "site.place", "rack", "site.connection_limit", "5000")
	r.tick()
	before := r.sup.reads
	reading = r.tick()
	if r.sup.reads != before {
		t.Errorf("on a real rack the simulator was read %d times, want none", r.sup.reads-before)
	}
	wantMeter(t, "on a real rack", reading, 0, 5_000_000, 5_000_000)
	wantReading(t, "on a real rack", reading, 5_000_000, "supply", nil)
	// The GPUs came to the real site with no wanted limit, and 5,000 W
	// leaves each at the 600 W it enforces: nothing is to be changed.
	if got := r.wanted(t); len(got) != 0 {
		t.Errorf("on a real rack with room for every GPU: wanted limits %v, want none", got)
	}
	r.wantSource("on a real rack", "fixed")
	if b, ok := r.status()["supply"].(map[string]any); !ok || b["available_now_mw"] != float64(5_000_000) || b["meter"] != true {
		t.Errorf("/status supply on a real rack = %v", r.status()["supply"])
	}

	// A changed rack power is used from the next reading.
	r.set(t, "site.connection_limit", "3000")
	reading = r.tick()
	wantMeter(t, "under 3,000 W", reading, 0, 3_000_000, 3_000_000)
	r.wantLimits(t, "under 3,000 W", 412_000, 475_000)

	// A room and a venue are fixed too.
	for _, place := range []string{"room", "venue"} {
		r.set(t, "site.place", place)
		r.tick()
		reading = r.tick()
		wantMeter(t, "on a real "+place, reading, 0, 3_000_000, 3_000_000)
		r.wantSource("on a real "+place, "fixed")
	}

	// With no limit stored every GPU goes to its safe limit, as on any
	// meter's reading.
	r.set(t, "site.connection_limit", "")
	reading = r.tick()
	wantMeter(t, "with no limit stored", reading, 0, 0, 0)
	if reading.GetBudgetRule() != "connection_limit_missing" {
		t.Errorf("with no limit stored: budget rule %q, want connection_limit_missing", reading.GetBudgetRule())
	}
	r.wantLimits(t, "with no limit stored", 150_000, 300_000)
	if r.sup.reads != before {
		t.Errorf("the simulator was read %d times on the real site, want none", r.sup.reads-before)
	}
}

func TestControllerFailsTheReadOfARealSiteItCannotRead(t *testing.T) {
	r := newLiveRun(t)
	r.makeSite("live")
	r.set(t, "site.place", "rack", "site.connection_limit", "3000")
	r.tick()
	r.tick()
	r.wantLimits(t, "on a real rack", 412_000, 475_000)
	reads := r.sup.reads

	cases := []struct{ place, word, source string }{
		{"solar_battery", "evcc_not_set", "evcc"},
		{"shared", "site_type_unknown", "none"},
		{"", "site_type_unknown", "none"},
	}
	for _, c := range cases {
		name := c.place
		if name == "" {
			name = "no place"
		}
		// Back to a good reading first.
		r.set(t, "site.place", "rack")
		r.tick()
		r.tick()
		r.wantLimits(t, name+", on a rack again", 412_000, 475_000)

		r.set(t, "site.place", c.place)
		r.tick()
		reading := r.tick()
		if !strings.HasPrefix(reading.GetError(), c.word+": ") {
			t.Errorf("%s: the reading's error = %q, want it to start with %q", name, reading.GetError(), c.word+": ")
		}
		r.wantSource(name, c.source)
		if got, _ := r.status()["last_read_error"].(string); !strings.HasPrefix(got, c.word+": ") {
			t.Errorf("%s: /status last_read_error = %q", name, got)
		}
		// The last good reading is the rack's: the plan does not go on
		// with it. With no reading of its own the site is stale at once.
		r.wantLimits(t, name+", with no reading of its own", 150_000, 300_000)
		for range 6 {
			reading = r.tick()
		}
		r.wantLimits(t, name+", stale", 150_000, 300_000)
		for _, d := range r.decisions(t) {
			if d.GetSupplyReadingId() == reading.GetId() && d.GetReason() != "supply_stale" {
				t.Errorf("%s, stale: decision reason %q, want supply_stale", name, d.GetReason())
			}
		}
	}
	if r.sup.reads != reads {
		t.Errorf("the simulator was read %d times on the real site, want none", r.sup.reads-reads)
	}
}

func TestAControllerStartedOnARealRackNeverReadsTheSimulator(t *testing.T) {
	r := newLiveRun(t)
	r.makeSite("live")
	r.set(t, "site.place", "rack", "site.connection_limit", "3000")

	// The controller starts again, as after a restart with the real rack
	// stored. Its first tick fetches the stored settings and nothing else.
	r.srv = r.unsettled(r.sup, Config{
		StaleAfter:      15 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000},
	})
	r.wantSource("before the first settings", "none")
	r.clock.Advance(3 * time.Second)
	r.report(t, "node-a", 600_000)
	r.report(t, "node-b", 600_000)
	step(t, r.srv)
	if n := len(r.readings(t)); n != 0 {
		t.Fatalf("%d readings stored before the first settings, want none", n)
	}
	if n := len(r.decisions(t)); n != 0 {
		t.Fatalf("%d decisions made before the first settings, want none", n)
	}
	if r.sup.reads != 0 {
		t.Fatalf("the simulator was read %d times before the first settings", r.sup.reads)
	}
	r.wantSource("after the first settings", "fixed")

	// From the second tick on the rack's power is followed.
	for range 3 {
		reading := r.tick()
		wantMeter(t, "on the real rack", reading, 0, 3_000_000, 3_000_000)
	}
	if r.sup.reads != 0 {
		t.Errorf("the simulator was read %d times on a real rack, want never", r.sup.reads)
	}
	// The plan is made from the rack's power: the full fleet draws more.
	if len(r.decisions(t)) == 0 {
		t.Error("no decision was made on the real rack")
	}
}

func TestASimulatedSiteStartsOneTickLater(t *testing.T) {
	r := newLiveRun(t)
	r.srv = r.unsettled(r.sup, Config{
		StaleAfter:      15 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000},
	})
	r.clock.Advance(3 * time.Second)
	step(t, r.srv)
	if n := len(r.readings(t)); n != 0 || r.sup.reads != 0 {
		t.Fatalf("the first tick stored %d readings and read the simulator %d times, want neither", n, r.sup.reads)
	}
	r.wantSource("after the first settings", "simulator")
	if reading := r.tick(); r.sup.reads != 1 || reading.GetAvailableNowMw() != 3_000_000 {
		t.Fatalf("the second tick: %d reads, reading %v", r.sup.reads, reading)
	}
}

// The controller has one loop. It follows the real site, the one made
// first when there are two, and names it in its calls; with no real site
// its calls are the simulated side's.
func TestControllerFollowsTheRealSiteMadeFirst(t *testing.T) {
	r := newLiveRun(t)
	ctx := context.Background()
	readings := func(site int64) int {
		t.Helper()
		resp, err := r.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{PageSize: 1000, SiteId: site})
		if err != nil {
			t.Fatal(err)
		}
		return len(resp.GetReadings())
	}
	running := func(site int64) string {
		t.Helper()
		resp, err := r.settings.ListSettings(ctx, &inventoryv1.ListSettingsRequest{SiteId: site})
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range resp.GetSettings() {
			if st.GetKey() == "controller.poll_interval" {
				return st.GetRunningValue()
			}
		}
		return ""
	}

	r.tick()
	if got := readings(0); got != 1 {
		t.Fatalf("with no real site the simulated side has %d readings, want 1", got)
	}
	first := r.makeSite("live")
	r.set(t, "site.place", "rack", "site.connection_limit", "5000")
	other, err := r.sites.CreateSite(ctx, &inventoryv1.CreateSiteRequest{Source: "live"})
	if err != nil {
		t.Fatalf("a second real site: %v", err)
	}
	second := other.GetSite().GetId()
	r.tick()
	r.tick()
	r.tick()
	if a, b, sim := readings(first), readings(second), readings(0); a != 2 || b != 0 || sim != 1 {
		t.Errorf("after three ticks: %d readings at the first real site, %d at the second, %d on the simulated side; want 2, 0 and 1", a, b, sim)
	}
	r.wantSource("with two real sites", "fixed")
	if running(first) == "" || running(second) != "" {
		t.Errorf("the controller's running values: %q at the first real site, %q at the second; want them at the first alone", running(first), running(second))
	}

	// The first is deleted: the loop turns to the second, which has no
	// kind of place yet, and tells it what it runs with.
	if _, err := r.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: first}); err != nil {
		t.Fatal(err)
	}
	r.real.Store(second)
	r.tick()
	r.tick()
	if got := readings(second); got == 0 {
		t.Error("after the first real site is deleted the second has no reading")
	}
	if running(second) == "" {
		t.Error("the second real site was not told what the controller runs with")
	}

	// With no real site left the loop is the simulated side's again.
	if _, err := r.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: second}); err != nil {
		t.Fatal(err)
	}
	r.real.Store(0)
	before := readings(0)
	r.tick()
	r.tick()
	if got := readings(0); got <= before {
		t.Errorf("with no real site left the simulated side has %d readings, as before", got)
	}
	r.wantSource("with no real site left", "simulator")
}
