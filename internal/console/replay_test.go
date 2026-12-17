package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

const (
	_firm     = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM
	_flexible = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE
)

// replayNodes is two servers of 200 W base power with two GPUs each, a
// firm and a flexible one, of 120 to 400 W: a fleet that draws 2,000 W at
// full power and 880 W at its lowest. firmW and flexibleW are the limits
// the GPUs enforce.
func replayNodes(firmW, flexibleW int64) []*inventoryv1.Node {
	var nodes []*inventoryv1.Node
	for _, name := range []string{"rack-a", "rack-b"} {
		gpus := []*inventoryv1.Gpu{testGPU(0, "serve-"+name, _firm, firmW), testGPU(1, "batch-"+name, _flexible, flexibleW)}
		for _, g := range gpus {
			// Each draws what its limit allows.
			g.Sample.PowerDrawMw = g.Sample.EnforcedLimitMw
		}
		nodes = append(nodes, &inventoryv1.Node{
			Info: &inventoryv1.NodeInfo{Name: name, BasePowerMw: 200_000}, Status: inventoryv1.NodeStatus_NODE_STATUS_LIVE,
			Gpus: gpus,
		})
	}
	return nodes
}

// newReplayConsole is a console on the replay fleet, with a browser that
// has signed in.
func newReplayConsole(t *testing.T) (*testConsole, *browser) {
	t.Helper()
	tc := newTestConsole(t)
	tc.nodes.set(replayNodes(400, 400), nil)
	b := tc.browser()
	b.signIn(_testEmail, _testPassword)
	return tc, b
}

// startReplay presses "Start replay" for a day at a speed.
func (b *browser) startReplay(file, speed string) answer {
	b.t.Helper()
	page := b.get("/replay?day=" + url.QueryEscape(file) + "&speed=" + speed)
	if page.status != http.StatusOK {
		b.t.Fatalf("GET /replay = %d", page.status)
	}
	return b.post("/replay/start", url.Values{"token": {b.token(page)}, "day": {file}, "speed": {speed}})
}

// siteTime is a time of the test day's clock, on day n of a run from 1.
func siteTime(t *testing.T, n int, hhmm string) time.Time {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04 -07:00", _testDate+" "+hhmm+" "+_testClock)
	if err != nil {
		t.Fatal(err)
	}
	return at.AddDate(0, 0, n-1)
}

// step is one tick of the site: the GPUs enforce the tick's limits, the
// controller's reading and the agents' samples are stored, two seconds
// pass and the console looks at the run.
func (tc *testConsole) step(tk tick) {
	tc.t.Helper()
	firmW := tk.firmW
	if firmW == 0 {
		firmW = tk.limitW
	}
	tc.nodes.set(replayNodes(firmW, tk.limitW), nil)
	tc.inv.record(tk)
	tc.sim.set(func(f *fakeSim) { f.siteTime, f.pvW, f.chargePct = tk.site, tk.pvW, tk.chargePct })
	tc.clock.Advance(2 * time.Second)
	tc.srv.Tick(context.Background())
}

// says checks that a page has every one of some texts, and saysNot that
// it has none of them.
func says(t *testing.T, body string, wants ...string) {
	t.Helper()
	wantContains(t, "the page", body, wants...)
}

func saysNot(t *testing.T, body string, unwanted ...string) {
	t.Helper()
	wantWithout(t, "the page", body, unwanted...)
}

func TestReplayPageShowsTheChosenDay(t *testing.T) {
	_, b := newReplayConsole(t)

	// The day is listed before the run of two days made from it, and is
	// the one chosen when none is named.
	first := b.get("/replay")
	if strings.Index(first.body, ">Clear day<") > strings.Index(first.body, ">Clear day, then a dull day<") {
		t.Error("the run of two days is listed before the day")
	}
	says(t, first.body, "Clear day, 10 June 2001")
	page := b.get("/replay?day=" + _testRun)
	if page.status != http.StatusOK {
		t.Fatalf("GET /replay = %d", page.status)
	}
	says(t, page.body,
		"Choose a day to replay",
		"Clear day, then a dull day", ">2 days<", "Day 2 has 50% of the sun",
		"Clear day", "10 Jun 2001, every 5 minutes", ">Recorded<",
		// The tiles and the rows of a run of several days.
		"<span>2 days, about 20 min</span>", "14:00 on day 1 to 14:00 on day 3", "50% of the sun", "4 kW at its peak",
		"The comparison with fixed limits is worked out from the same two days.",
		"Day 2 is scaled down to 50% of its sun.",
		"<span>14:00, battery full</span>", "<span>4, up to 400 W each</span>", "<span>8 kW</span>",
		"<span>20 kWh, 15% reserve</span>", "Full power for 4 GPUs, 2 kW",
		"Solar data: Made for the tests. Scaled so that the plant&#39;s peak is 8 kW.",
	)
	// One region: no row of regions. A file with no region or that could
	// not be read is not listed. A person can bring a day of their own.
	saysNot(t, page.body, `aria-label="Region"`, "unlisted.csv", "broken.csv", "Your data")
	// The run of two days names no dataset page, so it has no link; the
	// one day does.
	saysNot(t, page.body, "Original dataset")
	says(t, b.get("/replay?day="+_testDay).body, `<a href="https://example.org/dataset" target="_blank" rel="noopener noreferrer"`, ">Original dataset</a>")
	says(t, page.body, `href="/replay/upload"`, "Bring your own data", "Upload solar readings from your site")

	// The clear day at the fastest speed.
	page = b.get("/replay?day=" + _testDay + "&speed=288")
	says(t, page.body,
		"Clear day, 10 June 2001", "Recorded at a solar farm in the north, one reading every 5 minutes.",
		"7.6 h", "06:05 to 18:00", "12 hours of daylight", "07:00 to 17:00", "Outside this, the battery helps",
		"The sun covers the whole load for about ten hours.",
		"The comparison with fixed limits is worked out from the same day.",
		`<button type="submit" name="speed" value="288" aria-pressed="true"`,
		`<input type="hidden" name="speed" value="288">`,
	)
	saysNot(t, page.body, "Runs for")

	// A speed that is not offered is the default.
	says(t, b.get("/replay?day="+_testDay+"&speed=9000").body, `value="144" aria-pressed="true"`)
}

