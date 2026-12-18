package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// fakeBudgets is the inventory manager's BudgetService as the console
// calls it: the budgets go into the fake inventory.
type fakeBudgets struct {
	inv *fakeInventory
	// sets is the SetBudget requests and clears the count of ClearBudget
	// calls. err fails SetBudget.
	sets   []*inventoryv1.SetBudgetRequest
	clears int
	err    error
}

func (f *fakeBudgets) SetBudget(_ context.Context, in *inventoryv1.SetBudgetRequest, _ ...grpc.CallOption) (*inventoryv1.SetBudgetResponse, error) {
	f.inv.mu.Lock()
	defer f.inv.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	now := f.inv.now()
	f.sets = append(f.sets, in)
	if n := len(f.inv.budgets); n > 0 && f.inv.budgets[n-1].GetReplacedAt() == nil {
		f.inv.budgets[n-1].ReplacedAt = timestamppb.New(now)
	}
	b := &inventoryv1.OutsideBudget{
		Id: f.inv.id(), BudgetMw: in.GetBudgetMw(), Source: in.GetSource(), ReceivedAt: timestamppb.New(now),
		ValidUntil: timestamppb.New(now.Add(in.GetValidFor().AsDuration())),
	}
	f.inv.budgets = append(f.inv.budgets, b)
	return &inventoryv1.SetBudgetResponse{Budget: b}, nil
}

func (f *fakeBudgets) ClearBudget(context.Context, *inventoryv1.ClearBudgetRequest, ...grpc.CallOption) (*inventoryv1.ClearBudgetResponse, error) {
	f.inv.mu.Lock()
	defer f.inv.mu.Unlock()
	f.clears++
	if n := len(f.inv.budgets); n > 0 && f.inv.budgets[n-1].GetClearedAt() == nil {
		f.inv.budgets[n-1].ClearedAt = timestamppb.New(f.inv.now())
	}
	return &inventoryv1.ClearBudgetResponse{}, nil
}

// budgetClient is the budget service the test's console is started with:
// none for a console without the budget token.
func (tc *testConsole) budgetClient() Budgets {
	if tc.noBudgetToken {
		return nil
	}
	if tc.budgets == nil {
		tc.budgets = &fakeBudgets{inv: tc.inv}
	}
	return tc.budgets
}

// budgetStep is a tick of the replay fleet, gap of real time after the one
// before: the GPUs enforce the tick's limits, the reading is stored with
// the budget from outside in force, if any, and the console looks at the
// run.
func (tc *testConsole) budgetStep(tk tick, gap time.Duration) {
	tc.t.Helper()
	tc.clock.Advance(gap)
	firmW := tk.firmW
	if firmW == 0 {
		firmW = tk.limitW
	}
	tc.nodes.set(replayNodes(firmW, tk.limitW), nil)
	tc.inv.record(tk)
	tc.inv.mu.Lock()
	if n := len(tc.inv.budgets); n > 0 {
		b, now := tc.inv.budgets[n-1], tc.clock.Now()
		if b.GetClearedAt() == nil && b.GetValidUntil().AsTime().After(now) {
			r := tc.inv.readings[len(tc.inv.readings)-1]
			r.OutsideBudgetId, r.OutsideBudgetMw = &b.Id, &b.BudgetMw
		}
	}
	tc.inv.mu.Unlock()
	tc.sim.set(func(f *fakeSim) { f.siteTime, f.pvW, f.chargePct = tk.site, tk.pvW, tk.chargePct })
	tc.srv.Tick(tc.t.Context())
}

// decide stores the controller's decisions on the last reading: every
// GPU's limit goes from oldW to the limits of its class.
func (tc *testConsole) decide(reason string, oldW, firmW, flexibleW int64) {
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	reading := tc.inv.readings[len(tc.inv.readings)-1]
	for _, n := range replayNodes(firmW, flexibleW) {
		for _, g := range n.GetGpus() {
			tc.inv.decisions = append(tc.inv.decisions, &inventoryv1.Decision{
				Id: tc.inv.id(), DecidedAt: reading.GetRecordedAt(), NodeName: n.GetInfo().GetName(), GpuUuid: g.GetInfo().GetUuid(),
				OldLimitMw: oldW * 1000, NewLimitMw: g.GetSample().GetEnforcedLimitMw(), Reason: reason,
				SupplyReadingId: reading.GetId(),
			})
		}
	}
}

