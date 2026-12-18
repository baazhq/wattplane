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
	says(t, b.get("/").body, "No replay yet")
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

	page := b.get("/")
	if page.status != http.StatusOK {
		t.Fatalf("GET / = %d", page.status)
	}
	says(t, page.body,
		"Replay of a clear day", `href="/replay"`, "New replay",
		"The site stayed up all night.",
		"Every GPU ran at full power while the sun was up. After sunset WattPlane slowed them, so the battery lasted until morning.",
		// Time without power.
		">0 h<", "Stayed up", "At full power the site would have been dark for 6.5 hours.", `data-card="dark" data-exact="0.00"`,
		// Energy to the GPUs: 22,080 Wh against 12,000 Wh.
		">22.1 kWh<", ">&#43;84%<", "Against 12.0 kWh with the best fixed limit.", `data-card="energy" data-exact="22.08"`,
		// Energy to firm work: 12,960 Wh against 9,120 Wh, and each as a
		// share of two GPUs at 400 W for 24 hours.
		">13.0 kWh<", "&#43;42% vs flexible", "Flexible work got 9.1 kWh. Firm GPUs are slowed last and raised first.",
		"width: 67.5%", "width: 47.5%", `data-card="firm" data-exact="12.96"`,
		// Lowest battery charge.
		">40.0%<", "Reserve 15%", "Reached at 02:00.", `data-exact="40.0" data-at-utc="2001-06-10 23:00"`,
		// The charts.
		"Power over the day", ">GPU power<", ">Battery<", ">Sun<", "Best fixed limit", ">Night<",
		">14:00<", ">20:00<", ">02:00<", ">08:00<",
		"The best fixed limit holds 0.6 kilowatts throughout.",
		// Three ways.
		"data-ways", "The same day, three ways", "150 W per GPU, calculated", ">12.0 kWh<", "400 W per GPU, calculated", "Dark 6.5 h", ">30.0 kWh<",
		"Full power delivers the most energy and loses the site for 6.5 hours. WattPlane keeps the site up and still delivers 84% more than the best fixed limit.",
		// The last line.
		"The two fixed limits are calculated for the same day, not run on the GPUs. Solar data: Made for the tests.",
		// The link to the dataset the day was made from.
		`<a href="https://example.org/dataset" target="_blank" rel="noopener noreferrer"`, ">Original dataset</a>",
		`<script src="/static/result.js"></script>`,
	)
	saysNot(t, page.body, "No replay yet", "Last run", "simulated GPUs", "Went dark")
	// 24 bars, none of them red.
	if n := count(page.body, "background: rgba(61,214,140,0.5)"); n != 24 {
		t.Errorf("%d green bars under Time without power, want 24", n)
	}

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
	says(t, b.get("/").body, ">22.1 kWh<", "The site stayed up all night.")
}

func count(body, part string) int { return strings.Count(body, part) }

func TestOverviewOfARunThatWentDark(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.srv.cfg.SimulatedGPUs = true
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

	body := b.get("/").body
	says(t, body,
		"Replay of a clear day, then a dull day",
		"The site was dark for 6 hours.", "The battery first reached its reserve at 02:00 on day 2.",
		">6 h<", "Went dark", `data-card="dark" data-exact="6.00"`,
		"The comparison with a fixed limit is not worked out yet.",
		"Reached at 02:00 on day 2.",
		"Power over the two days", "The same two days, three ways", ">Night 1<", ">Night 2<", ">Day 1<", ">Day 2<", ">Day 3<",
		"Dark 6 h", "This run used simulated GPUs.",
	)
	saysNot(t, body, "calculated", "Stayed up", "Against")
	// 48 hours in 24 bars: the dark 6 hours are three of them.
	if n := count(body, "background: rgba(255,122,122,0.75)"); n != 3 {
		t.Errorf("%d red bars under Time without power, want 3", n)
	}

	// The simulator answers again. The Overview asks it once more, though
	// not before half a minute has passed.
	tc.sim.set(func(f *fakeSim) { f.holdDown, f.noBest = false, true })
	saysNot(t, b.get("/").body, "calculated")
	tc.clock.Advance(31 * time.Second)
	body = b.get("/").body
	says(t, body,
		"At full power the site would have been dark for 6.5 hours.",
		"No fixed limit keeps this site up, so there is none to compare with.",
		"No limit keeps the site up, calculated", "400 W per GPU, calculated",
		"The two fixed limits are calculated for the same two days, not run on the GPUs.",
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
	b.get("/")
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
	body := b.get("/").body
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
	body := b.get("/").body
	says(t, body,
		"The site stayed up through both nights.",
		"On the sunny day every GPU ran at full power. On the weaker day WattPlane filled the battery first and gave the GPUs what was left, so every night was covered.",
		"Reached at 10:00 on day 2.", `data-at-utc="2001-06-11 07:00"`,
	)
	// The running page of a finished run leads here.
	if got := b.get("/replay/run"); got.status != http.StatusSeeOther || got.location != "/" {
		t.Errorf("GET /replay/run after the run = %d to %q, want 303 to /", got.status, got.location)
	}
}