func TestReplayPageSaysWhenThereIsNothingToChoose(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.sim.set(func(f *fakeSim) { f.down = true })
	page := b.get("/replay")
	if page.status != http.StatusBadGateway {
		t.Errorf("GET /replay with the simulator down = %d, want 502", page.status)
	}
	says(t, page.body, "The simulator is not answering")
	saysNot(t, page.body, "Start replay")
}

func TestStartReplayRunsToItsEnd(t *testing.T) {
	tc, b := newReplayConsole(t)
	// What is stored before the run, and must be stored again after it.
	tc.inv.stored[_keyHoldLimit], tc.inv.stored[_keyBatteryUntil] = "150", "06:30"
	const before = "controller.battery_until=06:30 controller.hold_limit=150"

	if got := b.startReplay(_testDay, "72"); got.status != http.StatusSeeOther || got.location != "/replay/run" {
		t.Fatalf("Start replay = %d to %q, want 303 to /replay/run", got.status, got.location)
	}
	// The hold is gone, and the two times are the day's: the quarter hour
	// after the sun first reaches the fleet's 2,000 W, and two hours
	// before it last does.
	if got, want := tc.inv.storedSettings(), "controller.battery_until=07:00 controller.idle_after=25s controller.idle_release=off controller.ready_by=15:00"; got != want {
		t.Errorf("settings during the run = %q, want %q", got, want)
	}
	sim := tc.sim.get()
	if sim.starts != 1 || sim.replay == nil {
		t.Fatalf("the simulator was started %d times", sim.starts)
	}
	if r := sim.replay; r.Trace != _testDay || r.Speed != 72 || r.Start != "14:00" || len(r.DayScalePct) != 0 ||
		r.Site.PVPeakW != 8000 || r.Site.RatedACW != 5000 || r.Site.Battery.CapacityWh != 20000 || r.Site.Battery.ReservePct != 15 {
		t.Errorf("POST /replay = %+v", r)
	}
	run := tc.inv.lastRun()
	if run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING || run.GetTrace() != _testDay || run.GetSpeed() != 72 ||
		run.GetDays() != 1 || run.GetTitle() != "Clear day" || run.GetSite().GetPvPeakW() != 8000 {
		t.Errorf("the run as kept = %v", run)
	}

	// A second start during the run is refused, and changes nothing.
	page := b.get("/replay/run")
	if got := b.post("/replay/start", url.Values{"token": {b.token(page)}, "day": {_testRun}, "speed": {"144"}}); got.status != http.StatusConflict {
		t.Errorf("a second start = %d, want 409", got.status)
	}
	if got := tc.sim.get(); got.starts != 1 || got.replay.Trace != _testDay {
		t.Errorf("after a refused start the simulator replays %+v, started %d times", got.replay, got.starts)
	}
	// Replay leads to the run while it goes.
	if got := b.get("/replay"); got.status != http.StatusSeeOther || got.location != "/replay/run" {
		t.Errorf("GET /replay during a run = %d to %q", got.status, got.location)
	}

	// A reading of the scenario served before the replay began has no
	// site time and is not of the run.
	tc.inv.record(tick{chargePct: 100, limitW: 400})
	tc.inv.mu.Lock()
	tc.inv.readings[0].SiteTime = nil
	tc.inv.mu.Unlock()

	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
	if got := tc.inv.lastRun().GetFirstSiteTime().AsTime(); !got.Equal(siteTime(t, 1, "14:00")) {
		t.Errorf("first site time = %s", got)
	}
	tc.step(tick{site: siteTime(t, 1, "20:00"), loadW: 1200, chargePct: 80, limitW: 120, firmW: 280, rule: "battery_paced"})
	page = b.get("/replay/run")
	says(t, page.body,
		"Replay running", "Site time 20:00", "6 of 24 hours replayed", "About 15 minutes left", `aria-valuenow="25"`,
		"Clear day, 10 Jun 2001", `<a href="/replay"`, "Stop replay",
	)
	saysNot(t, page.body, "Skip to the result", "Plan for the rest")

	// One reading short of the end, then the end: 24 site hours after the
	// first reading.
	tc.step(tick{site: siteTime(t, 2, "13:59"), pvW: 2100, loadW: 2000, chargePct: 97, limitW: 400, rule: "supply"})
	if tc.srv.live() == nil {
		t.Fatal("the run ended before its 24 hours")
	}
	tc.step(tick{site: siteTime(t, 2, "14:00"), pvW: 2100, loadW: 2000, chargePct: 97, limitW: 400, rule: "supply"})
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}

	if got := tc.sim.get(); got.stops != 1 || got.replay != nil {
		t.Errorf("after the run the simulator replays %+v, stopped %d times", got.replay, got.stops)
	}
	if got := tc.inv.storedSettings(); got != before {
		t.Errorf("settings after the run = %q, want them as before: %q", got, before)
	}
	run = tc.inv.lastRun()
	n := run.GetNumbers()
	if run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED || run.GetEndedAt() == nil ||
		!run.GetLastSiteTime().AsTime().Equal(siteTime(t, 2, "14:00")) || n == nil {
		t.Fatalf("the finished run = %v", run)
	}
	// Four GPUs: 1.6 kW for 6 hours, 0.8 kW for 17 h 59 min, 1.6 kW for a
	// minute. The lowest charge was the reading at 20:00.
	wantWh := 1600*6 + 800*(17+59.0/60) + 1600/60.0
	if n.GetReadings() != 4 || n.GetDarkSeconds() != 0 || abs(n.GetGpuEnergyWh()-wantWh) > 0.01 ||
		n.GetLowestChargePct() != 80 || !n.GetLowestChargeAt().AsTime().Equal(siteTime(t, 1, "20:00")) {
		t.Errorf("the run's numbers = %v, want %.1f Wh to the GPUs", n, wantWh)
	}
	if abs(n.GetFirmEnergyWh()+n.GetFlexibleEnergyWh()-n.GetGpuEnergyWh()) > 0.01 || n.GetFirmEnergyWh() <= n.GetFlexibleEnergyWh() {
		t.Errorf("firm %.1f Wh and flexible %.1f Wh of %.1f Wh", n.GetFirmEnergyWh(), n.GetFlexibleEnergyWh(), n.GetGpuEnergyWh())
	}

	// The pages leave the run.
	if got := b.get("/replay/run/live"); got.status != http.StatusNoContent {
		t.Errorf("GET /replay/run/live after the run = %d, want 204", got.status)
	}
	// A run that reached its end leads to its result.
	if got := b.get("/replay/run"); got.status != http.StatusSeeOther || got.location != "/" {
		t.Errorf("GET /replay/run after the run = %d to %q, want 303 to /", got.status, got.location)
	}
	// The Replay page says nothing of it: its result is on the Overview.
	saysNot(t, b.get("/replay").body, "The last replay")
	// And another can start.
	if got := b.startReplay(_testRun, "144"); got.status != http.StatusSeeOther {
		t.Errorf("a start after the run = %d", got.status)
	}
	if r := tc.sim.get().replay; r == nil || len(r.DayScalePct) != 3 || r.DayScalePct[1] != _testRunHalf {
		t.Errorf("POST /replay for the run of two days = %+v", r)
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func TestRunOfSeveralDaysCountsAllItsHours(t *testing.T) {
	tc, b := newReplayConsole(t)
	b.startReplay(_testRun, "288")
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400})
	tc.step(tick{site: siteTime(t, 2, "10:15"), pvW: 2100, loadW: 2000, chargePct: 60, limitW: 400})
	page := b.get("/replay/run")
	says(t, page.body,
		"Site time Day 2, 10:15", "20 of 48 hours replayed", "About 6 minutes left",
		">Day 1<", ">Day 2<", ">Day 3<", "Clear day, then a dull day",
	)
	// 24 hours are not the end of two days.
	tc.step(tick{site: siteTime(t, 2, "14:00"), pvW: 2100, loadW: 2000, chargePct: 60, limitW: 400})
	if tc.srv.live() == nil {
		t.Fatal("a run of two days ended after one")
	}
	tc.step(tick{site: siteTime(t, 3, "14:00"), pvW: 2100, loadW: 2000, chargePct: 60, limitW: 400})
	if tc.srv.live() != nil || tc.inv.lastRun().GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatal("a run of two days did not end after two")
	}
}

