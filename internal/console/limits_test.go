// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// realNodes is the replay fleet as real GPU servers: two servers of 200 W
// with two GPUs each of 120 to 400 W, whose default limit is 400 W. Their
// agents can set limits and are in the mode given. Each GPU enforces
// limitW, and the site controller wants wantW on it.
func realNodes(mode inventoryv1.LimitMode, limitW, wantW int64) []*inventoryv1.Node {
	nodes := replayNodes(limitW, limitW)
	for _, n := range nodes {
		n.Info.SimulatedPower, n.Info.CanSetLimits, n.Info.LimitMode = false, true, mode
		for _, g := range n.Gpus {
			g.Info.DefaultLimitMw = 400_000
			g.DesiredLimitMw = wantW * 1000
		}
	}
	return nodes
}

func (tc *testConsole) limitMode() string {
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	return tc.inv.stored[_keyLimitMode]
}

func TestRealGPUsStartInRecommendOnly(t *testing.T) {
	tc, b := newReplayConsole(t)
	nodes := realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400)
	// The controller wants less on one server's two GPUs.
	for _, g := range nodes[0].Gpus {
		g.DesiredLimitMw = 250_000
	}
	tc.nodes.set(nodes, nil)

	// Every page carries the tag, and the GPUs page the bar.
	gpus := b.get("/gpus").body
	says(t, gpus, "data-mode", ">Simulated site, real GPUs<", `data-limits="recommend"`, ">Recommend only<", "Nothing is set on these GPUs.",
		`<a href="/gpus/set-limits"`, ">Set limits<",
		">Wants<", "WattPlane wants a lower limit on 2 GPUs.", `<strong data-wants-differs style="font-weight: 600">250 W</strong>`,
		`<span style="color: var(--muted)">400 W</span>`)
	saysNot(t, gpus, "Lowest in the last replay", "Simulation", "Stop setting limits")
	// The part that reloads carries the bar too.
	says(t, b.get("/gpus/live").body, `data-limits="recommend"`, ">Wants<")

	// Nothing to change.
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400), nil)
	says(t, b.get("/gpus").body, "WattPlane wants no change.")

	// No replay starts while nothing is set.
	replay := b.get("/replay")
	says(t, replay.body, "data-gate", _recommendedOnly, `<a href="/gpus/set-limits"`, ">Real time<")
	saysNot(t, replay.body, "Start replay")
	if got := b.startReplay(_testDay, "144"); got.status == http.StatusSeeOther || !strings.Contains(got.body, _recommendedOnly) {
		t.Errorf("Start replay in Recommend only = %d, want it refused with %q", got.status, _recommendedOnly)
	}
	if tc.srv.live() != nil {
		t.Error("a replay started on GPUs that set no limit")
	}
}

func TestSetLimitsIsTheOnlyWayIn(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 300), nil)

	page := b.get("/gpus/set-limits")
	says(t, page.body, "<title>WattPlane Console: Set limits</title>", ">Set limits on 4 GPUs<",
		"WattPlane will change the power limit of these GPUs. It never stops or moves your work.",
		">Servers<", ">rack-a, rack-b<", ">GPUs<", ">4 × Test GPU<", ">Limit range<", ">120 to 400 W each<",
		">If WattPlane stops<", ">Every GPU falls to 120 W<", ">To undo<", ">Stop setting limits, then Back to default limits<",
		`<a href="/gpus" `, ">Keep Recommend only<", `<a href="/gpus" style="display: inline-flex; align-items: center; min-height: 24px">GPUs</a>`)
	if got := tc.limitMode(); got != "" {
		t.Fatalf("opening the page stored %q", got)
	}
	// The safe limit is the one Settings shows.
	tc.inv.mu.Lock()
	tc.inv.stored[_keySafeLimit] = "150"
	tc.inv.mu.Unlock()
	says(t, b.get("/gpus/set-limits").body, ">Every GPU falls to 150 W<")

	a := b.post("/gpus/set-limits", url.Values{"token": {b.token(page)}})
	if a.status != http.StatusSeeOther || a.location != "/gpus" {
		t.Fatalf("Set limits = %d to %q, want 303 to /gpus", a.status, a.location)
	}
	if got := tc.limitMode(); got != _limitAutonomous {
		t.Fatalf("Set limits stored %q, want autonomous", got)
	}
	// The GPUs page says so at once, before the agents report the mode.
	gpus := b.get("/gpus").body
	says(t, gpus, `data-limits="setting"`, ">Setting limits<", "WattPlane sets the limit of 4 GPUs.",
		`<a href="/gpus/stop-limits"`, ">Stop setting limits<", "Lowest in the last replay")
	saysNot(t, gpus, ">Wants<", "Nothing is set")
	// And a replay may start.
	replay := b.get("/replay").body
	says(t, replay, "Start replay")
	saysNot(t, replay, "data-gate")
}

