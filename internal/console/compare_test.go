// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// compareCards cuts the Compare page into Replay A's card and Replay B's.
func compareCards(t *testing.T, body string) (a, b string) {
	t.Helper()
	parts := strings.Split(body, `data-compare-run="`)
	if len(parts) != 3 || !strings.HasPrefix(parts[1], "Replay A") || !strings.HasPrefix(parts[2], "Replay B") {
		t.Fatalf("the page has %d cards, want Replay A and Replay B", len(parts)-1)
	}
	return parts[1], parts[2]
}

// _yLabel is one label of a plot's vertical scale: its place from the
// top, and its text.
var _yLabel = regexp.MustCompile(`top: ([0-9.]+)%; transform: translateY\(-50%\); white-space: nowrap">([^<]*)<`)

// scaleOf is a card's vertical scale as its first plot writes it.
func scaleOf(card string) string {
	plot, _, _ := strings.Cut(card, "data-plot")
	return fmt.Sprint(_yLabel.FindAllStringSubmatch(plot, -1))
}

// readingLists is how many times a run's rows were read so far.
func (tc *testConsole) readingLists() int {
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	return tc.inv.readingLists
}

// Two finished replays of an EV charging site, the second with idle
// GPUs reclaimed and a higher peak: the Compare page shows each one's
// figures and its graph, both graphs on one scale.
func TestCompareReplaysSideBySide(t *testing.T) {
	tc, _ := newReplayConsole(t)
	tc.inv.mu.Lock()
	tc.inv.sites = nil
	tc.inv.mu.Unlock()
	tc.seed = true
	tc.start()
	b := tc.browser()
	b.signIn(_testEmail, _testPassword)

	// Fewer than two finished runs: /results has no Compare link and
	// /results/compare shows the empty state.
	empty := b.get("/results/compare")
	if empty.status != 200 {
		t.Fatalf("GET /results/compare (empty) = %d", empty.status)
	}
	says(t, empty.body, "Compare replays", "Two finished replays needed")

	step := func(n int, hhmm string, otherW float64, flexW int64) {
		tc.step(tick{site: loadTime(n, hhmm), meter: true, otherW: otherW, ceilingW: 5000, firmW: 400, limitW: flexW, rule: "supply"})
	}

	// Run 1: idle release off.
	replay := b.get("/replay")
	if got := b.post("/replay/start", map[string][]string{
		"token": {b.token(replay)},
		"day":   {_testLoadDay},
		"speed": {"144"},
	}); got.status != 303 {
		t.Fatalf("Start replay 1 = %d: %s", got.status, got.body)
	}
	step(1, "00:00", 1000, 400)
	step(1, "18:00", 3500, 400)
	step(1, "18:01", 3500, 200)
	step(2, "00:00", 1000, 400)
	run1 := tc.inv.lastRun()
	if run1.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatalf("run 1 ended %v", run1.GetOutcome())
	}

	// Still only one finished run: /results must not show Compare yet.
	if res := b.get("/results"); strings.Contains(res.body, `href="/results/compare"`) {
		t.Fatalf("/results showed Compare with only 1 finished run")
	}

	// Run 2, some minutes later: idle release on, and the chargers draw
	// more in the evening. A row stored in the instant run 1 ended would
	// be read as a row of both runs.
	tc.clock.Advance(7 * time.Minute)
	replay = b.get("/replay")
	if got := b.post("/replay/start", map[string][]string{
		"token":        {b.token(replay)},
		"day":          {_testLoadDay},
		"speed":        {"144"},
		"idle_release": {"on"},
	}); got.status != 303 {
		t.Fatalf("Start replay 2 = %d: %s", got.status, got.body)
	}
	step(1, "00:00", 1000, 400)
	step(1, "18:00", 4500, 400)
	step(1, "18:01", 4500, 200)
	step(1, "18:02", 4500, 120)
	step(2, "00:00", 1000, 400)
	run2 := tc.inv.lastRun()
	if run2.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatalf("run 2 ended %v", run2.GetOutcome())
	}

	// /results now links to /results/compare.
	res := b.get("/results")
	says(t, res.body, `href="/results/compare"`, "Compare")
	lists := tc.readingLists()

	// /results/compare defaults to Replay A = latest (run2) and Replay B = the one before it (run1).
	cmp := b.get("/results/compare")
	if cmp.status != 200 {
		t.Fatalf("GET /results/compare = %d", cmp.status)
	}
	// The note is worked out from the two values shown: 36.0 less 35.1,
	// and 0.9 of 35.1 is 2.6%.
	says(t, cmp.body, "Compare replays", "Replay A vs Replay B", "<span>Replay A</span>", "<span>Replay B</span>",
		"GPU energy", "35.1 vs 36.0 kWh", "Replay B: 0.9 kWh more than Replay A (3%)",
		`data-compare-differs`, "Same day, same site. Replay A reclaimed power from idle GPUs. Replay B did not.",
		"Spare capacity used", "60% vs 56%", "Overshoots", "1 vs 1", "Longest 6 s vs 4 s", "Idle GPU-hours", "0 h vs 0 h")
	saysNot(t, cmp.body, "vs -", "Downtime", "Lowest battery", "data-compare-same", "Run A", "Run B", "·", "Not compared", "1.0 kWh more")
	// The last line, once under both cards: the two replays are of one
	// day.
	if n := strings.Count(cmp.body, "data-compare-foot"); n != 1 {
		t.Errorf("the page has %d last lines, want one under both cards", n)
	}
	_, foot, _ := strings.Cut(cmp.body, "data-compare-foot")
	says(t, foot, "Charger data: meter of apartment charging, a town, hourly, CC0. Recorded peak 21 kW, shown at 3.5 kW.",
		`href="`+_testSourceURL+`"`, ">Source ")
	saysNot(t, foot, "data-compare-run", "Fixed caps")
	cardA, cardB := compareCards(t, cmp.body)
	says(t, cardA, "Idle reclaimed", "10 min replay")
	saysNot(t, cardA, "Idle kept")
	says(t, cardB, "Idle kept", "10 min replay")
	saysNot(t, cardB, "Idle reclaimed")
	if n := strings.Count(cmp.body, "data-plot"); n != 2 {
		t.Fatalf("expected 2 side-by-side plots, got %d", n)
	}
	// Run 2 reached 6.1 kW and run 1 5.5 kW: both graphs are drawn up
	// to the higher of the two.
	if a, b := scaleOf(cardA), scaleOf(cardB); a != b || !strings.Contains(a, "6 kW") {
		t.Errorf("the two graphs are on different scales, or not up to 6 kW:\nReplay A %s\nReplay B %s", a, b)
	}
	// The lists tell the two replays apart: each names its start.
	started := func(run *inventoryv1.Run) string { return run.GetStartedAt().AsTime().UTC().Format(time.RFC3339) }
	if started(run1) == started(run2) {
		t.Fatalf("both runs started at %s", started(run1))
	}
	says(t, cmp.body, `data-started="`+started(run1)+`"`, `data-started="`+started(run2)+`"`,
		"Typical weekday, 5 Mar 2019. Started "+run2.GetStartedAt().AsTime().UTC().Format("2 Jan 15:04")+" UTC. Idle reclaimed.</option>",
		"Typical weekday, 5 Mar 2019. Started "+run1.GetStartedAt().AsTime().UTC().Format("2 Jan 15:04")+" UTC. Idle kept.</option>", "/static/compare.js")
	// Results read each run's rows when it showed it: this page read
	// neither again.
	if got := tc.readingLists() - lists; got != 0 {
		t.Errorf("the page read the rows of %d runs, want none: both are kept", got)
	}

	// Explicit selection ?a=run1&b=run2 swaps the sides, and reads no
	// run's rows again.
	lists = tc.readingLists()
	swapped := b.get(fmt.Sprintf("/results/compare?a=%d&b=%d", run1.GetId(), run2.GetId()))
	if swapped.status != 200 {
		t.Fatalf("GET /results/compare?a=...&b=... = %d", swapped.status)
	}
	cardA, cardB = compareCards(t, swapped.body)
	says(t, cardA, "Idle kept")
	says(t, cardB, "Idle reclaimed")
	// The sentence names first the replay that had the option.
	says(t, swapped.body, "Same day, same site. Replay B reclaimed power from idle GPUs. Replay A did not.",
		"Replay A: 0.9 kWh more than Replay B (3%)")
	if got := tc.readingLists() - lists; got != 0 {
		t.Errorf("changing the sides read the rows of %d runs, want none", got)
	}

	// One replay on both sides is not compared with itself.
	same := b.get(fmt.Sprintf("/results/compare?a=%d&b=%d", run1.GetId(), run1.GetId()))
	says(t, same.body, "data-compare-same", "Replay A and Replay B are the same replay. Choose another replay for one of them.", `<select name="a"`)
	saysNot(t, same.body, "data-compare-run", "data-plot", "GPU energy", "data-compare-differs", "data-compare-foot")
	// Naming one side only moves the other side off it.
	one := b.get(fmt.Sprintf("/results/compare?b=%d", run2.GetId()))
	saysNot(t, one.body, "data-compare-same")
	cardA, cardB = compareCards(t, one.body)
	says(t, cardA, "Idle kept")
	says(t, cardB, "Idle reclaimed")
}