func TestStopReplayPutsEverythingBack(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.inv.stored[_keyReadyBy], tc.inv.stored[_keyBatteryUntil] = "16:00", "08:00"
	b.startReplay(_testDay, "144")
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400})
	tc.step(tick{site: siteTime(t, 1, "15:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400})

	page := b.get("/replay/run")
	// Without the form's token nothing stops.
	if got := b.post("/replay/stop", url.Values{}); got.status != http.StatusForbidden || tc.srv.live() == nil {
		t.Fatalf("a stop without the token = %d", got.status)
	}
	if got := b.post("/replay/stop", url.Values{"token": {b.token(page)}}); got.status != http.StatusSeeOther || got.location != "/replay" {
		t.Fatalf("Stop replay = %d to %q", got.status, got.location)
	}
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after Stop replay")
	}
	if got := tc.sim.get(); got.replay != nil || got.stops != 1 {
		t.Errorf("after Stop replay the simulator replays %+v", got.replay)
	}
	if got, want := tc.inv.storedSettings(), "controller.battery_until=08:00 controller.ready_by=16:00"; got != want {
		t.Errorf("settings after Stop replay = %q, want %q", got, want)
	}
	run := tc.inv.lastRun()
	if run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_STOPPED || run.GetNumbers().GetReadings() != 2 {
		t.Errorf("the stopped run = %v", run)
	}
	says(t, b.get("/replay").body, "The last replay, Clear day, was stopped before its end.")
	// Stopping again, with nothing running, is harmless.
	if got := b.post("/replay/stop", url.Values{"token": {b.token(page)}}); got.status != http.StatusSeeOther {
		t.Errorf("a second stop = %d", got.status)
	}
}

func TestRestartedConsolePicksItsRunUp(t *testing.T) {
	tc, b := newReplayConsole(t)
	b.startReplay(_testDay, "144")
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400})
	tc.step(tick{site: siteTime(t, 1, "18:00"), loadW: 1200, chargePct: 90, limitW: 200})

	// A new console on the same inventory and simulator.
	tc.start()
	b = tc.browser()
	b.signIn(_testEmail, _testPassword)
	// It refuses a start before it has even looked: the run is going.
	if got := b.post("/replay/start", url.Values{"token": {b.token(b.get("/gpus"))}, "day": {_testDay}, "speed": {"144"}}); got.status != http.StatusConflict {
		t.Errorf("a start on a restarted console = %d, want 409", got.status)
	}
	tc.step(tick{site: siteTime(t, 1, "22:00"), loadW: 1200, chargePct: 70, limitW: 200})
	// It has the run's readings from before it started, too.
	says(t, b.get("/replay/run").body, "Site time 22:00", "8 of 24 hours replayed", "The replay started", "The sun went down")

	tc.step(tick{site: siteTime(t, 2, "14:00"), pvW: 2100, loadW: 2000, chargePct: 95, limitW: 400})
	run := tc.inv.lastRun()
	if run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED || run.GetNumbers().GetReadings() != 4 {
		t.Errorf("the run after a restart = %v", run)
	}
	if got := tc.inv.storedSettings(); got != "" {
		t.Errorf("settings after the run = %q, want none", got)
	}
}