func TestSetLimitsWithNoServerThatCan(t *testing.T) {
	tc, b := newReplayConsole(t)
	nodes := realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 300)
	for _, n := range nodes {
		n.Info.CanSetLimits = false
	}
	tc.nodes.set(nodes, nil)
	page := b.get("/gpus/set-limits")
	says(t, page.body, "No server can set limits. The agents run without NVML.")
	saysNot(t, page.body, `action="/gpus/set-limits"`, "WattPlane will change")
	if a := b.post("/gpus/set-limits", url.Values{"token": {b.token(page)}}); a.status == http.StatusSeeOther || tc.limitMode() != "" {
		t.Errorf("Set limits with no server that can = %d, stored %q", a.status, tc.limitMode())
	}
	says(t, b.get("/gpus/add").body, ">Cannot set limits<")

	// Simulated GPUs have no such page.
	tc.nodes.set(replayNodes(400, 400), nil)
	for _, path := range []string{"/gpus/set-limits", "/gpus/stop-limits"} {
		if a := b.get(path); a.status != http.StatusSeeOther || a.location != "/gpus" {
			t.Errorf("GET %s in Simulation = %d to %q, want 303 to /gpus", path, a.status, a.location)
		}
	}
	saysNot(t, b.get("/gpus").body, "data-limits", ">Wants<")
}