// Two finished replays of a solar site: downtime and the battery in
// place of the grid connection's figures, and each card has the GPUs'
// power and the battery.
func TestCompareReplaysOfASolarSite(t *testing.T) {
	tc, b := newReplayConsole(t)
	for i, low := range []float64{30, 20} {
		if i > 0 {
			tc.clock.Advance(7 * time.Minute)
		}
		if got := b.startReplay(_testRun, "288"); got.status != http.StatusSeeOther {
			t.Fatalf("Start replay %d = %d", i+1, got.status)
		}
		tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
		tc.step(tick{site: siteTime(t, 2, "10:00"), pvW: 2100, loadW: 880, chargePct: low, limitW: 120, rule: "night_saving"})
		tc.step(tick{site: siteTime(t, 3, "14:00"), pvW: 2100, loadW: 2000, chargePct: 97, limitW: 400, rule: "supply"})
	}
	// Results showed neither run: the page reads the rows of both, once.
	lists := tc.readingLists()
	cmp := b.get("/results/compare")
	if cmp.status != 200 {
		t.Fatalf("GET /results/compare = %d", cmp.status)
	}
	if got := tc.readingLists() - lists; got != 2 {
		t.Errorf("the page read the rows of %d runs, want 2", got)
	}
	if again := b.get("/results/compare"); again.body != cmp.body {
		t.Error("the page read again is not the same page")
	}
	if got := tc.readingLists() - lists; got != 2 {
		t.Errorf("reading the page again read rows again: %d lists, want 2", got)
	}
	says(t, cmp.body, "GPU energy", "The same in both", "Downtime", "0 h vs 0 h", "Lowest battery", "20% vs 30%", "Idle GPU-hours",
		"Same day, same site, same options.")
	saysNot(t, cmp.body, "Spare capacity used", "Overshoots", "kWh more than", "Run A", "Run B", "·")
	// The last line is the one Results ends with, without the sentence
	// about calculated caps: the page shows none.
	if n := strings.Count(cmp.body, "data-compare-foot"); n != 1 {
		t.Errorf("the page has %d last lines, want one under both cards", n)
	}
	_, foot, _ := strings.Cut(cmp.body, "data-compare-foot")
	says(t, foot, "Solar data: ")
	saysNot(t, foot, "Fixed caps are calculated, not run.", "data-compare-run")
	cardA, cardB := compareCards(t, cmp.body)
	for _, card := range []string{cardA, cardB} {
		says(t, card, "No downtime", "5 min replay", ">GPU power<", ">Battery<")
		// No calculated cap is drawn on this page.
		saysNot(t, card, ">Solar<", "Best fixed cap", "best fixed cap")
		if n := strings.Count(card, "data-plot"); n != 2 {
			t.Errorf("a card has %d graphs, want the GPUs' power and the battery", n)
		}
	}
	if a, b := scaleOf(cardA), scaleOf(cardB); a != b {
		t.Errorf("the two GPU power graphs are on different scales:\nReplay A %s\nReplay B %s", a, b)
	}
}