func TestRunFailsWhenTheSimulatorIsGone(t *testing.T) {
	tc, b := newReplayConsole(t)
	b.startReplay(_testDay, "144")
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400})

	// A simulator that does not answer for a moment ends nothing.
	tc.sim.set(func(f *fakeSim) { f.down = true })
	tc.clock.Advance(10 * time.Second)
	tc.srv.Tick(context.Background())
	if tc.srv.live() == nil {
		t.Fatal("the run ended after 10 seconds without the simulator")
	}
	tc.sim.set(func(f *fakeSim) { f.down = false })
	tc.srv.Tick(context.Background())
	tc.sim.set(func(f *fakeSim) { f.down = true })
	tc.clock.Advance(25 * time.Second)
	tc.srv.Tick(context.Background())
	if tc.srv.live() == nil {
		t.Fatal("the time without the simulator was counted across an answer")
	}
	// One that stays away does.
	tc.clock.Advance(31 * time.Second)
	tc.srv.Tick(context.Background())
	if tc.srv.live() != nil {
		t.Fatal("the run goes on without the simulator")
	}
	run := tc.inv.lastRun()
	if run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FAILED || run.GetFailure() != "The simulator stopped answering." {
		t.Errorf("the run = %v", run)
	}
	if got := tc.inv.storedSettings(); got != "" {
		t.Errorf("settings after the failed run = %q, want none", got)
	}
	tc.sim.set(func(f *fakeSim) { f.down = false })
	says(t, b.get("/replay").body, "did not run to its end. The simulator stopped answering.")

	// A simulator that came back replaying nothing, as after a restart,
	// ends the run at once.
	b.startReplay(_testDay, "144")
	tc.sim.set(func(f *fakeSim) { f.replay = nil })
	tc.srv.Tick(context.Background())
	if run := tc.inv.lastRun(); run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FAILED || tc.srv.live() != nil {
		t.Errorf("the run on a simulator that replays nothing = %v", run)
	}
}