func TestStopSettingLimits(t *testing.T) {
	tc, b := newReplayConsole(t)
	// An EV charging site of 5 kW with chargers that peak at 3.5 kW: 1.5
	// kW is left, and the servers at default limits draw 2 kW.
	tc.sharedSite("5000", "3500")
	tc.inv.mu.Lock()
	tc.inv.stored[_keyLimitMode] = _limitAutonomous
	tc.inv.mu.Unlock()
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 250, 250), nil)

	page := b.get("/gpus/stop-limits")
	says(t, page.body, "<title>WattPlane Console: Stop setting limits</title>",
		`data-choice="leave" aria-current="true"`, ">Leave limits as they are<", ">Each GPU keeps the limit it has now.<",
		`data-choice="default" style`, ">Back to default limits<", ">Each GPU returns to 400 W.<",
		`name="choice" value="leave"`, ">Cancel<")
	saysNot(t, page.body, "data-warning")

	second := b.get("/gpus/stop-limits?choice=default")
	says(t, second.body, `data-choice="default" aria-current="true"`, `name="choice" value="default"`, "data-warning",
		"At default limits the GPUs and servers can draw 2 kW. At charger peak this site has 1.5 kW for them.")

	// While a replay runs nothing is stored.
	tc.set(true, true)
	running := b.get("/gpus/stop-limits?choice=default")
	says(t, running.body, "data-running", "A replay is running. Stop it first.")
	saysNot(t, running.body, `<button type="submit" style="display: inline-flex; align-items: center; justify-content: center; min-height: 36px`)
	if a := b.post("/gpus/stop-limits", url.Values{"token": {b.token(second)}, "choice": {"default"}}); a.status != http.StatusConflict || tc.limitMode() != _limitAutonomous {
		t.Fatalf("Stop setting limits during a replay = %d, stored %q; want 409 and autonomous", a.status, tc.limitMode())
	}
	tc.set(true, false)

	// "Back to default limits" stores restore.
	a := b.post("/gpus/stop-limits", url.Values{"token": {b.token(second)}, "choice": {"default"}})
	if a.status != http.StatusSeeOther || a.location != "/gpus" || tc.limitMode() != _limitRestore {
		t.Fatalf("Back to default limits = %d to %q, stored %q", a.status, a.location, tc.limitMode())
	}
	gpus := b.get("/gpus").body
	says(t, gpus, `data-limits="recommend"`, ">Recommend only<", "Putting 4 GPUs back to their default limit.")
	saysNot(t, gpus, `href="/gpus/set-limits"`, `href="/gpus/stop-limits"`)

	// The agents have not taken the mode: the console waits.
	ctx := context.Background()
	tc.srv.Tick(ctx)
	// They have, and three GPUs are back.
	nodes := realNodes(inventoryv1.LimitMode_LIMIT_MODE_RESTORE, 400, 250)
	nodes[1].Gpus[1].Sample.EnforcedLimitMw = 250_000
	tc.nodes.set(nodes, nil)
	tc.srv.Tick(ctx)
	if got := tc.limitMode(); got != _limitRestore {
		t.Fatalf("with one GPU still below its default the console stored %q", got)
	}
	says(t, b.get("/gpus").body, "Putting 1 GPU back to its default limit.")
	// Every GPU is at its default: the agents are left in recommend
	// mode, with no browser open.
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RESTORE, 400, 250), nil)
	tc.srv.Tick(ctx)
	if got := tc.limitMode(); got != _limitRecommend {
		t.Fatalf("with every GPU at its default the console stored %q, want recommend", got)
	}
	says(t, b.get("/gpus").body, "Nothing is set on these GPUs.", ">Set limits<")

	// "Leave limits as they are" stores recommend at once.
	tc.inv.mu.Lock()
	tc.inv.stored[_keyLimitMode] = _limitAutonomous
	tc.inv.mu.Unlock()
	page = b.get("/gpus/stop-limits")
	if a := b.post("/gpus/stop-limits", url.Values{"token": {b.token(page)}, "choice": {"leave"}}); a.status != http.StatusSeeOther || tc.limitMode() != _limitRecommend {
		t.Fatalf("Leave limits as they are = %d, stored %q", a.status, tc.limitMode())
	}
}

func TestTheDefaultsWarningNamesThePlace(t *testing.T) {
	f := newFleet(realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 250, 250))
	rack, _ := placeNamed(_placeRack)
	room, _ := placeNamed(_placeRoom)
	solar, _ := placeNamed(_placeSolar)
	for _, tcase := range []struct {
		name string
		site siteSettings
		want string
	}{
		{"a rack that gives less", siteSettings{Kind: _kindGrid, Place: rack, ConnectionLimitW: 1500}, "At default limits the GPUs and servers can draw 2 kW. The rack gives them 1.5 kW."},
		{"a breaker that gives less", siteSettings{Kind: _kindGrid, Place: room, ConnectionLimitW: 1800}, "At default limits the GPUs and servers can draw 2 kW. The breaker gives them 1.8 kW."},
		{"a rack that gives enough", siteSettings{Kind: _kindGrid, Place: rack, ConnectionLimitW: 2000}, ""},
		{"a solar site", siteSettings{Kind: _kindSolar, Place: solar}, ""},
	} {
		if got := defaultsWarning(f, tcase.site); got != tcase.want {
			t.Errorf("%s: %q, want %q", tcase.name, got, tcase.want)
		}
	}
	// GPUs of two defaults have no one number to name.
	nodes := realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 250, 250)
	nodes[0].Gpus[0].Info.DefaultLimitMw = 300_000
	if got := newFleet(nodes).defaultsLine(); got != "Each GPU returns to its default limit." {
		t.Errorf("two defaults: %q", got)
	}
}