// garage is a console with the demo's two sites, the apartment garage
// open: an EV charging site on a 5 kW grid connection with a charger
// peak of 3.5 kW.
func garage(t *testing.T) (*testConsole, *browser) {
	t.Helper()
	tc, _ := newReplayConsole(t)
	tc.inv.mu.Lock()
	tc.inv.sites = nil
	tc.inv.mu.Unlock()
	tc.seed = true
	tc.start()
	b := tc.browser()
	b.signIn(_testEmail, _testPassword)
	return tc, b
}

// garageReplay replays a day of charger load on the open EV charging
// site to its end, some minutes after the replay before, and returns
// the run. options are the form's fields beside the day and the speed.
func (tc *testConsole) garageReplay(b *browser, file string, days int, options url.Values) *inventoryv1.Run {
	tc.t.Helper()
	tc.clock.Advance(7 * time.Minute)
	form := url.Values{"token": {b.token(b.get("/replay"))}, "day": {file}, "speed": {"144"}}
	for key, values := range options {
		form[key] = values
	}
	if got := b.post("/replay/start", form); got.status != http.StatusSeeOther {
		tc.t.Fatalf("Start replay of %s = %d: %s", file, got.status, got.body)
	}
	limitW := tc.srv.live().run.GetSite().GetConnectionLimitW()
	for _, at := range []time.Time{loadTime(1, "00:00"), loadTime(1, "18:00"), loadTime(days+1, "00:00")} {
		tc.step(tick{site: at, meter: true, otherW: 1000, ceilingW: limitW, limitW: 400, rule: "supply"})
	}
	run := tc.inv.lastRun()
	if run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		tc.t.Fatalf("the replay of %s ended %v", file, run.GetOutcome())
	}
	return run
}

