// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// mainOf is a page without its side menu, which names WattPlane.
func mainOf(body string) string {
	_, main, _ := strings.Cut(body, "<main")
	return main
}

// fixedLine is the line under the field of "Fixed cap", empty with none.
func fixedLine(body string) string {
	_, rest, ok := strings.Cut(body, "data-fixed-range")
	if !ok {
		return ""
	}
	_, rest, _ = strings.Cut(rest, ">")
	line, _, _ := strings.Cut(rest, "</span>")
	return line
}

// fixedSwitch is the switch "Fixed cap" as the page writes it, and
// fixedField its field.
func fixedSwitch(t *testing.T, body string) (sw, field string) {
	t.Helper()
	_, rest, ok := strings.Cut(body, `name="fixed" value="on"`)
	if !ok {
		t.Fatal("the page has no switch \"Fixed cap\"")
	}
	sw, _, _ = strings.Cut(rest, ">")
	_, rest, ok = strings.Cut(body, `name="fixed_w"`)
	if !ok {
		t.Fatal("the page has no field for the fixed cap's watts")
	}
	field, _, _ = strings.Cut(rest, ">")
	return sw, field
}

// The option as the page opens on each type of site: off, with full power
// in the field, and under it the range every GPU accepts and the watts
// that fit under the site's limit. The test fleet is 4 GPUs of 120 to 400
// W on servers that draw 400 W.
func TestReplayPageHasTheFixedCapSwitch(t *testing.T) {
	tc, b := newReplayConsole(t)
	opens := func(want string) string {
		t.Helper()
		page := b.get("/replay")
		sw, field := fixedSwitch(t, page.body)
		if strings.Contains(sw, "checked") || strings.Contains(sw, "disabled") {
			t.Errorf("the switch opens as %q, want off and usable", sw)
		}
		if !strings.Contains(field, `value="400"`) {
			t.Errorf("the field opens as %q, want full power, 400", field)
		}
		says(t, page.body, ">Fixed cap<", "Holds every GPU at one limit for the whole replay.")
		if got := fixedLine(page.body); got != want {
			t.Errorf("the line is %q, want %q", got, want)
		}
		// After "External cap", the third switch.
		if strings.Index(page.body, `name="budget"`) > strings.Index(page.body, `name="fixed"`) {
			t.Error("\"Fixed cap\" comes before \"External cap\"")
		}
		return page.body
	}

	// A solar site has no limit to fit under.
	opens("These GPUs accept 120 to 400 W.")

	// An EV charging site: (5,000 − 3,500 − 400) / 4 = 275.
	tc.gridSite("5000")
	tc.inv.mu.Lock()
	tc.inv.stored[_keySitePeak] = "3500"
	tc.inv.mu.Unlock()
	opens("These GPUs accept 120 to 400 W. 275 W fits under the grid connection at charger peak.")
	// Above the range, the top of the range; below it, none.
	tc.gridSite("9000")
	opens("These GPUs accept 120 to 400 W. 400 W fits under the grid connection at charger peak.")
	tc.gridSite("4300")
	opens("These GPUs accept 120 to 400 W. No fixed cap fits under the grid connection at charger peak.")
	// No limit stored: only the range.
	tc.gridSite("")
	opens("These GPUs accept 120 to 400 W.")

	// A rack of 1.65 kW: (1,650 − 400) / 4 = 312, rounded down.
	tc.gridSite("1650")
	tc.setPlace(_placeRack)
	opens("These GPUs accept 120 to 400 W. 312 W fits under the rack&#39;s power.")
	tc.gridSite("800")
	opens("These GPUs accept 120 to 400 W. No fixed cap fits under the rack&#39;s power.")
	// A room and a venue: the breaker.
	tc.gridSite("1620")
	tc.setPlace(_placeRoom)
	opens("These GPUs accept 120 to 400 W. 305 W fits under the breaker.")
	tc.setPlace(_placeVenue)
	opens("These GPUs accept 120 to 400 W. 305 W fits under the breaker.")

	// GPUs of two ranges: from the highest of the lowest limits to the
	// lowest of the highest.
	nodes := replayNodes(400, 400)
	nodes[0].Gpus[0].Info.MinLimitMw, nodes[1].Gpus[1].Info.MaxLimitMw = 150_000, 350_000
	tc.nodes.set(nodes, nil)
	page := b.get("/replay")
	if _, field := fixedSwitch(t, page.body); !strings.Contains(field, `value="350"`) {
		t.Errorf("the field opens as %q, want the highest limit every GPU accepts, 350", field)
	}
	if got, want := fixedLine(page.body), "These GPUs accept 150 to 350 W. 305 W fits under the breaker."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}

	// No GPU server connected: the switch is disabled and its field has
	// no line under it.
	tc.nodes.set(nil, nil)
	page = b.get("/replay")
	sw, field := fixedSwitch(t, page.body)
	if !strings.Contains(sw, "disabled") || !strings.Contains(field, "disabled") {
		t.Errorf("with no server the switch is %q and the field %q, want both disabled", sw, field)
	}
	saysNot(t, page.body, "data-fixed-range", "These GPUs accept")
}