// budgetFields is the Replay page's form with the budget switch on.
func budgetFields(b *browser, from, to, w string) url.Values {
	page := b.get("/replay?day=" + url.QueryEscape(_testDay) + "&speed=144")
	return url.Values{
		"token": {b.token(page)}, "day": {_testDay}, "speed": {"144"},
		"budget": {"on"}, "budget_from": {from}, "budget_to": {to}, "budget_w": {w},
	}
}

func TestReplayPageHasTheBudgetSwitch(t *testing.T) {
	tc, b := newReplayConsole(t)
	page := b.get("/replay?day=" + url.QueryEscape(_testDay) + "&speed=144").body
	says(t, page, "Apply a budget from outside", `name="budget" value="on" aria-describedby`,
		`name="budget_from" value="09:00"`, `name="budget_to" value="12:00"`, `name="budget_w" value="2000"`)
	// It comes under the idle switch.
	if strings.Index(page, "Apply a budget from outside") < strings.Index(page, "Release power from idle GPUs") {
		t.Error("the budget switch is above the idle one")
	}

	// A "to" at or before "from" is refused, and so is a field that does
	// not read. The form comes back as it was filled in.
	for name, f := range map[string][3]string{
		"to before from":   {"14:00", "11:00", "2000"},
		"to equal to from": {"11:00", "11:00", "2000"},
		"no from":          {"", "14:00", "2000"},
		"to past midnight": {"11:00", "25:00", "2000"},
		"watts below zero": {"09:00", "12:00", "-5"},
		"watts not there":  {"09:00", "12:00", ""},
	} {
		got := b.post("/replay/start", budgetFields(b, f[0], f[1], f[2]))
		if got.status != http.StatusUnprocessableEntity {
			t.Errorf("%s: Start replay = %d, want 422", name, got.status)
			continue
		}
		says(t, got.body, "The budget&#39;s", `name="budget" value="on" checked`, `name="budget_w" value="`+f[2]+`"`)
	}
	// The run ends at 14:00. A budget in force in its last hour is refused:
	// the result would not show the limits rising again.
	for name, f := range map[string][2]string{
		"to the end of the run":    {"11:00", "14:00"},
		"into the last hour":       {"12:00", "13:01"},
		"across the end":           {"13:30", "15:00"},
		"inside the last hour":     {"13:10", "13:50"},
		"the whole day":            {"00:00", "23:59"},
		"from just before the end": {"13:59", "18:00"},
	} {
		got := b.post("/replay/start", budgetFields(b, f[0], f[1], "2000"))
		if got.status != http.StatusUnprocessableEntity {
			t.Errorf("%s: Start replay = %d, want 422", name, got.status)
			continue
		}
		says(t, got.body, "The replay ends at 14:00, and the result should show the limits rising again after the budget. End the budget by 13:00, or start it at 14:00 or later.",
			`name="budget" value="on" checked`, `name="budget_from" value="`+f[0]+`"`)
	}
	if tc.srv.live() != nil || len(tc.inv.runs) != 0 {
		t.Error("a refused start left a run behind")
	}
	// One that ends an hour before the end, or starts with the run, is
	// taken.
	for _, f := range [][2]string{{"10:00", "13:00"}, {"14:00", "18:00"}} {
		if w, err := (budgetForm{On: true, From: f[0], To: f[1], Watts: "2000"}).window(); err != nil || w == nil {
			t.Errorf("a budget from %s to %s is refused: %v", f[0], f[1], err)
		}
	}

	// A console without the budget token says so, and starts no run with
	// a budget.
	tc.noBudgetToken = true
	tc.start()
	b = tc.signedIn()
	page = b.get("/replay?day=" + url.QueryEscape(_testDay) + "&speed=144").body
	says(t, page, "The console was started without the budget token", `name="budget" value="on" disabled`)
	saysNot(t, page, `name="budget_from"`)
	if got := b.post("/replay/start", budgetFields(b, "09:00", "12:00", "2000")); got.status != http.StatusUnprocessableEntity {
		t.Errorf("Start replay with a budget and no token = %d, want 422", got.status)
	}
	if len(tc.inv.runs) != 0 {
		t.Error("a console without the budget token started a run with a budget")
	}
}