// differsLine is the line under the Compare page's two lists.
func differsLine(t *testing.T, body string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, "data-compare-differs")
	if !ok {
		t.Fatal("the page has no line under its two lists")
	}
	_, rest, _ = strings.Cut(rest, ">")
	line, _, _ := strings.Cut(rest, "</p>")
	return line
}

// selected is the replay a side's list has chosen.
func selected(t *testing.T, body, side string) string {
	t.Helper()
	_, list, _ := strings.Cut(body, `<select name="`+side+`"`)
	list, _, _ = strings.Cut(list, "</select>")
	m := regexp.MustCompile(`<option value="(\d+)"[^>]* selected>`).FindStringSubmatch(list)
	if m == nil {
		t.Fatalf("list %s has no replay chosen", side)
	}
	return m[1]
}

// The page opens with the latest replay and the first other one that is
// like for like with it, and says what differs when two are not: the
// day, a number of the site, the GPUs.
func TestCompareSaysWhenTwoReplaysAreNotLikeForLike(t *testing.T) {
	tc, b := garage(t)
	first := tc.garageReplay(b, _testLoadDay, 1, nil)
	week := tc.garageReplay(b, _testLoadWeek, 7, nil)
	last := tc.garageReplay(b, _testLoadDay, 1, nil)
	id := func(run *inventoryv1.Run) string { return fmt.Sprint(run.GetId()) }
	pair := func(a, b *inventoryv1.Run) string { return "/results/compare?a=" + id(a) + "&b=" + id(b) }

	// A later replay of another day is passed over for Replay B.
	cmp := b.get("/results/compare")
	if a, bb := selected(t, cmp.body, "a"), selected(t, cmp.body, "b"); a != id(last) || bb != id(first) {
		t.Errorf("the page opens with replays %s and %s, want %s and %s", a, bb, id(last), id(first))
	}
	if got, want := differsLine(t, cmp.body), "Same day, same site, same options."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	says(t, cmp.body, "The same in both")
	// A side named in the address keeps its replay, and the rule fills
	// the other: the week has no replay like it, so the first other.
	named := b.get("/results/compare?a=" + id(week))
	if a, bb := selected(t, named.body, "a"), selected(t, named.body, "b"); a != id(week) || bb != id(last) {
		t.Errorf("with the week named the page has replays %s and %s, want %s and %s", a, bb, id(week), id(last))
	}
	named = b.get("/results/compare?b=" + id(first))
	if a, bb := selected(t, named.body, "a"), selected(t, named.body, "b"); a != id(last) || bb != id(first) {
		t.Errorf("with Replay B named the page has replays %s and %s, want %s and %s", a, bb, id(last), id(first))
	}

	// Different days: the energy is not compared, the other figures
	// still show both values, and each card has its own last line.
	days := b.get(pair(last, week))
	if got, want := differsLine(t, days.body), "Different days."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	says(t, days.body, "Not compared: different days", "Spare capacity used", "Overshoots", "0 vs 0", "Idle GPU-hours", "0 h vs 0 h")
	saysNot(t, days.body, "kWh more than", "The same in both")
	if n := strings.Count(days.body, "data-compare-foot"); n != 2 {
		t.Errorf("the page has %d last lines, want one under each card", n)
	}
	cardA, cardB := compareCards(t, days.body)
	says(t, cardA, "data-compare-foot", "Charger data: ", `href="`+_testSourceURL+`"`)
	says(t, cardB, "data-compare-foot", "Charger data: ")
	saysNot(t, cardB, ">Source ")

	// A changed number of the site, named as the Site page names it.
	tc.inv.mu.Lock()
	tc.inv.stored[_keySiteLimit] = "8000"
	tc.inv.mu.Unlock()
	wider := tc.garageReplay(b, _testLoadDay, 1, nil)
	site := b.get(pair(last, wider))
	if got, want := differsLine(t, site.body), "Different site: grid connection 5 kW in A, 8 kW in B."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	says(t, site.body, "Not compared: different site")
	saysNot(t, site.body, "kWh more than", "The same in both")
	// The page now opens with the first replay like the latest: none, so
	// the one before it.
	if cmp := b.get("/results/compare"); selected(t, cmp.body, "a") != id(wider) || selected(t, cmp.body, "b") != id(last) {
		t.Errorf("the page opens with replays %s and %s, want %s and %s", selected(t, cmp.body, "a"), selected(t, cmp.body, "b"), id(wider), id(last))
	}
	tc.inv.mu.Lock()
	tc.inv.stored[_keySitePeak] = "3000"
	tc.inv.mu.Unlock()
	both := tc.garageReplay(b, _testLoadDay, 1, nil)
	if got, want := differsLine(t, b.get(pair(both, last)).body), "Different site: grid connection 8 kW in A, 5 kW in B and charger peak 3 kW in A, 3.5 kW in B."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}

	// Fewer GPUs: one server of the two.
	tc.nodes.set(replayNodes(400, 400)[:1], nil)
	tc.clock.Advance(7 * time.Minute)
	if got := b.post("/replay/start", url.Values{"token": {b.token(b.get("/replay"))}, "day": {_testLoadDay}, "speed": {"144"}}); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay on one server = %d: %s", got.status, got.body)
	}
	for _, at := range []time.Time{loadTime(1, "00:00"), loadTime(2, "00:00")} {
		tc.step(tick{site: at, meter: true, otherW: 1000, ceilingW: 8000, limitW: 400, rule: "supply"})
	}
	fewer := tc.inv.lastRun()
	if fewer.GetFleet().GetGpus() != 2 || fewer.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatalf("the replay on one server kept %d GPUs and ended %v", fewer.GetFleet().GetGpus(), fewer.GetOutcome())
	}
	gpus := b.get(pair(fewer, both))
	if got, want := differsLine(t, gpus.body), "Different GPUs: 2 in A, 4 in B."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	says(t, gpus.body, "Not compared: different GPUs")
	// Everything at once, in the order day, site, GPUs; the note names
	// the first.
	all := b.get(pair(fewer, week))
	if got, want := differsLine(t, all.body), "Different days. Different site: grid connection 8 kW in A, 5 kW in B and charger peak 3 kW in A, 3.5 kW in B. Different GPUs: 2 in A, 4 in B."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	says(t, all.body, "Not compared: different days")
	saysNot(t, all.body, "Not compared: different site", "Not compared: different GPUs")
}