func TestStartThatFailsLeavesNothingBehind(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.inv.stored[_keyHoldLimit] = "200"

	// The simulator refuses the replay: the run is kept as failed and the
	// settings are as before.
	tc.sim.set(func(f *fakeSim) { f.refuseReplay = true })
	got := b.startReplay(_testDay, "144")
	if got.status != http.StatusBadGateway {
		t.Errorf("a start the simulator refuses = %d, want 502", got.status)
	}
	says(t, got.body, "The replay could not start.", `role="alert"`)
	if tc.srv.live() != nil {
		t.Error("a run goes on after a start that failed")
	}
	if run := tc.inv.lastRun(); run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FAILED || !strings.Contains(run.GetFailure(), "the trace could not be read") {
		t.Errorf("the run = %v", run)
	}
	if got := tc.inv.storedSettings(); got != "controller.hold_limit=200" {
		t.Errorf("settings = %q", got)
	}
	tc.sim.set(func(f *fakeSim) { f.refuseReplay = false })

	// The settings are refused: the same, and the simulator was never
	// started.
	tc.inv.settingsErr = status.Error(codes.Unavailable, "down")
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusBadGateway {
		t.Errorf("a start with no settings = %d, want 502", got.status)
	}
	if tc.sim.get().starts != 0 {
		t.Error("the simulator was started although the settings were not stored")
	}
	// The run cannot be closed while the settings cannot be put back: it
	// ends once they can.
	if tc.srv.live() == nil {
		t.Fatal("the run was dropped with its settings not put back")
	}
	tc.inv.settingsErr = nil
	tc.srv.Tick(context.Background())
	if tc.srv.live() != nil || tc.inv.storedSettings() != "controller.hold_limit=200" {
		t.Errorf("after the settings came back: live %v, settings %q", tc.srv.live() != nil, tc.inv.storedSettings())
	}

	// A day that does not exist, and a site controller that does not say
	// its clock: nothing is kept at all.
	runs := len(tc.inv.runs)
	if got := b.startReplay("gone.csv", "144"); got.status != http.StatusUnprocessableEntity {
		t.Errorf("a start of a day that is not listed = %d, want 422", got.status)
	}
	tc.set(false, false)
	got = b.startReplay(_testDay, "144")
	if got.status != http.StatusUnprocessableEntity {
		t.Errorf("a start with the controller down = %d, want 422", got.status)
	}
	says(t, got.body, "The site controller is not answering, so the times the run stores cannot be put on its clock.")
	if len(tc.inv.runs) != runs || tc.sim.get().starts != 0 {
		t.Errorf("refused starts kept %d runs and started the simulator %d times", len(tc.inv.runs)-runs, tc.sim.get().starts)
	}
}

func TestADayThatNeverCarriesTheFleetStillReplays(t *testing.T) {
	tc, b := newReplayConsole(t)
	// Panels of 1.5 kW: the sun never reaches the fleet's 2 kW, and its
	// 11 kWh are less than the 21 kWh the fleet draws in a day at its
	// lowest.
	tc.sim.set(func(f *fakeSim) { f.pvPeakW = 1500 })
	page := b.get("/replay?day=" + _testDay)
	says(t, page.body, "Too little sun for this site",
		"On this day the panels make about 11 kWh. The GPUs need 21 kWh a day at their lowest power, so the battery drains a little more each day.",
		"Never", "The battery helps all day", "The sun never covers the whole load on this day.")
	saysNot(t, page.body, `id="start-problem"`)

	// It starts: the battery is paced to the highest sun, and there is
	// no time to be ready for the night by.
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	if got, want := tc.inv.storedSettings(), "controller.battery_until=12:00 controller.idle_after=12.5s controller.idle_release=off"; got != want {
		t.Errorf("settings during the run = %q, want %q", got, want)
	}

	// With enough sun there is no warning.
	_, b2 := newReplayConsole(t)
	saysNot(t, b2.get("/replay?day="+_testDay).body, "Too little sun")
}

func TestStartStoresTheTimesOnTheControllersClock(t *testing.T) {
	tc, b := newReplayConsole(t)
	// A controller five and a half hours ahead of the day's +03:00.
	tc.mu.Lock()
	tc.zone = "Asia/Kolkata"
	tc.mu.Unlock()
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d", got.status)
	}
	if got, want := tc.inv.storedSettings(), "controller.battery_until=09:30 controller.idle_after=12.5s controller.idle_release=off controller.ready_by=17:30"; got != want {
		t.Errorf("settings during the run = %q, want %q: 07:00 and 15:00 of the day's clock", got, want)
	}
}

func TestStartStopsAReplaySomethingElseLeftRunning(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.set(true, true)
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d", got.status)
	}
	if got := tc.sim.get(); got.stops != 1 || got.starts != 1 || got.replay.Trace != _testDay {
		t.Errorf("the simulator was stopped %d times and replays %+v", got.stops, got.replay)
	}
}