func TestARunWithABudgetFromOutside(t *testing.T) {
	tc, b := newReplayConsole(t)
	if got := b.post("/replay/start", budgetFields(b, "10:00", "12:00", "1000")); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303: %s", got.status, got.body)
	}
	run := tc.inv.lastRun()
	if w := run.GetOutsideBudget(); w.GetFromSeconds() != 10*3600 || w.GetToSeconds() != 12*3600 || w.GetBudgetMw() != 1_000_000 {
		t.Fatalf("the run's budget = %v", w)
	}

	// Outside its hours the console hands nothing in.
	tc.budgetStep(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"}, 0)
	tc.budgetStep(tick{site: siteTime(t, 1, "22:00"), loadW: 1200, chargePct: 80, limitW: 200, rule: "battery_paced"}, 2*time.Second)
	tc.budgetStep(tick{site: siteTime(t, 2, "06:00"), loadW: 1200, chargePct: 50, limitW: 200, rule: "battery_paced"}, 2*time.Second)
	if n := len(tc.budgets.sets); n != 0 {
		t.Fatalf("%d budgets handed in before 10:00", n)
	}
	saysNot(t, b.get("/replay/run").body, "Budget from outside", "A budget from outside arrived")

	// At 10:00 it hands the budget in, to end at 12:00 on the site's
	// clock: two site hours at 144 site seconds a second are 50 seconds.
	tc.budgetStep(tick{site: siteTime(t, 2, "10:00"), pvW: 2100, loadW: 2000, chargePct: 70, limitW: 400, rule: "supply"}, 2*time.Second)
	if n := len(tc.budgets.sets); n != 1 {
		t.Fatalf("%d budgets handed in at 10:00, want 1", n)
	}
	set := tc.budgets.sets[0]
	if set.GetBudgetMw() != 1_000_000 || set.GetValidFor().AsDuration() != 50*time.Second || set.GetSource() != "replay" {
		t.Errorf("SetBudget = %v, want 1,000 W for 50 s from replay", set)
	}

	// The next readings carry it. It is handed in once.
	half := 12500 * time.Millisecond // 30 site minutes
	tc.budgetStep(tick{site: siteTime(t, 2, "10:30"), pvW: 2100, loadW: 940, chargePct: 75, firmW: 150, limitW: 120, rule: "outside"}, half)
	tc.decide("outside_budget", 400, 150, 120)
	tc.inv.mu.Lock()
	tc.inv.budgets[0].FirstMetAt = timestamppb.New(tc.inv.budgets[0].GetReceivedAt().AsTime().Add(4 * time.Second))
	tc.inv.mu.Unlock()
	tc.budgetStep(tick{site: siteTime(t, 2, "11:30"), pvW: 2100, loadW: 940, chargePct: 85, firmW: 150, limitW: 120, rule: "outside"}, 2*half)
	if n := len(tc.budgets.sets); n != 1 {
		t.Fatalf("%d budgets handed in by 11:30, want 1", n)
	}
	page := b.get("/replay/run").body
	says(t, page,
		"Budget from outside: 1,000 W from replay, until 12:00 site time. Met after 4 seconds.",
		"A budget from outside arrived", "Replay says the servers and their GPUs may draw 1,000 W.",
		"WattPlane met the budget", "The limits the GPUs enforce were under it 4 seconds after it arrived.")
	saysNot(t, page, "The budget from outside ended")
	// The part of the page that reloads has the line too.
	says(t, b.get("/replay/run/live").body, "Budget from outside: 1,000 W from replay")

	// A console that restarts inside the hours finds its budget and
	// hands in no second one.
	tc.start()
	b = tc.signedIn()
	tc.budgetStep(tick{site: siteTime(t, 2, "11:45"), pvW: 2100, loadW: 940, chargePct: 88, firmW: 150, limitW: 120, rule: "outside"}, half/2)
	if n := len(tc.budgets.sets); n != 1 {
		t.Fatalf("%d budgets handed in after a restart, want 1", n)
	}

	// After 12:00 the budget has ended by itself.
	tc.budgetStep(tick{site: siteTime(t, 2, "12:30"), pvW: 2100, loadW: 2000, chargePct: 90, limitW: 400, rule: "supply"}, 3*half/2)
	tc.decide("supply", 120, 400, 400)
	page = b.get("/replay/run").body
	says(t, page, "The budget from outside ended", "The GPUs get what the site can carry again.")
	saysNot(t, page, "Budget from outside: 1,000 W")

	tc.budgetStep(tick{site: siteTime(t, 2, "14:00"), pvW: 2100, loadW: 2000, chargePct: 97, limitW: 400, rule: "supply"}, 3*half)
	if tc.srv.live() != nil {
		t.Fatal("the run goes on after its 24 hours")
	}
	if len(tc.budgets.sets) != 1 || tc.budgets.clears != 0 {
		t.Errorf("%d budgets handed in and %d cleared, want 1 and 0: it had ended", len(tc.budgets.sets), tc.budgets.clears)
	}

	// The result: the hours in force on the charts, the card, and no
	// fixed-limit comparison.
	over := b.get("/").body
	says(t, over,
		"data-budget-band", "data-budget-line", "Budget from outside in force", "What it left for the GPUs",
		`data-card="budget"`, ">1,000 W<", ">Met<",
		"Time to meet it", ">4 seconds<", "Readings over it", ">0 of 3<",
		"Firm work kept", "Flexible work kept", "% of full power",
		"Not compared with a fixed limit: this run followed a budget from outside.")
	// No panel beside the chart: the Energy card says why.
	saysNot(t, over, "data-ways", "Against a fixed limit", "so the comparison with them is not shown", "Best fixed limit", "Full power", "three ways", "The two fixed limits", "Budget from outside in force:")
}