// GPUs of another range, as many as before, are named by their range.
func TestCompareNamesGPUsOfAnotherRange(t *testing.T) {
	a := &inventoryv1.Run{Fleet: &inventoryv1.RunFleet{Gpus: 8, GpuMinW: 100, GpuMaxW: 350}}
	b := &inventoryv1.Run{Fleet: &inventoryv1.RunFleet{Gpus: 8, GpuMinW: 100, GpuMaxW: 300}}
	like := likenessOf(a, b)
	if like.all() || !like.day || !like.site {
		t.Fatalf("the two runs differ in %+v, want in their GPUs only", like)
	}
	if got, want := like.line(a, b), "Different GPUs: 100 to 350 W in A, 100 to 300 W in B."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
}

// A replay under an external cap: its tag in the list and on its card,
// and the line names it.
func TestCompareAReplayUnderAnExternalCap(t *testing.T) {
	tc, b := garage(t)
	plain := tc.garageReplay(b, _testLoadDay, 1, nil)
	capped := tc.garageReplay(b, _testLoadDay, 1, url.Values{"budget": {"on"}, "budget_from": {"09:00"}, "budget_to": {"12:00"}, "budget_w": {"2000"}})
	cmp := b.get("/results/compare")
	if got, want := differsLine(t, cmp.body), "Same day, same site. Replay A had an external cap of 2 kW. Replay B had none."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	says(t, cmp.body, "Idle kept. External cap 2 kW.</option>")
	saysNot(t, cmp.body, ">Cap 2 kW<", ". Cap 2 kW", "Not compared")
	cardA, cardB := compareCards(t, cmp.body)
	says(t, cardA, ">External cap 2 kW<")
	saysNot(t, cardB, "External cap 2 kW")
	swapped := b.get(fmt.Sprintf("/results/compare?a=%d&b=%d", plain.GetId(), capped.GetId()))
	if got, want := differsLine(t, swapped.body), "Same day, same site. Replay B had an external cap of 2 kW. Replay A had none."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}

	// A larger cap, with idle GPUs reclaimed: the sentences follow each
	// other, idle power first.
	tc.garageReplay(b, _testLoadDay, 1, url.Values{"idle_release": {"on"}, "budget": {"on"}, "budget_from": {"09:00"}, "budget_to": {"12:00"}, "budget_w": {"3000"}})
	cmp = b.get(fmt.Sprintf("/results/compare?b=%d", capped.GetId()))
	if got, want := differsLine(t, cmp.body), "Same day, same site. Replay A reclaimed power from idle GPUs. Replay B did not. Replay A had an external cap of 3 kW. Replay B had one of 2 kW."; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
}