func TestRunningPageFollowsTheRun(t *testing.T) {
	tc, b := newReplayConsole(t)
	b.startReplay(_testDay, "144")

	// Before the first reading.
	page := b.get("/replay/run")
	says(t, page.body, "0 of 24 hours replayed", "Waiting for the first reading", "Nothing yet.", "Of 1.6 kW at full power")

	live := func() string {
		t.Helper()
		got := b.get("/replay/run/live")
		if got.status != http.StatusOK {
			t.Fatalf("GET /replay/run/live = %d", got.status)
		}
		return got.body
	}
	sun := func(hhmm string, day int) float64 {
		at := siteTime(t, day, hhmm)
		return testFraction(at.Hour()*3600+at.Minute()*60) * 8000
	}

	// 14:00: full sun, a full battery, every GPU at full power.
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: sun("14:00", 1), loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
	body := live()
	says(t, body,
		"The sun covers the whole load. Every GPU is at full power and the battery is full.",
		">6.93 kW<", "Until 18:00", ">100%<", ">Full<", ">1.6 kW<", "The site has stayed up so far",
		"The replay started", "Battery at 100%. Every GPU at 400 W.",
		"rack-a, GPU 0", "rack-b, GPU 1", ">Firm<", ">Flexible<", ">400 W<", "width: 100%",
	)
	// The battery's trend is taken over the last 30 site minutes.
	tc.step(tick{site: siteTime(t, 1, "15:30"), pvW: sun("15:30", 1), loadW: 2000, chargePct: 96.5, limitW: 400, rule: "supply"})
	tc.step(tick{site: siteTime(t, 1, "16:00"), pvW: sun("16:00", 1), loadW: 2000, chargePct: 95, limitW: 400, rule: "supply"})
	says(t, live(), "Every GPU is at full power and the battery is charging.", "Falling about 3 points an hour")

	// 17:05: the sun gives less than the 2,000 W of the fleet.
	tc.step(tick{site: siteTime(t, 1, "17:05"), pvW: sun("17:05", 1), loadW: 1800, chargePct: 94, limitW: 300, firmW: 400, rule: "battery_paced"})
	says(t, live(),
		"The sun covers part of the load and the battery covers the rest. WattPlane is holding the GPUs at 1.4 kW so the battery lasts until 07:00.",
		"The sun could no longer carry the load", "Flexible work slowed first. Firm work kept its power for longer.",
		"width: 75%",
	)

	// Night.
	tc.step(tick{site: siteTime(t, 1, "18:00"), loadW: 1140, chargePct: 93, limitW: 120, firmW: 250, rule: "battery_paced"})
	body = live()
	says(t, body,
		"It is night, so the site runs on the battery alone. WattPlane is holding the GPUs at 0.74 kW so the battery lasts until the sun can carry the load again, at about 07:00. Firm work keeps 250 W per GPU. Flexible work is at its lowest, 120 W.",
		">0 kW<", "Back at 06:05", "The sun went down", ">Night<",
	)
	tc.step(tick{site: siteTime(t, 1, "19:30"), loadW: 1140, chargePct: 83.5, limitW: 150, firmW: 250, rule: "battery_paced"})
	tc.step(tick{site: siteTime(t, 1, "20:00"), loadW: 1140, chargePct: 80, limitW: 150, firmW: 250, rule: "battery_paced"})
	says(t, live(), "Firm work keeps 250 W per GPU. Flexible work is at 150 W.", "Falling about 7 points an hour")

	// The site goes dark for an hour.
	tc.step(tick{site: siteTime(t, 2, "02:00"), chargePct: 15, limitW: 120, dark: true})
	body = live()
	says(t, body,
		"The battery is at its reserve and the sun is not enough, so the site is dark. It comes back when the battery is above 20%.",
		"The site went dark", "The battery reached its reserve.",
	)
	tc.step(tick{site: siteTime(t, 2, "03:00"), loadW: 880, chargePct: 21, limitW: 120, rule: "battery_paced"})
	says(t, live(), ">1 h<", "Dark for 1 h so far", "The site came back", "The battery is above its reserve again.")

	// Morning: the sun is up, then carries the load again.
	tc.step(tick{site: siteTime(t, 2, "06:10"), pvW: sun("06:10", 2), loadW: 880, chargePct: 18, limitW: 120, rule: "battery_paced"})
	says(t, live(), "The sun came up", "The battery still carries most of the load.", "Until 18:00")
	tc.step(tick{site: siteTime(t, 2, "07:30"), pvW: 2100, loadW: 1500, chargePct: 18, limitW: 250, rule: "supply"})
	says(t, live(), "The sun covers the whole load. WattPlane is bringing every GPU back to full power.")
	tc.step(tick{site: siteTime(t, 2, "07:35"), pvW: 2100, loadW: 2000, chargePct: 18, limitW: 400, rule: "supply"})
	says(t, live(), "The sun carries the load again", "Every GPU is back at full power. The battery is charging.")

	// The day's rule: the GPUs are held back for the night's energy.
	need := 9200.0 // Wh: 46% of the battery, on top of the reserve of 15 and the margin of 8.
	tc.step(tick{site: siteTime(t, 2, "10:00"), pvW: 3000, loadW: 1200, chargePct: 40, limitW: 200, rule: "night_saving", nightNeed: need})
	body = live()
	says(t, body,
		"The battery is at 40% and the night needs it at 69% by 15:00. WattPlane is holding the GPUs at 0.8 kW and leaving the rest of the sun for the battery.",
		"WattPlane started saving for the night", "The battery is at 40%. The GPUs are held back until it has enough for the night.",
	)
	tc.step(tick{site: siteTime(t, 2, "11:45"), pvW: 3000, loadW: 1200, chargePct: 65, limitW: 200, rule: "night_saving", nightNeed: need})
	tc.step(tick{site: siteTime(t, 2, "12:00"), pvW: 2100, loadW: 2000, chargePct: 70, limitW: 400, rule: "supply", nightNeed: need})
	body = live()
	says(t, body, "The battery is ready for the night", "The GPUs get what the sun can carry again.", "Rising about 20 points an hour")

	// Newest first, each once.
	order := []string{
		"The battery is ready for the night", "WattPlane started saving for the night", "The sun carries the load again",
		"The sun came up", "The site came back", "The site went dark", "The sun went down",
		"The sun could no longer carry the load", "The replay started",
	}
	at := -1
	for _, title := range order {
		if strings.Count(body, title) != 1 {
			t.Errorf("%q is on the page %d times, want once", title, strings.Count(body, title))
		}
		i := strings.Index(body, title)
		if i < at {
			t.Errorf("%q is out of order", title)
		}
		at = i
	}
}

