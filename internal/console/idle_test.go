package console

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

func TestGPUsPageShowsUseAndIdleGPUs(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()

	// One GPU does no work and has given up its power, one has only just
	// stopped working.
	nodes := testNodes()
	nodes[0].Gpus[1].Sample.UtilizationPct = 0
	nodes[0].Gpus[1].Sample.EnforcedLimitMw = 120_000
	nodes[1].Gpus[0].Sample.UtilizationPct = 3.4
	nodes[1].Gpus[1].Sample.UtilizationPct = 72.4
	tc.nodes.set(nodes, nil)
	tc.mu.Lock()
	tc.idle = []map[string]any{
		{"uuid": nodes[0].Gpus[1].Info.Uuid, "idle_since": tc.clock.Now().Add(-100 * time.Minute), "released": true},
		{"uuid": nodes[1].Gpus[0].Info.Uuid, "idle_since": tc.clock.Now().Add(-20 * time.Second), "released": false},
	}
	tc.mu.Unlock()
	want := []string{
		"GPU Work running Class Use now State Limit now Lowest in the last replay",
		"rack-a 2 × Test GPU, 120 to 400 W each",
		"GPU 0 jobs/serve-1 Firm 0% Idle for 1 h 40 min Released 120 W –",
		"GPU 1 jobs/batch-1 Flexible 100% Working 400 W –",
		"rack-b 2 × Test GPU, 120 to 400 W each",
		"GPU 0 jobs/serve-2 Firm 3% Idle 400 W –",
		"GPU 1 No work Flexible 72% Working 400 W –",
	}
	if got := rows(b.get("/gpus").body); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// A controller that does not answer: idle is what the use says, with
	// no time and nothing released.
	tc.set(false, false)
	got := rows(b.get("/gpus/live").body)
	if got[2] != "GPU 0 jobs/serve-1 Firm 0% Idle 120 W –" || got[5] != "GPU 0 jobs/serve-2 Firm 3% Idle 400 W –" {
		t.Errorf("with no controller: %q and %q", got[2], got[5])
	}
}

func TestReplayPageHasTheIdleReleaseSwitch(t *testing.T) {
	tc, b := newReplayConsole(t)
	page := b.get("/replay?day=" + url.QueryEscape(_testDay) + "&speed=144")
	says(t, page.body, "Release power from idle GPUs", `name="idle_release" value="on" aria-describedby`,
		"Its own energy does not go down.")
	// It opens as the setting is stored.
	tc.inv.stored[_keyIdleRelease] = "on"
	says(t, b.get("/replay?day="+url.QueryEscape(_testDay)+"&speed=144").body, `name="idle_release" value="on" checked`)
}

// idleStep is a tick of the replay fleet in which rack-a's flexible GPU
// has the use given, with a decision of the controller about that GPU if
// reason names one.
func idleStep(tc *testConsole, tk tick, usePct float64, reason string, oldW, newW int64) {
	tc.t.Helper()
	nodes := replayNodes(tk.limitW, tk.limitW)
	g := nodes[0].Gpus[1]
	g.Sample.UtilizationPct = usePct
	tc.nodes.set(nodes, nil)
	tc.inv.record(tk)
	if reason != "" {
		tc.inv.mu.Lock()
		tc.inv.decisions = append(tc.inv.decisions, &inventoryv1.Decision{
			Id: tc.inv.id(), DecidedAt: timestamppb.New(tc.clock.Now()), NodeName: "rack-a", GpuUuid: g.Info.Uuid,
			OldLimitMw: oldW * 1000, NewLimitMw: newW * 1000, Reason: reason,
			SupplyReadingId: tc.inv.readings[len(tc.inv.readings)-1].GetId(),
		})
		tc.inv.mu.Unlock()
	}
	tc.sim.set(func(f *fakeSim) { f.siteTime, f.pvW, f.chargePct = tk.site, tk.pvW, tk.chargePct })
	tc.clock.Advance(2 * time.Second)
	tc.srv.Tick(tc.t.Context())
}