// The inventory manager not answering, and a replay whose rows cannot be
// read: the page keeps its two lists and names the side that failed.
func TestCompareSaysWhatCouldNotBeRead(t *testing.T) {
	tc, b := garage(t)
	old := tc.garageReplay(b, _testLoadDay, 1, nil)
	tc.garageReplay(b, _testLoadDay, 1, nil)

	tc.inv.mu.Lock()
	tc.inv.runsErr = status.Error(codes.Unavailable, "down")
	tc.inv.mu.Unlock()
	down := b.get("/results/compare")
	says(t, down.body, "The inventory manager did not answer, so replays cannot be compared. Reload the page to try again.")
	saysNot(t, down.body, "<select", "data-compare-run")

	// The older replay's rows cannot be read: Replay B.
	tc.inv.mu.Lock()
	tc.inv.runsErr = nil
	tc.inv.noRows = func(from time.Time) error {
		if from.After(old.GetStartedAt().AsTime()) {
			return nil
		}
		return status.Error(codes.Unavailable, "down")
	}
	tc.inv.mu.Unlock()
	failed := b.get("/results/compare")
	says(t, failed.body, "Could not load Replay B&#39;s readings. Choose another replay, or reload the page.",
		`<select name="a"`, `<select name="b"`, ">Compare</button>", "data-compare-differs")
	saysNot(t, failed.body, "data-compare-run", "data-plot", "GPU energy", "data-compare-foot")
	swapped := b.get(fmt.Sprintf("/results/compare?a=%d", old.GetId()))
	says(t, swapped.body, "Could not load Replay A&#39;s readings. Choose another replay, or reload the page.", `<select name="a"`)

	// Read again once the rows can be.
	tc.inv.mu.Lock()
	tc.inv.noRows = nil
	tc.inv.mu.Unlock()
	again := b.get("/results/compare")
	saysNot(t, again.body, "Could not load")
	compareCards(t, again.body)
}