// fixedStart posts the Replay page's form with "Fixed cap" on.
func fixedStart(b *browser, day, watts string, more url.Values) answer {
	form := url.Values{"token": {b.token(b.get("/replay?day=" + url.QueryEscape(day) + "&speed=144"))}, "day": {day}, "speed": {"144"}, "fixed": {"on"}, "fixed_w": {watts}}
	for key, values := range more {
		form[key] = values
	}
	return b.post("/replay/start", form)
}

// What a start with a fixed cap refuses, each shown as the page shows any
// start problem: with Options open and the fields as they were sent.
func TestAFixedCapThatCannotBeHeldIsRefused(t *testing.T) {
	tc, b := newReplayConsole(t)
	refused := func(got answer, line, watts string) {
		t.Helper()
		if got.status != http.StatusUnprocessableEntity {
			t.Fatalf("the start = %d, want 422: %s", got.status, got.location)
		}
		says(t, got.body, `id="start-problem" role="alert"`, line, "data-options data-open")
		sw, field := fixedSwitch(t, got.body)
		if !strings.Contains(sw, "checked") || !strings.Contains(field, `value="`+watts+`"`) {
			t.Errorf("after the refusal the switch is %q and the field %q, want on with %q", sw, field, watts)
		}
		if tc.srv.live() != nil || len(tc.inv.runs) != 0 || tc.sim.get().starts != 0 {
			t.Fatal("a refused start kept a run or started the simulator")
		}
		if got := tc.inv.storedSettings(); strings.Contains(got, _keyHoldLimit) {
			t.Errorf("a refused start stored %q", got)
		}
	}
	const outside = "The fixed cap must be a number of watts from 120 to 400, the range every GPU here accepts."
	for _, watts := range []string{"", "lots", "119", "401", "200.5", "-200"} {
		refused(fixedStart(b, _testDay, watts, nil), outside, watts)
	}
	// With "External cap" on as well, whatever its fields hold.
	both := "A replay holds a fixed cap or follows an external cap, not both. Switch one off."
	refused(fixedStart(b, _testDay, "200", url.Values{"budget": {"on"}, "budget_from": {"09:00"}, "budget_to": {"12:00"}, "budget_w": {"2000"}}), both, "200")
	got := fixedStart(b, _testDay, "200", url.Values{"budget": {"on"}, "budget_from": {"late"}, "budget_to": {"12:00"}, "budget_w": {"2000"}})
	refused(got, both, "200")
	says(t, got.body, `name="budget" value="on" checked`)
	// The GPUs share no limit.
	nodes := replayNodes(400, 400)
	nodes[0].Gpus[0].Info.MinLimitMw, nodes[0].Gpus[0].Info.MaxLimitMw = 450_000, 600_000
	tc.nodes.set(nodes, nil)
	refused(fixedStart(b, _testDay, "400", nil), "These GPUs accept no limit in common, so one fixed cap cannot be held on all of them.", "400")
	saysNot(t, b.get("/replay").body, "data-fixed-range")
	tc.nodes.set(replayNodes(400, 400), nil)

	// A site on a grid connection with no limit stored, in the place's
	// own word for its limit.
	tc.gridSite("")
	refused(fixedStart(b, "", "200", nil), "No grid connection is stored, so there is nothing to measure a fixed cap against.", "200")
	tc.setPlace(_placeRack)
	refused(fixedStart(b, "", "200", nil), "No rack power is stored, so there is nothing to measure a fixed cap against.", "200")
	tc.setPlace(_placeRoom)
	refused(fixedStart(b, "", "200", nil), "No breaker is stored, so there is nothing to measure a fixed cap against.", "200")
	// On a grid connection the watts are checked too.
	tc.gridSite("3000")
	refused(fixedStart(b, "", "500", nil), outside, "500")
}