func TestStoppingARunEndsItsBudget(t *testing.T) {
	tc, b := newReplayConsole(t)
	if got := b.post("/replay/start", budgetFields(b, "14:00", "18:00", "1500")); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d, want 303", got.status)
	}
	// The run starts at 14:00, inside the hours: the budget is handed in
	// for the four site hours left, 100 seconds.
	tc.budgetStep(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"}, 0)
	if len(tc.budgets.sets) != 1 || tc.budgets.sets[0].GetValidFor().AsDuration() != 100*time.Second {
		t.Fatalf("SetBudget calls = %v, want one for 100 s", tc.budgets.sets)
	}
	page := b.get("/replay/run")
	if got := b.post("/replay/stop", url.Values{"token": {b.token(page)}}); got.status != http.StatusSeeOther {
		t.Fatalf("Stop replay = %d, want 303", got.status)
	}
	if tc.budgets.clears != 1 || tc.inv.budgets[0].GetClearedAt() == nil {
		t.Errorf("the budget was cleared %d times, want once", tc.budgets.clears)
	}
}

func TestOverviewSaysWhenABudgetIsInForce(t *testing.T) {
	tc, b := newReplayConsole(t)
	saysNot(t, b.get("/").body, "Budget from outside")

	now := tc.clock.Now()
	until := now.Add(10 * time.Minute)
	tc.inv.mu.Lock()
	tc.inv.budgets = append(tc.inv.budgets, &inventoryv1.OutsideBudget{
		Id: 7, BudgetMw: 2_000_000, Source: "site-ems", ReceivedAt: timestamppb.New(now), ValidUntil: timestamppb.New(until),
	})
	tc.inv.mu.Unlock()
	zone, err := time.LoadLocation(tc.zone)
	if err != nil {
		t.Fatal(err)
	}
	says(t, b.get("/").body, "Budget from outside in force: 2,000 W from site-ems, until "+strings.ReplaceAll(until.In(zone).Format("15:04 MST"), "+", "&#43;")+".")

	// One that has ended, or was cleared, is not in force.
	tc.clock.Advance(11 * time.Minute)
	saysNot(t, b.get("/").body, "Budget from outside in force")
}