func TestARunWithAnIdleGPU(t *testing.T) {
	tc, b := newReplayConsole(t)
	page := b.get("/replay?day=" + url.QueryEscape(_testDay) + "&speed=144")
	got := b.post("/replay/start", url.Values{"token": {b.token(page)}, "day": {_testDay}, "speed": {"144"}, "idle_release": {"on"}})
	if got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303", got.status)
	}
	if got := tc.inv.stored[_keyIdleRelease]; got != "on" {
		t.Errorf("idle_release during the run = %q, want on: the switch was on", got)
	}

	idleStep(tc, tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"}, 100, "", 0, 0)
	idleStep(tc, tick{site: siteTime(t, 1, "18:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"}, 0, "idle_release", 400, 120)
	idleStep(tc, tick{site: siteTime(t, 1, "22:00"), loadW: 1200, chargePct: 80, limitW: 200, rule: "battery_paced"}, 0, "", 0, 0)
	idleStep(tc, tick{site: siteTime(t, 2, "02:00"), loadW: 1200, chargePct: 50, limitW: 200, rule: "battery_paced"}, 100, "idle_wake", 120, 200)

	// The log says when the GPU gave up its power and when it woke, each
	// at its own site time among the other lines.
	run := b.get("/replay/run").body
	says(t, run,
		"An idle GPU was released",
		"batch-rack-a has done no work for 30 minutes. Its GPU&#39;s limit is down to 120 W, and the power it held went to working GPUs.",
		"A released GPU went back to work",
		"batch-rack-a is working again. Its GPU&#39;s limit is back up to 200 W.")
	woke, released, started := strings.Index(run, "went back to work"), strings.Index(run, "An idle GPU was released"), strings.Index(run, "The replay started")
	if woke > released || released > started {
		t.Errorf("the log's lines are not newest first: woke at %d, released at %d, started at %d", woke, released, started)
	}

	idleStep(tc, tick{site: siteTime(t, 2, "14:00"), pvW: 2100, loadW: 2000, chargePct: 97, limitW: 400, rule: "supply"}, 100, "", 0, 0)
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}
	if got := tc.inv.stored[_keyIdleRelease]; got != "" {
		t.Errorf("idle_release after the run = %q, want none stored as before", got)
	}

	// The result: where the energy went, and no fixed-limit comparison.
	over := b.get("/").body
	says(t, over,
		"Where the energy went", "Idle GPU-hours", "data-idle-gpu-hours",
		"jobs/batch-rack-a", "jobs/serve-rack-a",
		"an idle GPU draws its idle power whatever its limit, so lowering its limit saves no energy on that GPU.",
		"Not compared with a fixed limit: this run had idle GPUs.")
	// No panel beside the chart: the Energy card says why.
	saysNot(t, over, "data-ways", "Against a fixed limit", "The fixed-limit comparison assumes", "Best fixed limit", "Full power", "three ways", "best fixed limit", "At full power", "The two fixed limits")
}

// A replay does not start while no GPU does any work: it would only show
// GPUs at their idle power. One working GPU is enough.
func TestAReplayDoesNotStartWhileNoGPUWorks(t *testing.T) {
	tc, b := newReplayConsole(t)
	const refusal = "No GPU is working: no GPU with a pod reports use of 5% or more, so the replay would only show GPUs at their idle power. Start work on the GPUs, then start the replay."

	// Every GPU is below the controller's idle_below of 5%.
	nodes := replayNodes(400, 400)
	for _, n := range nodes {
		for _, g := range n.Gpus {
			g.Sample.UtilizationPct = 4.9
		}
	}
	tc.nodes.set(nodes, nil)
	got := b.startReplay(_testDay, "144")
	if got.status != http.StatusUnprocessableEntity {
		t.Fatalf("Start replay with every GPU idle = %d, want 422", got.status)
	}
	says(t, got.body, refusal, "Start replay")
	if tc.srv.live() != nil || len(tc.inv.runs) != 0 || tc.sim.replay != nil {
		t.Error("a refused start left a run behind")
	}

	// A busy GPU with no pod is not work either.
	nodes = replayNodes(400, 400)
	for _, n := range nodes {
		for _, g := range n.Gpus {
			g.Sample.PodName, g.Sample.PodNamespace = "", ""
		}
	}
	tc.nodes.set(nodes, nil)
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusUnprocessableEntity {
		t.Fatalf("Start replay with no pod on any GPU = %d, want 422", got.status)
	} else {
		says(t, got.body, refusal)
	}

	// One GPU at the threshold: the run starts, idle GPUs and all.
	nodes = replayNodes(400, 400)
	for _, n := range nodes {
		for _, g := range n.Gpus {
			g.Sample.UtilizationPct = 0
		}
	}
	nodes[1].Gpus[0].Sample.UtilizationPct = 5
	tc.nodes.set(nodes, nil)
	if got := b.startReplay(_testDay, "144"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay with one working GPU = %d, want 303: %s", got.status, got.body)
	}
}