func TestSimulatedAndRealServersTogetherAreRefused(t *testing.T) {
	tc, b := newReplayConsole(t)
	nodes := realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 400, 400)
	nodes[1].Info.SimulatedPower = true
	tc.nodes.set(nodes, nil)
	sites := b.get("/sites").body
	says(t, sites, "data-mixed", "Simulated and real GPU servers are connected. Remove one kind.")
	saysNot(t, sites, "Sites share", "data-mode", "data-strip")
	says(t, b.get("/replay").body, "data-gate", _mixedServers)
	if got := b.startReplay(_testDay, "144"); got.status == http.StatusSeeOther || tc.srv.live() != nil {
		t.Errorf("Start replay with servers of both kinds = %d, want it refused", got.status)
	}
}

func TestGetStarted(t *testing.T) {
	tc := newTestConsole(t)
	tc.inv.mu.Lock()
	tc.inv.sites = nil
	tc.inv.mu.Unlock()
	tc.nodes.set(nil, nil)
	b := tc.signedIn()
	page := b.get("/sites")
	if page.status != http.StatusOK {
		t.Fatalf("GET /sites with no site and no server = %d to %q", page.status, page.location)
	}
	says(t, page.body, "<title>WattPlane Console: Get started</title>", ">Get started<",
		`data-start="simulation"`, ">Simulation<", "Simulated GPUs on a laptop. Nothing real is touched.",
		"From the repository", "make kind-up\nmake console", `<a href="https://docs.example/README.md"`, "Quick start",
		`data-start="real"`, ">Real GPUs<", "Your own GPU servers. Starts in Recommend only.",
		`<a href="/gpus/add"`, ">Add your GPU servers<", "No GPU server is connected yet.")
	saysNot(t, page.body, "New site", "data-mode")

	// "Add your GPU servers" opens with no site, and leads on to New site.
	add := b.get("/gpus/add")
	if add.status != http.StatusOK {
		t.Fatalf("GET /gpus/add with no site = %d to %q", add.status, add.location)
	}
	says(t, add.body, "Add your GPU servers", "Waiting for the first server")
	// A server is known: the way on is New site.
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND, 400, 400), nil)
	says(t, b.get("/gpus/add").body, `href="/sites/new"`, ">Continue<", ">Real GPUs<", "Starts in Recommend only.", ">Recommend only<",
		"helm uninstall", "Every GPU goes back to its default limit.")
	if a := b.get("/sites"); a.status != http.StatusOK || !strings.Contains(a.body, "No site yet.") || strings.Contains(a.body, "Get started") {
		t.Errorf("/sites with a server and no site = %d to %q, want the Sites page with \"No site yet.\"", a.status, a.location)
	}
}

func TestTheCheckLineOfAFixedLimit(t *testing.T) {
	// 4 GPUs of 120 to 400 W on two servers of 200 W: 0.9 to 2 kW.
	f := newFleet(replayNodes(400, 400))
	for _, tcase := range []struct {
		name string
		form siteForm
		want string
		warn bool
	}{
		{"a rack between", siteForm{Place: _placeRack, Rack: "1.5"}, "4 GPUs and their servers draw 0.9 to 2 kW. The rack gives them 1.5 kW.", false},
		{"a rack below the lowest", siteForm{Place: _placeRack, Rack: "0.5"}, "The rack gives only 0.5 kW. The GPUs need 0.9 kW at their lowest.", false},
		{"a rack that never holds", siteForm{Place: _placeRack, Rack: "3"}, "Your GPUs draw at most 2 kW, so the rack never holds them back.", true},
		{"a room", siteForm{Place: _placeRoom, Amps: "8", Volts: "230", Share: "80", Supply: _supplySingle}, "4 GPUs and their servers draw 0.9 to 2 kW. The breaker gives them 1.5 kW.", false},
		{"a venue that never holds", siteForm{Place: _placeVenue, Amps: "32", Volts: "400", Share: "80", Supply: _supplyThree}, "Your GPUs draw at most 2 kW, so the breaker never holds them back.", true},
		{"a rack with no number", siteForm{Place: _placeRack}, "", false},
	} {
		form := tcase.form
		form.Fleet = f
		// A limit below the lowest is an error, not a warning.
		if got := form.Check(); got.Text != tcase.want || got.Warn != tcase.warn || got.Error != strings.Contains(tcase.name, "below the lowest") {
			t.Errorf("%s: %q (warn %v), want %q (warn %v)", tcase.name, got.Text, got.Warn, tcase.want, tcase.warn)
		}
	}
}