func TestNightSavingAfterReadyByLeavesTheTimeOut(t *testing.T) {
	tc, b := newReplayConsole(t)
	b.startReplay(_testDay, "144")
	need := 4000.0
	tc.step(tick{site: siteTime(t, 1, "15:30"), pvW: 3000, loadW: 1200, chargePct: 30, limitW: 200, rule: "night_saving", nightNeed: need})
	body := b.get("/replay/run/live").body
	says(t, body, "The battery is at 30% and the night needs it at 43%. WattPlane is holding the GPUs at 0.8 kW")
	saysNot(t, body, "by 15:00")

	// The margin is the controller's own, which can come from its config
	// file: the settings do not hold that one.
	tc.mu.Lock()
	margin := 12.0
	tc.marginPct = &margin
	tc.mu.Unlock()
	says(t, b.get("/replay/run/live").body, "The battery is at 30% and the night needs it at 47%.")
}

func TestDayRules(t *testing.T) {
	fractions := make([]float64, _daySeconds/_testStep)
	for i := range fractions {
		fractions[i] = testFraction(i * _testStep)
	}
	d, ok, err := newDay(simTrace{})
	if ok || err != nil {
		t.Errorf("a trace with nothing = %v, %v, %v", d, ok, err)
	}
	s := sun{fractions: fractions}

	// At or above a quarter of the peak from 07:00 to 17:00; never at or
	// above more than the peak.
	first, last, ok := s.Carries(0.25)
	if !ok || first != 7*3600 || last != 17*3600 {
		t.Errorf("Carries(0.25) = %s to %s, %v", clock(first), clock(last), ok)
	}
	if _, _, ok := s.Carries(1.01); ok {
		t.Error("Carries(1.01) found a time")
	}

	for _, c := range []struct {
		first     int
		until     string
		untilSecs int
		ok        bool
	}{
		{7 * 3600, "07:00", 7 * 3600, true},       // On the quarter hour: that one.
		{7*3600 + 1, "07:15", 7*3600 + 900, true}, // Just after: the next.
		{7*3600 + 899, "07:15", 7*3600 + 900, true},
		{23*3600 + 2701, "", 0, false}, // Past the end of the day.
	} {
		until, at, ok := batteryUntil(c.first)
		if until != c.until || at != c.untilSecs || ok != c.ok {
			t.Errorf("batteryUntil(%d) = %q, %d, %v, want %q, %d, %v", c.first, until, at, ok, c.until, c.untilSecs, c.ok)
		}
	}
	for _, c := range []struct {
		last, until int
		ready       string
		ok          bool
	}{
		{17 * 3600, 7 * 3600, "15:00", true},
		{17*3600 - 1, 7 * 3600, "14:45", true}, // Rounded down.
		{10 * 3600, 7 * 3600, "08:00", true},   // An hour after battery_until is enough.
		{10*3600 - 1, 7 * 3600, "", false},     // Less is not.
		{3600, 0, "", false},                   // Before 02:00 there is no such time.
	} {
		ready, ok := readyBy(c.last, c.until)
		if ready != c.ready || ok != c.ok {
			t.Errorf("readyBy(%d, %d) = %q, %v, want %q, %v", c.last, c.until, ready, ok, c.ready, c.ok)
		}
	}
}