// A solar replay with a fixed cap: what it stores, what the running page
// and Results say, and that the hold is gone when it ends. The simulator
// is not asked for calculated caps.
func TestASolarReplayThatHoldsAFixedCap(t *testing.T) {
	tc, b := newReplayConsole(t)
	// Idle release is stored on, and the form asks for it too: a held
	// limit is one limit on every GPU, so the run stores it off.
	tc.inv.stored[_keyIdleRelease], tc.inv.stored[_keyBatteryUntil] = _on, "08:00"
	if got := fixedStart(b, _testDay, "200", url.Values{"idle_release": {"on"}}); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	during := tc.inv.storedSettings()
	for _, want := range []string{"controller.hold_limit=200", "controller.idle_release=off", "controller.battery_until=", "controller.idle_after=", "controller.ready_by="} {
		if !strings.Contains(during, want) {
			t.Errorf("stored during the run: %q, want %q in it", during, want)
		}
	}
	run := tc.inv.lastRun()
	if w, ok := fixedCap(run); !ok || w != 200 {
		t.Errorf("the run's fixed cap reads %v %v, want 200 W", w, ok)
	}
	if reclaimed(run) {
		t.Error("a fixed-cap run was kept as one that reclaims idle power")
	}

	// A console that restarts picks the run up, with its cap.
	tc.start()
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 1200, chargePct: 100, limitW: 200, rule: "held"})
	tc.step(tick{site: siteTime(t, 1, "19:00"), loadW: 1200, chargePct: 90, limitW: 200, rule: "held"})
	tc.step(tick{site: siteTime(t, 2, "07:00"), pvW: 600, loadW: 1200, chargePct: 40, limitW: 200, rule: "held"})
	tc.step(tick{site: siteTime(t, 2, "10:00"), pvW: 6000, loadW: 1200, chargePct: 60, limitW: 200, rule: "held"})
	b = tc.browser()
	b.signIn(_testEmail, _testPassword)
	running := b.get("/replay/run")
	says(t, running.body, "data-fixed", "Fixed cap: every GPU held at 200 W.", "Every GPU held at 200 W", "Replay started. Battery at 100%", "Sun down. On battery", "Sun up")
	saysNot(t, running.body, "lowered", "raised", "Back to full power", "for the night", "data-budget")
	if n := strings.Count(running.body, "Every GPU held at 200 W"); n != 1 {
		t.Errorf("Events names the hold %d times, want once", n)
	}

	tc.step(tick{site: siteTime(t, 2, "14:00"), pvW: 2100, loadW: 1200, chargePct: 100, limitW: 200, rule: "held"})
	if run := tc.inv.lastRun(); tc.srv.live() != nil || run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatalf("the replay ended %v", run.GetOutcome())
	}
	// The hold is gone, and what was stored before is back.
	if got, want := tc.inv.storedSettings(), "controller.battery_until=08:00 controller.idle_release=on"; got != want {
		t.Errorf("settings after the replay = %q, want %q", got, want)
	}

	res := b.get("/results")
	says(t, res.body, "No downtime", "data-run-fixed", ">Fixed cap 200 W<", "Fixed cap, 200 W per GPU",
		"data-no-compare", "This run held a fixed cap itself. Use Compare to set it beside another replay.")
	saysNot(t, mainOf(res.body), "data-ways", "three ways", "best fixed cap", "Best fixed cap", "WattPlane", "Fixed caps are calculated")
	// Results was read, and the simulator was never asked for a
	// calculated cap: not when the run ended, not by the page.
	tc.clock.Advance(2 * _compareEvery)
	b.get("/results")
	if holds := tc.sim.get().holds; len(holds) != 0 {
		t.Errorf("the simulator was asked for %d calculated caps, want none", len(holds))
	}
	if run := tc.inv.lastRun(); run.GetFullPower() != nil || run.GetBestFixed() != nil {
		t.Error("a fixed-cap run was kept with calculated caps")
	}
}