// A run keeps what it was replayed on, and each Compare card prints the
// run's own line, whatever the servers are now.
func TestEachCompareCardHasItsRunLine(t *testing.T) {
	tc, b := garage(t)
	first := tc.garageReplay(b, _testLoadDay, 1, nil)
	if fl := first.GetFleet(); fl.GetGpuMode() != inventoryv1.RunGpuMode_RUN_GPU_MODE_SIMULATION || len(fl.GetGpuModels()) != 1 ||
		fl.GetGpuModels()[0].GetModel() != "Test GPU" || fl.GetGpuModels()[0].GetCount() != 4 {
		t.Fatalf("the run kept %v, want Simulation and 4 Test GPUs", fl)
	}
	tc.garageReplay(b, _testLoadDay, 1, nil)
	// The servers are real ones by now: the cards still say what each
	// run was.
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 400, 400), nil)
	body := b.get("/results/compare").body
	if n := strings.Count(body, "data-run-line"); n != 2 {
		t.Errorf("the page has %d run lines, want one on each card", n)
	}
	if n := strings.Count(body, ">4 × Test GPU. One day replayed in 10 min.<"); n != 2 {
		t.Errorf("%d cards name the GPUs and the speed, want 2", n)
	}
	if n := strings.Count(body, "data-run-tag"); n != 2 || strings.Count(body, ">Simulation</span><span>4 ×") != 2 {
		t.Errorf("%d cards have a tag, want 2 that say Simulation", n)
	}
	says(t, b.get("/results").body, "data-run-line", ">Simulation<", "4 × Test GPU. One day replayed in 10 min.")
}

// Agents with the test switch report simulated GPUs as real. The pages
// then say so wherever they say "Real GPUs", and a run made then keeps
// it in its line.
func TestTheTestSwitchShows(t *testing.T) {
	tc, b := garage(t)
	nodes := realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 400, 400)
	for _, n := range nodes {
		n.Info.TestSwitch = true
	}
	tc.nodes.set(nodes, nil)

	// The tag of the side menu's box follows the open site, a simulated
	// one. The strip on Sites and the tag on Add your GPU servers say
	// what the GPUs are.
	for _, path := range []string{"/gpus", "/replay"} {
		page := b.get(path).body
		says(t, page, ">Simulated site, real GPUs (test switch)<")
		saysNot(t, page, ">Real GPUs<", ">Simulated site, real GPUs<", ">Simulation<")
	}
	for _, path := range []string{"/sites", "/gpus/add"} {
		page := b.get(path).body
		says(t, page, ">Real GPUs (test switch)<")
		saysNot(t, page, ">Real GPUs<", ">Simulation<")
	}

	run := tc.garageReplay(b, _testLoadDay, 1, nil)
	if got := run.GetFleet().GetGpuMode(); got != inventoryv1.RunGpuMode_RUN_GPU_MODE_REAL_TEST_SWITCH {
		t.Fatalf("the run kept %v, want real GPUs by the test switch", got)
	}
	// The replay's steps put the fake's servers back: set them again.
	tc.nodes.set(nodes, nil)
	tc.garageReplay(b, _testLoadDay, 1, nil)
	// The servers are simulated ones by now: the run lines still say
	// what each run was made on.
	tc.nodes.set(replayNodes(400, 400), nil)
	results := b.get("/results").body
	says(t, results, "data-run-line", ">Real GPUs (test switch), recorded day<", "4 × Test GPU.")
	saysNot(t, results, ">Real GPUs, recorded day<")
	compare := b.get("/results/compare").body
	if n := strings.Count(compare, ">Real GPUs (test switch), recorded day</span>"); n != 2 {
		t.Errorf("%d Compare cards say the test switch, want 2", n)
	}

	// Without the switch the same servers are plain real GPUs.
	tc.nodes.set(realNodes(inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, 400, 400), nil)
	page := b.get("/gpus").body
	says(t, page, ">Simulated site, real GPUs<")
	saysNot(t, page, "test switch")
}
