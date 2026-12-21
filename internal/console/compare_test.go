package console

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// compareCards cuts the Compare page into Run A's card and Run B's.
func compareCards(t *testing.T, body string) (a, b string) {
	t.Helper()
	parts := strings.Split(body, `data-compare-run="`)
	if len(parts) != 3 || !strings.HasPrefix(parts[1], "Run A") || !strings.HasPrefix(parts[2], "Run B") {
		t.Fatalf("the page has %d cards, want Run A and Run B", len(parts)-1)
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

	// /results/compare defaults to Run A = latest (run2) and Run B = second-latest (run1).
	cmp := b.get("/results/compare")
	if cmp.status != 200 {
		t.Fatalf("GET /results/compare = %d", cmp.status)
	}
	says(t, cmp.body, "Compare replays", "Run A vs Run B",
		"GPU energy", "35.1 vs 36.0 kWh", "Run B: 1.0 kWh more than Run A (3%)",
		"Spare capacity used", "60% vs 56%", "Overshoots", "1 vs 1", "Longest 6 s vs 4 s", "Idle GPU-hours", "0 h vs 0 h")
	saysNot(t, cmp.body, "vs -", "Downtime", "Lowest battery", "data-compare-same")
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
		t.Errorf("the two graphs are on different scales, or not up to 6 kW:\nRun A %s\nRun B %s", a, b)
	}
	// The lists tell the two replays apart: each names its start.
	started := func(run *inventoryv1.Run) string { return run.GetStartedAt().AsTime().UTC().Format(time.RFC3339) }
	if started(run1) == started(run2) {
		t.Fatalf("both runs started at %s", started(run1))
	}
	says(t, cmp.body, `data-started="`+started(run1)+`"`, `data-started="`+started(run2)+`"`,
		run2.GetStartedAt().AsTime().UTC().Format("2 Jan 15:04")+" UTC · Idle reclaimed", "/static/compare.js")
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
	if got := tc.readingLists() - lists; got != 0 {
		t.Errorf("changing the sides read the rows of %d runs, want none", got)
	}

	// One replay on both sides is not compared with itself.
	same := b.get(fmt.Sprintf("/results/compare?a=%d&b=%d", run1.GetId(), run1.GetId()))
	says(t, same.body, "data-compare-same", "Run A and Run B are the same replay.", `<select name="a"`)
	saysNot(t, same.body, "data-compare-run", "data-plot", "GPU energy")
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
	says(t, cmp.body, "GPU energy", "The same in both", "Downtime", "0 h vs 0 h", "Lowest battery", "20% vs 30%", "Idle GPU-hours")
	saysNot(t, cmp.body, "Spare capacity used", "Overshoots", "kWh more than")
	cardA, cardB := compareCards(t, cmp.body)
	for _, card := range []string{cardA, cardB} {
		says(t, card, "No downtime", "5 min replay", ">GPU power<", ">Battery<")
		saysNot(t, card, ">Solar<")
		if n := strings.Count(card, "data-plot"); n != 2 {
			t.Errorf("a card has %d graphs, want the GPUs' power and the battery", n)
		}
	}
	if a, b := scaleOf(cardA), scaleOf(cardB); a != b {
		t.Errorf("the two GPU power graphs are on different scales:\nRun A %s\nRun B %s", a, b)
	}
}