// The hold is gone after "Stop", and after a start that fails.
func TestAFixedCapIsGoneAfterStopAndAfterAStartThatFails(t *testing.T) {
	tc, b := newReplayConsole(t)
	if got := fixedStart(b, _testDay, "250", nil); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 1400, chargePct: 100, limitW: 250, rule: "held"})
	if got := tc.inv.storedSettings(); !strings.Contains(got, "controller.hold_limit=250") {
		t.Fatalf("stored during the run: %q, want the hold at 250 W", got)
	}
	if got := b.post("/replay/stop", url.Values{"token": {b.token(b.get("/replay/run"))}}); got.status != http.StatusSeeOther {
		t.Fatalf("Stop = %d", got.status)
	}
	if got := tc.inv.storedSettings(); got != "" {
		t.Errorf("settings after Stop = %q, want none", got)
	}

	// The simulator refuses the replay: the run fails, and the hold it
	// stored is put back to none.
	tc.sim.set(func(f *fakeSim) { f.refuseReplay = true })
	if got := fixedStart(b, _testDay, "250", nil); got.status != http.StatusBadGateway {
		t.Fatalf("a start the simulator refuses = %d, want 502", got.status)
	}
	if run := tc.inv.lastRun(); tc.srv.live() != nil || run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FAILED {
		t.Fatalf("the run ended %v", run.GetOutcome())
	}
	if w, ok := fixedCap(tc.inv.lastRun()); !ok || w != 250 {
		t.Errorf("the failed run's fixed cap reads %v %v, want 250 W", w, ok)
	}
	if got := tc.inv.storedSettings(); got != "" {
		t.Errorf("settings after a start that failed = %q, want none", got)
	}
	// A hold stored before the replay comes back as it was.
	tc.sim.set(func(f *fakeSim) { f.refuseReplay = false })
	tc.inv.mu.Lock()
	tc.inv.stored[_keyHoldLimit] = "180"
	tc.inv.mu.Unlock()
	tc.clock.Advance(time.Minute)
	if got := fixedStart(b, _testDay, "250", nil); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	if got := b.post("/replay/stop", url.Values{"token": {b.token(b.get("/replay/run"))}}); got.status != http.StatusSeeOther {
		t.Fatalf("Stop = %d", got.status)
	}
	if got := tc.inv.storedSettings(); got != "controller.hold_limit=180" {
		t.Errorf("settings after Stop = %q, want the hold stored before", got)
	}
}

// On a grid connection the run settles first, holding the GPUs at their
// lowest limit, and the run's settings then replace that hold with the
// fixed cap, after the simulator serves the meter.
func TestAGridReplaySettlesThenHoldsItsFixedCap(t *testing.T) {
	tc, b := garage(t)
	if page := b.get("/replay"); page.status != http.StatusOK {
		t.Fatalf("GET /replay = %d", page.status)
	}
	// Every GPU enforces 400 W, with the servers 2 kW, and the site is
	// made to wait for them: over the 1.8 kW connection.
	tc.inv.mu.Lock()
	tc.inv.stored[_keySiteLimit], tc.inv.stored[_keySitePeak] = "1800", "500"
	tc.inv.mu.Unlock()
	tc.srv.cfg.SettleFor = 20 * time.Millisecond
	if _, f := tc.siteAndFleet(t); f.BaseMW+f.GPULimitMW <= 1_800_000 {
		t.Fatalf("the test fleet is limited to %d mW, want it over the limit", f.BaseMW+f.GPULimitMW)
	}
	held := func() string {
		tc.inv.mu.Lock()
		defer tc.inv.mu.Unlock()
		return strings.Join(tc.inv.holds, ",")
	}
	if got := fixedStart(b, _testLoadDay, "225", nil); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	// The lowest limit, 120 W, while the GPUs settle, then the cap.
	if got := held(); got != "120,225" {
		t.Errorf("the holds stored were %q, want 120 and then 225", got)
	}
	if got := tc.inv.storedSettings(); !strings.Contains(got, _keyHoldLimit+"=225 ") || !strings.Contains(got, _keyIdleRelease+"=off") {
		t.Errorf("stored during the run: %q, want the hold at 225 W and idle release off", got)
	}
	if r := tc.sim.get().replay; r == nil || r.Kind != _kindGrid {
		t.Fatalf("the simulator's replay = %+v", r)
	}
	// What was stored before the settle comes back: no hold.
	if got := b.post("/replay/stop", url.Values{"token": {b.token(b.get("/replay/run"))}}); got.status != http.StatusSeeOther {
		t.Fatalf("Stop = %d", got.status)
	}
	if got := tc.inv.storedSettings(); strings.Contains(got, _keyHoldLimit) {
		t.Errorf("settings after Stop = %q, want no hold", got)
	}

	// A start that fails after the settle leaves no hold either.
	tc.sim.set(func(f *fakeSim) { f.refuseReplay = true })
	tc.clock.Advance(time.Minute)
	if got := fixedStart(b, _testLoadDay, "225", nil); got.status != http.StatusBadGateway {
		t.Fatalf("a start the simulator refuses = %d, want 502", got.status)
	}
	if got := tc.inv.storedSettings(); strings.Contains(got, _keyHoldLimit) {
		t.Errorf("settings after a start that failed = %q, want no hold", got)
	}
}