func TestSunFollowsTheRunsDays(t *testing.T) {
	tc, _ := newReplayConsole(t)
	days, err := tc.srv.days(context.Background())
	if err != nil || len(days) != 2 {
		t.Fatalf("days = %v, %v", days, err)
	}
	run := days[1]
	if run.File != _testRun || run.Days != 2 || len(run.Scales) != 3 {
		t.Fatalf("the run of two days = %+v", run)
	}
	fractions, err := tc.srv.fractions(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	s := sun{day: run, fractions: fractions}
	noon1, noon2, noon3 := s.At(siteTime(t, 1, "12:00")), s.At(siteTime(t, 2, "12:00")), s.At(siteTime(t, 3, "12:00"))
	if noon1 != 1 || noon2 != 0.5 || noon3 != 1 {
		t.Errorf("the sun at noon of days 1, 2 and 3 = %v, %v, %v, want 1, 0.5, 1", noon1, noon2, noon3)
	}
	if got := s.At(siteTime(t, 2, "03:00")); got != 0 {
		t.Errorf("the sun at 03:00 = %v", got)
	}
	if run.DayOf(siteTime(t, 1, "23:59")) != 1 || run.DayOf(siteTime(t, 2, "00:00")) != 2 {
		t.Error("a run's day does not change at midnight on the trace's clock")
	}

	for name, fields := range map[string]map[string]string{
		"days":          {"days": "0"},
		"too many days": {"days": "32"},
		"a scale":       {"day_scale_pct": "100, 120"},
		"a date":        {"date": "10 June"},
		"a step":        {"step_seconds": "7"},
	} {
		tr := simTrace{Name: "t.csv", Fields: map[string]string{
			"region": "North", "date": _testDate, "clock": _testClock, "step_seconds": "300",
		}}
		tr.Facts = &simFacts{}
		if _, ok, err := newDay(tr); !ok || err != nil {
			t.Fatalf("the trace before the change: %v, %v", ok, err)
		}
		for k, v := range fields {
			tr.Fields[k] = v
		}
		if _, _, err := newDay(tr); err == nil {
			t.Errorf("%s: newDay took %v", name, fields)
		}
	}
}

func TestWatchStopsWithItsContext(t *testing.T) {
	tc, _ := newReplayConsole(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tc.srv.Watch(ctx)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Watch did not return")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal(ctx.Err())
	}
}

// A replay stores controller.idle_after as 30 minutes of site time at its
// speed, on the controller's own clock, and never less than two ticks.
func TestIdleAfterIsThirtySiteMinutesAtTheReplaysSpeed(t *testing.T) {
	for _, tc := range []struct {
		speed float64
		poll  time.Duration
		want  time.Duration
	}{
		{72, 2 * time.Second, 25 * time.Second},
		{144, 2 * time.Second, 12500 * time.Millisecond},
		{288, 2 * time.Second, 6300 * time.Millisecond},
		// Two ticks are the least.
		{720, 2 * time.Second, 4 * time.Second},
		{288, 5 * time.Second, 10 * time.Second},
		// No tick in the settings: the controller's default of 2 s.
		{3600, 0, 4 * time.Second},
		// Real time.
		{1, 2 * time.Second, 30 * time.Minute},
	} {
		if got := idleAfter(tc.speed, tc.poll); got != tc.want {
			t.Errorf("idle_after at speed %v with a tick of %s = %s, want %s", tc.speed, tc.poll, got, tc.want)
		}
	}
}

// What a run stores for idle GPUs is put back when it ends: a value stored
// before is stored again, and one that was not stored is removed.
func TestARunPutsTheIdleSettingsBack(t *testing.T) {
	tc, b := newReplayConsole(t)
	// Stored on, and the page's switch left off: off for the run, on
	// again after it.
	tc.inv.stored[_keyIdleRelease] = "on"
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303", got.status)
	}
	if got := tc.inv.stored[_keyIdleAfter]; got != "12.5s" {
		t.Errorf("idle_after during the run = %q, want 12.5s", got)
	}
	if got := tc.inv.stored[_keyIdleRelease]; got != "off" {
		t.Errorf("idle_release during the run = %q, want off: the switch was off", got)
	}
	page := b.get("/replay/run")
	if got := b.post("/replay/stop", url.Values{"token": {b.token(page)}}); got.status != http.StatusSeeOther {
		t.Fatalf("Stop = %d, want 303", got.status)
	}
	if got, ok := tc.inv.stored[_keyIdleAfter]; ok {
		t.Errorf("idle_after after the run = %q, want none stored", got)
	}
	if got := tc.inv.stored[_keyIdleRelease]; got != "on" {
		t.Errorf("idle_release after the run = %q, want on as before", got)
	}
}
