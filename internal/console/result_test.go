// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// playDay starts the clear day and plays it to its end in four readings:
// full power in the afternoon, slowed from 20:00, slowed further from
// 02:00 with the lowest charge, and full power again at the end.
//
//	from   to     firm   flexible  GPUs together
//	14:00  20:00  400 W  400 W     1,600 W   9,600 Wh
//	20:00  02:00  280 W  120 W       800 W   4,800 Wh
//	02:00  14:00  200 W  120 W       640 W   7,680 Wh
//
// 22,080 Wh to the four GPUs: 12,960 Wh to the two firm ones and 9,120 Wh
// to the two flexible ones.
func playDay(t *testing.T, tc *testConsole, b *browser) {
	t.Helper()
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d", got.status)
	}
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
	tc.step(tick{site: siteTime(t, 1, "20:00"), loadW: 1200, chargePct: 80, limitW: 120, firmW: 280, rule: "battery_paced"})
	tc.step(tick{site: siteTime(t, 2, "02:00"), loadW: 1040, chargePct: 40, limitW: 120, firmW: 200, rule: "battery_paced"})
	tc.step(tick{site: siteTime(t, 2, "14:00"), pvW: 2100, loadW: 2000, chargePct: 97, limitW: 400, rule: "supply"})
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}
}

func TestOverviewShowsTheLastFinishedRun(t *testing.T) {
	tc, b := newReplayConsole(t)
	says(t, b.get("/results").body, "No replay yet")
	playDay(t, tc, b)

	// When the run finished the console asked what two fixed limits
	// give, for the run's day, site and fleet: full power first, then
	// the best fixed limit.
	holds := tc.sim.get().holds
	if len(holds) != 2 {
		t.Fatalf("POST /hold was called %d times, want twice", len(holds))
	}
	for i, h := range holds {
		if h.Trace != _testDay || h.Speed != 144 || h.Start != "14:00" || h.Days != 1 || h.GPUs != 4 || h.BaseW != 400 ||
			h.MinW != 120 || h.MaxW != 400 || h.MarginPct != 8 || h.Site.PVPeakW != 8000 || h.Site.RatedACW != 5000 ||
			h.Site.Battery.CapacityWh != 20000 || h.Site.Battery.ReservePct != 15 {
			t.Errorf("POST /hold %d = %+v", i, h)
		}
	}
	if holds[0].LimitW == nil || *holds[0].LimitW != 400 || holds[1].LimitW != nil {
		t.Errorf("POST /hold limits = %v then %v, want 400 W then none", holds[0].LimitW, holds[1].LimitW)
	}
	run := tc.inv.lastRun()
	if f := run.GetFleet(); f.GetGpus() != 4 || f.GetBaseW() != 400 || f.GetGpuMaxW() != 400 || f.GetReserveMarginPct() != 8 {
		t.Errorf("the run's fleet = %v", f)
	}
	if full, best := run.GetFullPower(), run.GetBestFixed(); !full.GetFound() || full.GetLimitW() != 400 ||
		full.GetDarkSeconds() != _holdFullDarkHours*3600 || full.GetGpuEnergyWh() != _holdFullWh ||
		!best.GetFound() || best.GetLimitW() != _holdBestW || best.GetGpuEnergyWh() != _holdBestWh || best.GetHours() != 24 {
		t.Errorf("kept with the run: full power %v, best fixed %v", full, best)
	}

	page := b.get("/results")
	if page.status != http.StatusOK {
		t.Fatalf("GET / = %d", page.status)
	}
	says(t, page.body,
		`data-verdict="good"`, ">Clear day, 10 Jun 2001<", `href="/replay"`, "New replay",
		"No downtime",
		"The site ran through the night on its battery.",
		// Downtime.
		">0 h<", "At full power: 6.5 h down", `data-card="dark" data-exact="0.00"`,
		// GPU energy: 22,080 Wh against 12,000 Wh.
		">22.1 kWh<", "84% more than the best fixed cap", `data-card="energy" data-exact="22.08"`,
		// Firm work: 12,960 Wh, and flexible work 9,120 Wh, each as a
		// share of two GPUs at 400 W for 24 hours.
		">Firm work<", ">68%<", "Flexible work 48%", `data-card="firm" data-exact="12.96"`,
		// Lowest battery charge.
		">Lowest battery<", ">40%<", "At 02:00. Reserve 15%", `data-exact="40.0" data-at-utc="2001-06-10 23:00"`,
		// The charts.
		"Through the day", ">GPU power<", ">Battery<", ">Solar<", "Best fixed cap", ">On battery<",
		">14:00<", ">20:00<", ">02:00<", ">08:00<",
		"The best fixed cap holds 0.6 kilowatts throughout.",
		// Three ways.
		"data-ways", "Same day, three ways", ">GPU power set by<", ">WattPlane<", ">Best fixed cap, 150 W per GPU<", ">12.0 kWh<", ">Full power<", ">6.5 h<", ">30.0 kWh<",
		// The last line.
		"Solar data: every 5 min. Recorded peak 50 MW, shown at 8 kW. Fixed caps are calculated, not run.",
		// The link to the dataset the day was made from.
		`<a href="https://example.org/dataset" target="_blank" rel="noopener noreferrer"`, ">Source <svg",
		`<script src="/static/result.js"></script>`,
	)
	// The run did not reclaim power from idle GPUs and had no cap: the
	// page has neither card.
	saysNot(t, page.body, "No replay yet", "Last run", "simulated GPUs", "Workloads", `data-card="budget"`, "Replay of")

	// The GPUs page: each GPU's lowest limit of that run.
	gpus := b.get("/gpus").body
	if count(gpus, ">200 W<") != 2 || count(gpus, ">120 W<") != 2 {
		t.Errorf("the GPUs page shows the lowest limit 200 W %d times and 120 W %d times, want 2 and 2",
			count(gpus, ">200 W<"), count(gpus, ">120 W<"))
	}

	// A run that is stopped does not take the Overview over.
	b.startReplay(_testDay, "144")
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
	live := b.get("/replay/run")
	b.post("/replay/stop", map[string][]string{"token": {b.token(live)}})
	says(t, b.get("/results").body, ">22.1 kWh<", "No downtime")
}