// siteAndFleet reads the open site and the fleet as a start does.
func (tc *testConsole) siteAndFleet(t *testing.T) (siteSettings, fleet) {
	t.Helper()
	settings, err := tc.srv.settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f, err := tc.srv.fleet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return siteOf(settings), f
}

// fixedGarageReplay replays the test charging day on the garage with a
// fixed cap, or following the site when watts is zero, and returns the
// run. The chargers draw 3.5 kW from 18:00 to 20:00 and 1 kW otherwise;
// overW is how far the site is over its 5 kW in those hours, for a wall
// time of over, zero for none.
func (tc *testConsole) fixedGarageReplay(b *browser, watts int64, over time.Duration) *inventoryv1.Run {
	tc.t.Helper()
	tc.clock.Advance(7 * time.Minute)
	limit, rule := int64(400), "supply"
	if watts > 0 {
		limit, rule = watts, "held"
		if got := fixedStart(b, _testLoadDay, fmt.Sprint(watts), nil); got.status != http.StatusSeeOther {
			tc.t.Fatalf("Start replay = %d: %s", got.status, got.body)
		}
	} else if got := b.post("/replay/start", url.Values{"token": {b.token(b.get("/replay"))}, "day": {_testLoadDay}, "speed": {"144"}}); got.status != http.StatusSeeOther {
		tc.t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	step := func(n int, hhmm string, otherW float64, flexW int64) {
		tc.step(tick{site: loadTime(n, hhmm), meter: true, otherW: otherW, ceilingW: 5000, limitW: flexW, rule: rule})
	}
	step(1, "00:00", 1000, limit)
	step(1, "18:00", 3500, limit)
	if over > 2*time.Second {
		tc.clock.Advance(over - 2*time.Second)
	}
	if watts > 0 {
		step(1, "20:00", 1000, limit)
	} else {
		// Following the site: the limits come down, and go up again.
		step(1, "18:01", 3500, 200)
		step(1, "20:00", 1000, 200)
		step(1, "20:01", 1000, 400)
	}
	step(2, "00:00", 1000, limit)
	run := tc.inv.lastRun()
	if tc.srv.live() != nil || run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		tc.t.Fatalf("the replay ended %v", run.GetOutcome())
	}
	return run
}