func count(body, part string) int { return strings.Count(body, part) }

func TestOverviewOfARunThatWentDark(t *testing.T) {
	tc, b := newReplayConsole(t)
	// The simulator does not answer POST /hold when the run finishes.
	tc.sim.set(func(f *fakeSim) { f.holdDown = true })

	if got := b.startReplay(_testRun, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d", got.status)
	}
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
	tc.step(tick{site: siteTime(t, 2, "02:00"), chargePct: 15, limitW: 120, rule: "battery_paced", dark: true})
	tc.step(tick{site: siteTime(t, 2, "08:00"), pvW: 1500, loadW: 880, chargePct: 21, limitW: 120, rule: "battery_paced"})
	tc.step(tick{site: siteTime(t, 3, "14:00"), pvW: 1000, loadW: 880, chargePct: 60, limitW: 120, rule: "night_saving"})
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 48 hours")
	}
	if run := tc.inv.lastRun(); run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED || run.GetFullPower() != nil {
		t.Fatalf("the run = %v, want it finished with no fixed limits", run)
	}

	body := b.get("/results").body
	says(t, body,
		`data-verdict="bad"`, ">Clear day, then a dull day, 10 Jun 2001<",
		"Down for 6 h", "The battery reached its reserve at 02:00 on day 2.",
		">6 h<", `data-card="dark" data-exact="6.00"`,
		"The best fixed cap is not worked out yet",
		"At 02:00 on day 2. Reserve",
		"Through the two days", ">Day 1<", ">Day 2<", ">Day 3<",
		`data-run-tag`, ">Simulation<", "One day replayed in 10 min.",
	)
	saysNot(t, body, "calculated", "No downtime", "Against", "data-ways")

	// The simulator answers again. The Overview asks it once more, though
	// not before half a minute has passed.
	tc.sim.set(func(f *fakeSim) { f.holdDown, f.noBest = false, true })
	saysNot(t, b.get("/results").body, "calculated")
	tc.clock.Advance(31 * time.Second)
	body = b.get("/results").body
	says(t, body,
		"At full power: 6.5 h down",
		"No fixed cap keeps this site up",
		"Same two days, three ways", "Best fixed cap: none keeps the site up", ">Full power<",
		"Fixed caps are calculated, not run.",
	)
	if holds := tc.sim.get().holds; len(holds) != 2 || holds[0].Days != 2 || len(holds[0].DayScalePct) != 3 {
		t.Errorf("POST /hold after the simulator came back: %+v", holds)
	}
	run := tc.inv.lastRun()
	if run.GetFullPower() == nil || run.GetBestFixed() == nil || run.GetBestFixed().GetFound() {
		t.Errorf("kept with the run: full power %v, best fixed %v", run.GetFullPower(), run.GetBestFixed())
	}
	// Both are kept: nothing more is asked.
	tc.clock.Advance(time.Minute)
	b.get("/results")
	if n := len(tc.sim.get().holds); n != 2 {
		t.Errorf("POST /hold was called %d times in all, want 2", n)
	}
}

func TestOverviewSaysWhenTheRunsCannotBeRead(t *testing.T) {
	tc, b := newReplayConsole(t)
	playDay(t, tc, b)
	tc.inv.mu.Lock()
	tc.inv.runsErr = errors.New("inventory manager gone")
	tc.inv.mu.Unlock()
	body := b.get("/results").body
	says(t, body, "The inventory manager did not answer, so the last replay", "No replay yet")
}

func TestOverviewOfSeveralDaysThatStayedUp(t *testing.T) {
	tc, b := newReplayConsole(t)
	if got := b.startReplay(_testRun, "288"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d", got.status)
	}
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
	tc.step(tick{site: siteTime(t, 2, "10:00"), pvW: 2100, loadW: 880, chargePct: 30, limitW: 120, rule: "night_saving"})
	tc.step(tick{site: siteTime(t, 3, "14:00"), pvW: 2100, loadW: 2000, chargePct: 97, limitW: 400, rule: "supply"})
	body := b.get("/results").body
	says(t, body,
		"No downtime", "The site ran through both nights on its battery.",

		"At 10:00 on day 2. Reserve", `data-at-utc="2001-06-11 07:00"`,
	)
	// The running page of a finished run leads here.
	if got := b.get("/replay/run"); got.status != http.StatusSeeOther || got.location != "/" {
		t.Errorf("GET /replay/run after the run = %d to %q, want 303 to /", got.status, got.location)
	}
}