// Fixed-cap replays of an EV charging site: the running page, Results
// and Compare say that the replay held a fixed cap, and no sentence
// credits WattPlane with its limits.
func TestFixedCapReplaysOfAnEVChargingSite(t *testing.T) {
	tc, b := garage(t)
	followed := tc.fixedGarageReplay(b, 0, 0)
	res := b.get("/results")
	says(t, res.body, "Limit held", "The limits let the site draw more than its 5 kW grid connection once. WattPlane lowered them within 2 s.")
	saysNot(t, res.body, "data-run-fixed", "Fixed cap")

	// Full power: 400 W on 4 GPUs with the servers is 2 kW, and 5.5 kW
	// with the chargers at their peak. Over for 30 s on the wall clock.
	tc.clock.Advance(7 * time.Minute)
	if got := fixedStart(b, _testLoadDay, "400", nil); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	step := func(n int, hhmm string, otherW float64) {
		tc.step(tick{site: loadTime(n, hhmm), meter: true, otherW: otherW, ceilingW: 5000, limitW: 400, rule: "held"})
	}
	step(1, "00:00", 1000)
	step(1, "18:00", 3500)
	running := b.get("/replay/run")
	says(t, running.body, "data-fixed", "Fixed cap: every GPU held at 400 W.", "Every GPU held at 400 W", "Charger load rose to 3.5 kW")
	saysNot(t, running.body, "lowered", "raised", "back to full power", "Back to full power", "data-budget")
	tc.clock.Advance(28 * time.Second)
	step(1, "20:00", 1000)
	running = b.get("/replay/run")
	// The lines about the chargers and about overshoots stay.
	says(t, running.body, "Charger load fell to 1 kW", "Under the limit again after 30 s")
	saysNot(t, running.body, "GPUs back to full power")
	step(2, "00:00", 1000)
	full := tc.inv.lastRun()
	if tc.srv.live() != nil || full.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatalf("the replay ended %v", full.GetOutcome())
	}
	if got := tc.inv.storedSettings(); strings.Contains(got, _keyHoldLimit) {
		t.Errorf("settings after the replay = %q, want no hold", got)
	}
	res = b.get("/results")
	says(t, res.body, "Over the limit", "data-run-fixed", ">Fixed cap 400 W<", "The fixed cap let the site draw more than its 5 kW grid connection for 30 s in all.")
	saysNot(t, mainOf(res.body), "WattPlane", "data-no-compare")

	// Compare opens with it as Replay A and the replay that followed
	// the site as Replay B.
	cmp := b.get("/results/compare")
	if got, want := differsLine(t, cmp.body), "Same day, same site. Replay A held every GPU at 400 W. Replay B followed the site."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	says(t, cmp.body, "Typical weekday, 5 Mar 2019. Started "+full.GetStartedAt().AsTime().UTC().Format("2 Jan 15:04")+" UTC. Fixed cap 400 W.</option>")
	cardA, cardB := compareCards(t, cmp.body)
	says(t, cardA, ">Fixed cap 400 W<", "Over the limit")
	saysNot(t, cardA, "Idle kept", "Idle reclaimed")
	says(t, cardB, "Idle kept", "Limit held")
	saysNot(t, cardB, "Fixed cap")

	// A lower cap that goes over for a moment only: the same rules give
	// "Limit held", and the sentence does not credit WattPlane.
	tc.clock.Advance(7 * time.Minute)
	if got := fixedStart(b, _testLoadDay, "380", nil); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	tc.step(tick{site: loadTime(1, "00:00"), meter: true, otherW: 1000, ceilingW: 5000, limitW: 380, rule: "held"})
	tc.step(tick{site: loadTime(1, "18:00"), meter: true, otherW: 3500, ceilingW: 5000, limitW: 380, rule: "held"})
	tc.step(tick{site: loadTime(1, "18:01"), meter: true, otherW: 1000, ceilingW: 5000, limitW: 380, rule: "held"})
	tc.step(tick{site: loadTime(2, "00:00"), meter: true, otherW: 1000, ceilingW: 5000, limitW: 380, rule: "held"})
	res = b.get("/results")
	says(t, res.body, "Limit held", ">Fixed cap 380 W<", "The fixed cap let the site draw more than its 5 kW grid connection once, for 2 s at the longest.")
	saysNot(t, mainOf(res.body), "WattPlane")

	// Two fixed caps, then one against the replay that followed.
	cmp = b.get("/results/compare")
	if got, want := differsLine(t, cmp.body), "Same day, same site. Replay A held every GPU at 380 W. Replay B held every GPU at 400 W."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	cmp = b.get(fmt.Sprintf("/results/compare?a=%d&b=%d", followed.GetId(), full.GetId()))
	if got, want := differsLine(t, cmp.body), "Same day, same site. Replay B held every GPU at 400 W. Replay A followed the site."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	saysNot(t, cmp.body, "Not compared")
	// Two replays under one fixed cap have the same options.
	again := tc.fixedGarageReplay(b, 380, 0)
	cmp = b.get("/results/compare")
	if got, want := differsLine(t, cmp.body), "Same day, same site, same options."; got != want {
		t.Errorf("the line of run %d is %q, want %q", again.GetId(), got, want)
	}
}

// A fixed cap against a replay that reclaimed idle power: the sentence
// about the cap comes before the one about idle power.
func TestCompareNamesAFixedCapBeforeIdlePower(t *testing.T) {
	during := func(hold, idle string) []*inventoryv1.SettingChange {
		return []*inventoryv1.SettingChange{{Key: _keyHoldLimit, Value: hold}, {Key: _keyIdleRelease, Value: idle}}
	}
	a := &inventoryv1.Run{SettingsDuring: during("200", _off)}
	b := &inventoryv1.Run{SettingsDuring: during("", _on)}
	if got, want := likenessOf(a, b).line(a, b), "Same day, same site. Replay A held every GPU at 200 W. Replay B followed the site. Replay B reclaimed power from idle GPUs. Replay A did not."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	if got := fmt.Sprint(optionTags(a), optionTags(b)); got != "[Fixed cap 200 W] [Idle reclaimed]" {
		t.Errorf("the tags are %s", got)
	}
}
