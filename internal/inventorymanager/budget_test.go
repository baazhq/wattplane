// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

func budgetFor(mw int64, d time.Duration, source string) *inventoryv1.SetBudgetRequest {
	return &inventoryv1.SetBudgetRequest{
		BudgetMw: proto.Int64(mw),
		End:      &inventoryv1.SetBudgetRequest_ValidFor{ValidFor: durationpb.New(d)},
		Source:   source,
	}
}

func (h *harness) setBudget(t *testing.T, req *inventoryv1.SetBudgetRequest) *inventoryv1.OutsideBudget {
	t.Helper()
	resp, err := h.budgets.SetBudget(context.Background(), req)
	if err != nil {
		t.Fatalf("SetBudget: %v", err)
	}
	return resp.GetBudget()
}

func TestSetBudgetReachesTheSnapshotUntilItEnds(t *testing.T) {
	h := newHarness(t)

	if got := h.snapshot(t).GetOutsideBudget(); got != nil {
		t.Fatalf("snapshot before any budget has %v", got)
	}

	b := h.setBudget(t, budgetFor(2_000_000, 10*time.Minute, "demo"))
	if b.GetId() == 0 || b.GetBudgetMw() != 2_000_000 || b.GetSource() != "demo" ||
		!b.GetReceivedAt().AsTime().Equal(_t0) || !b.GetValidUntil().AsTime().Equal(_t0.Add(10*time.Minute)) || b.GetClearedAt() != nil {
		t.Fatalf("SetBudget stored %v", b)
	}
	if got := h.snapshot(t).GetOutsideBudget(); !proto.Equal(got, b) {
		t.Fatalf("snapshot has %v, want %v", got, b)
	}

	// Still in force just before its end, gone at it.
	h.clock.Advance(10*time.Minute - time.Second)
	if got := h.snapshot(t).GetOutsideBudget(); got.GetId() != b.GetId() {
		t.Fatalf("a second before the end the snapshot has %v", got)
	}
	h.clock.Advance(time.Second)
	if got := h.snapshot(t).GetOutsideBudget(); got != nil {
		t.Fatalf("at its end the snapshot still has %v", got)
	}
}

func TestSetBudgetTakesAnEndTime(t *testing.T) {
	h := newHarness(t)
	until := _t0.Add(90 * time.Minute)
	b := h.setBudget(t, &inventoryv1.SetBudgetRequest{
		BudgetMw: proto.Int64(0),
		End:      &inventoryv1.SetBudgetRequest_ValidUntil{ValidUntil: timestamppb.New(until)},
	})
	if !b.GetValidUntil().AsTime().Equal(until) || b.GetBudgetMw() != 0 || b.GetSource() != "" {
		t.Fatalf("SetBudget stored %v", b)
	}
}

func TestTheLastBudgetReceivedIsTheOneInForce(t *testing.T) {
	h := newHarness(t)

	long := h.setBudget(t, budgetFor(2_000_000, time.Hour, "a"))
	h.clock.Advance(time.Minute)
	short := h.setBudget(t, budgetFor(1_500_000, time.Minute, "b"))
	if short.GetId() <= long.GetId() {
		t.Fatalf("ids %d then %d, want them to rise", long.GetId(), short.GetId())
	}
	if got := h.snapshot(t).GetOutsideBudget(); got.GetId() != short.GetId() {
		t.Fatalf("snapshot has %v, want the last budget received", got)
	}
	// The one before it does not come back when the last one ends.
	h.clock.Advance(2 * time.Minute)
	if got := h.snapshot(t).GetOutsideBudget(); got != nil {
		t.Fatalf("after the last budget ended the snapshot has %v", got)
	}
}

func TestClearBudgetEndsTheBudgetInForce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	resp, err := h.budgets.ClearBudget(ctx, &inventoryv1.ClearBudgetRequest{})
	if err != nil || resp.GetBudget() != nil {
		t.Fatalf("ClearBudget with none in force = %v, %v", resp, err)
	}

	b := h.setBudget(t, budgetFor(2_000_000, time.Hour, "demo"))
	h.clock.Advance(time.Minute)
	resp, err = h.budgets.ClearBudget(ctx, &inventoryv1.ClearBudgetRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.GetBudget(); got.GetId() != b.GetId() || !got.GetClearedAt().AsTime().Equal(_t0.Add(time.Minute)) {
		t.Fatalf("ClearBudget = %v", got)
	}
	if got := h.snapshot(t).GetOutsideBudget(); got != nil {
		t.Fatalf("after ClearBudget the snapshot has %v", got)
	}
	// A second clear finds nothing, and leaves the time of the first.
	resp, err = h.budgets.ClearBudget(ctx, &inventoryv1.ClearBudgetRequest{})
	if err != nil || resp.GetBudget() != nil {
		t.Fatalf("second ClearBudget = %v, %v", resp, err)
	}

	// A budget that ended by itself is not cleared either.
	h.setBudget(t, budgetFor(2_000_000, time.Minute, "demo"))
	h.clock.Advance(time.Minute)
	resp, err = h.budgets.ClearBudget(ctx, &inventoryv1.ClearBudgetRequest{})
	if err != nil || resp.GetBudget() != nil {
		t.Fatalf("ClearBudget after the end = %v, %v", resp, err)
	}
}

func TestSetBudgetRefusesWhatHasNoPlace(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	until := func(at time.Time) *inventoryv1.SetBudgetRequest_ValidUntil {
		return &inventoryv1.SetBudgetRequest_ValidUntil{ValidUntil: timestamppb.New(at)}
	}
	for name, req := range map[string]*inventoryv1.SetBudgetRequest{
		"no watts":            {End: until(_t0.Add(time.Minute))},
		"below zero":          budgetFor(-1, time.Minute, ""),
		"no end":              {BudgetMw: proto.Int64(1000)},
		"zero duration":       budgetFor(1000, 0, ""),
		"negative duration":   budgetFor(1000, -time.Minute, ""),
		"longer than a day":   budgetFor(1000, 24*time.Hour+time.Second, ""),
		"ends now":            {BudgetMw: proto.Int64(1000), End: until(_t0)},
		"ended already":       {BudgetMw: proto.Int64(1000), End: until(_t0.Add(-time.Minute))},
		"ends after a day":    {BudgetMw: proto.Int64(1000), End: until(_t0.Add(24*time.Hour + time.Second))},
		"long source":         budgetFor(1000, time.Minute, strings.Repeat("s", 65)),
		"source of two lines": budgetFor(1000, time.Minute, "a\nb"),
		"source with spaces":  budgetFor(1000, time.Minute, " demo"),
	} {
		if _, err := h.budgets.SetBudget(ctx, req); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: err = %v, want INVALID_ARGUMENT", name, err)
		}
	}
	if got := h.snapshot(t).GetOutsideBudget(); got != nil {
		t.Fatalf("a refused budget is in force: %v", got)
	}
	// The longest that is taken: a day.
	h.setBudget(t, budgetFor(1000, 24*time.Hour, strings.Repeat("s", 64)))
}

func TestBudgetCallsNeedTheBudgetToken(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	siteToken := sitetoken.Make(_tokenKey, "nonce-1")
	if _, err := h.sites.EnsureSiteToken(ctx, &inventoryv1.EnsureSiteTokenRequest{Nonce: "nonce-1", TokenHash: sitetoken.Hash(siteToken)}); err != nil {
		t.Fatal(err)
	}

	with := func(token string) inventoryv1.BudgetServiceClient {
		if token == "" {
			return inventoryv1.NewBudgetServiceClient(h.dial(t))
		}
		return inventoryv1.NewBudgetServiceClient(h.dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(token))))
	}
	for name, tt := range map[string]struct {
		client inventoryv1.BudgetServiceClient
		want   codes.Code
	}{
		"no token":          {with(""), codes.Unauthenticated},
		"the agents' token": {with(_agentToken), codes.Unauthenticated},
		"the site's token":  {with(siteToken), codes.Unauthenticated},
		"the budget token":  {with(_budgetToken), codes.OK},
	} {
		if _, err := tt.client.SetBudget(ctx, budgetFor(1000, time.Minute, "")); status.Code(err) != tt.want {
			t.Errorf("SetBudget with %s: err = %v, want %s", name, err, tt.want)
		}
		if _, err := tt.client.ClearBudget(ctx, &inventoryv1.ClearBudgetRequest{}); status.Code(err) != tt.want {
			t.Errorf("ClearBudget with %s: err = %v, want %s", name, err, tt.want)
		}
	}

	// The budget token opens nothing of the agents'.
	agent := inventoryv1.NewAgentServiceClient(h.dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(_budgetToken))))
	if _, err := agent.RegisterNode(ctx, registration()); status.Code(err) != codes.Unauthenticated {
		t.Errorf("RegisterNode with the budget token: err = %v, want UNAUTHENTICATED", err)
	}
}

func TestConfigRefusesOneTokenForAgentsAndBudgets(t *testing.T) {
	if err := (inventorymanager.Config{AgentToken: "same", BudgetToken: "same"}).Check(); err == nil {
		t.Error("Check took the agents' token as the budget token")
	}
	if err := (inventorymanager.Config{AgentToken: "one", BudgetToken: "other"}).Check(); err != nil {
		t.Errorf("Check: %v", err)
	}
}

func TestReadingKeepsTheBudgetFromOutside(t *testing.T) {
	h := newHarness(t)
	b := h.setBudget(t, budgetFor(2_000_000, time.Hour, "demo"))

	// The lower figure: the reading's budget is the one from outside.
	r := goodReading(_t0)
	r.BudgetMw, r.BudgetRule = proto.Int64(2_000_000), "outside"
	r.OutsideBudgetId, r.OutsideBudgetMw = proto.Int64(b.GetId()), proto.Int64(2_000_000)
	first := h.recordReading(t, r)

	// A failed read keeps it too.
	failed := &inventoryv1.SupplyReading{ReadAt: timestamppb.New(_t0.Add(time.Second)), Error: "modbus: timeout",
		OutsideBudgetId: proto.Int64(b.GetId()), OutsideBudgetMw: proto.Int64(2_000_000)}
	second := h.recordReading(t, failed)

	// None in force: neither field.
	third := h.recordReading(t, goodReading(_t0.Add(2*time.Second)))

	// A budget that is required and missing has its own rule.
	missing := goodReading(_t0.Add(3 * time.Second))
	missing.BudgetRule = "outside_missing"
	fourth := h.recordReading(t, missing)

	// An id the inventory does not hold is left out, and the reading is
	// stored: a reading that is turned down renews no limits.
	unknown := goodReading(_t0.Add(4 * time.Second))
	unknown.OutsideBudgetId, unknown.OutsideBudgetMw = proto.Int64(b.GetId()+100), proto.Int64(1_000)
	fifth := h.recordReading(t, unknown)

	resp, err := h.query.ListSupplyReadings(context.Background(), &inventoryv1.ListSupplyReadingsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]*inventoryv1.SupplyReading{}
	for _, r := range resp.GetReadings() {
		got[r.GetId()] = r
	}
	if r := got[first]; r.GetOutsideBudgetId() != b.GetId() || r.GetOutsideBudgetMw() != 2_000_000 || r.GetBudgetRule() != "outside" || r.GetBudgetMw() != 2_000_000 {
		t.Errorf("reading under the budget: %v", r)
	}
	if r := got[second]; r.GetOutsideBudgetId() != b.GetId() || r.GetOutsideBudgetMw() != 2_000_000 || r.GetError() == "" {
		t.Errorf("failed read under the budget: %v", r)
	}
	if r := got[third]; r.OutsideBudgetId != nil || r.OutsideBudgetMw != nil {
		t.Errorf("reading with no budget from outside: %v", r)
	}
	if r := got[fourth]; r.GetBudgetRule() != "outside_missing" || r.BudgetMw != nil {
		t.Errorf("reading with the budget missing: %v", r)
	}
	if r := got[fifth]; r.OutsideBudgetId != nil || r.GetOutsideBudgetMw() != 1_000 {
		t.Errorf("reading with an unknown budget id: %v", r)
	}

	// One of the two without the other is a mistake of the caller.
	half := goodReading(_t0.Add(5 * time.Second))
	half.OutsideBudgetId = proto.Int64(b.GetId())
	_, err = h.control.RecordSupplyReading(context.Background(), &inventoryv1.RecordSupplyReadingRequest{Reading: half})
	wantCode(t, err, codes.InvalidArgument)
	half.OutsideBudgetMw = proto.Int64(-1)
	_, err = h.control.RecordSupplyReading(context.Background(), &inventoryv1.RecordSupplyReadingRequest{Reading: half})
	wantCode(t, err, codes.InvalidArgument)
}

func TestOutsideBudgetRequiredReachesTheController(t *testing.T) {
	h := newHarness(t)
	if cs := h.snapshot(t).GetSettings(); cs.OutsideBudgetRequired != nil {
		t.Fatalf("with nothing stored the controller is told %v", cs.GetOutsideBudgetRequired())
	}
	h.update(t, "controller.outside_budget_required", "on")
	if cs := h.snapshot(t).GetSettings(); !cs.GetOutsideBudgetRequired() {
		t.Error("stored on: the controller is not told so")
	}
	h.update(t, "controller.outside_budget_required", "off")
	if cs := h.snapshot(t).GetSettings(); cs.OutsideBudgetRequired == nil || cs.GetOutsideBudgetRequired() {
		t.Error("stored off: the controller is not told so")
	}
	_, err := h.sets.UpdateSettings(context.Background(), &inventoryv1.UpdateSettingsRequest{
		Changes: []*inventoryv1.SettingChange{{Key: "controller.outside_budget_required", Value: "yes"}},
	})
	wantCode(t, err, codes.InvalidArgument)
}

// reportLimits plays one report of node n1 of cluster c: each GPU enforces
// its limit and draws 10 W less.
func (h *harness) reportLimits(t *testing.T, limits map[string]int64) {
	t.Helper()
	req := &inventoryv1.ReportSamplesRequest{Cluster: "c", NodeName: "n1"}
	for uuid, mw := range limits {
		req.Samples = append(req.Samples, &inventoryv1.GpuSample{Uuid: uuid, EnforcedLimitMw: mw, PowerDrawMw: mw - 10_000})
	}
	h.report(t, req)
}

func (h *harness) budgetStatus(t *testing.T) *inventoryv1.GetBudgetStatusResponse {
	t.Helper()
	resp, err := h.budgets.GetBudgetStatus(context.Background(), &inventoryv1.GetBudgetStatusRequest{})
	if err != nil {
		t.Fatalf("GetBudgetStatus: %v", err)
	}
	return resp
}

// One node with 200 W of base power and two GPUs of 100 W to 300 W: 800 W
// at full power, 400 W at its lowest.
func TestBudgetStatusSaysWhetherAndHowFastTheBudgetWasMet(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c", "n1", "GPU-1", "GPU-2")
	h.reportLimits(t, map[string]int64{"GPU-1": 300_000, "GPU-2": 300_000})

	st := h.budgetStatus(t)
	if st.GetBudget() != nil || st.GetMet() || st.GetBelowLowest() || st.GetTimeToMeet() != nil ||
		st.GetDrawMw() != 780_000 || st.GetLimitMw() != 800_000 || st.GetLowestMw() != 400_000 || !st.GetCapturedAt().AsTime().Equal(_t0) {
		t.Fatalf("status with no budget: %v", st)
	}

	// 600 W: not met while the GPUs still enforce 300 W each.
	b := h.setBudget(t, budgetFor(600_000, time.Hour, "demo"))
	if b.GetFirstMetAt() != nil {
		t.Fatalf("a budget below the limits is met on arrival: %v", b)
	}
	h.clock.Advance(2 * time.Second)
	st = h.budgetStatus(t)
	if st.GetBudget().GetId() != b.GetId() || st.GetMet() || st.GetTimeToMeet() != nil || st.GetBelowLowest() {
		t.Fatalf("status before the limits came down: %v", st)
	}

	// The site controller asks for 200 W each. Asking is not enforcing.
	h.recordDecisions(t,
		&inventoryv1.Decision{GpuUuid: "GPU-1", OldLimitMw: 300_000, NewLimitMw: 200_000, Reason: "outside_budget"},
		&inventoryv1.Decision{GpuUuid: "GPU-2", OldLimitMw: 300_000, NewLimitMw: 200_000, Reason: "outside_budget"})
	if st = h.budgetStatus(t); st.GetMet() || st.GetLimitMw() != 800_000 {
		t.Fatalf("status with the limits asked for and not enforced: %v", st)
	}

	// One GPU enforces its new limit: 700 W, still over.
	h.clock.Advance(time.Second)
	h.reportLimits(t, map[string]int64{"GPU-1": 200_000, "GPU-2": 300_000})
	if st = h.budgetStatus(t); st.GetMet() || st.GetLimitMw() != 700_000 {
		t.Fatalf("status with one GPU down: %v", st)
	}

	// Both do, four seconds after the budget arrived: the report itself
	// notes the time, before anybody asks.
	h.clock.Advance(time.Second)
	h.reportLimits(t, map[string]int64{"GPU-1": 200_000, "GPU-2": 200_000})
	h.clock.Advance(time.Minute)
	st = h.budgetStatus(t)
	if !st.GetMet() || st.GetLimitMw() != 600_000 || st.GetDrawMw() != 580_000 ||
		!st.GetBudget().GetFirstMetAt().AsTime().Equal(_t0.Add(4*time.Second)) || st.GetTimeToMeet().AsDuration() != 4*time.Second {
		t.Fatalf("status once the budget is met: %v", st)
	}

	// A GPU back over it: not met now, and the first time stays.
	h.reportLimits(t, map[string]int64{"GPU-1": 300_000, "GPU-2": 200_000})
	st = h.budgetStatus(t)
	if st.GetMet() || st.GetTimeToMeet().AsDuration() != 4*time.Second {
		t.Fatalf("status with a GPU back over the budget: %v", st)
	}

	// A budget the limits are under already is met when it arrives.
	b = h.setBudget(t, budgetFor(900_000, time.Hour, "demo"))
	if !b.GetFirstMetAt().AsTime().Equal(b.GetReceivedAt().AsTime()) {
		t.Fatalf("a budget above the limits: first met at %v, want on arrival", b.GetFirstMetAt())
	}
	if st = h.budgetStatus(t); !st.GetMet() || st.GetTimeToMeet().AsDuration() != 0 || st.GetTimeToMeet() == nil {
		t.Fatalf("status of a budget met on arrival: %v", st)
	}
}

func TestBudgetStatusSaysWhenTheBudgetIsBelowTheLowest(t *testing.T) {
	h := newHarness(t)
	h.register(t, "c", "n1", "GPU-1", "GPU-2")
	h.reportLimits(t, map[string]int64{"GPU-1": 100_000, "GPU-2": 100_000})

	// 399 W is a watt below the 400 W of base power and lowest limits.
	h.setBudget(t, budgetFor(399_000, time.Hour, "demo"))
	st := h.budgetStatus(t)
	if !st.GetBelowLowest() || st.GetMet() || st.GetTimeToMeet() != nil || st.GetLowestMw() != 400_000 || st.GetLimitMw() != 400_000 {
		t.Fatalf("status of a budget below the lowest: %v", st)
	}
	// 400 W is the lowest itself: it can be met, and is.
	h.setBudget(t, budgetFor(400_000, time.Hour, "demo"))
	if st = h.budgetStatus(t); st.GetBelowLowest() || !st.GetMet() {
		t.Fatalf("status of a budget at the lowest: %v", st)
	}

	// A node that stopped reporting still draws, but is not in the lowest:
	// its limits cannot be changed.
	h.clock.Advance(time.Minute)
	if st = h.budgetStatus(t); st.GetLowestMw() != 0 || st.GetLimitMw() != 400_000 {
		t.Fatalf("status with the node stale: %v", st)
	}
}

func TestBudgetStatusNeedsTheBudgetToken(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for name, client := range map[string]inventoryv1.BudgetServiceClient{
		"no token":          inventoryv1.NewBudgetServiceClient(h.dial(t)),
		"the agents' token": inventoryv1.NewBudgetServiceClient(h.dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(_agentToken)))),
	} {
		if _, err := client.GetBudgetStatus(ctx, &inventoryv1.GetBudgetStatusRequest{}); status.Code(err) != codes.Unauthenticated {
			t.Errorf("GetBudgetStatus with %s: err = %v, want UNAUTHENTICATED", name, err)
		}
	}
}

func TestListOutsideBudgetsGivesTheHistoryOfAWindow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	list := func(from, to time.Duration) []int64 {
		t.Helper()
		req := &inventoryv1.ListOutsideBudgetsRequest{}
		if from >= 0 {
			req.StartTime = timestamppb.New(_t0.Add(from))
		}
		if to >= 0 {
			req.EndTime = timestamppb.New(_t0.Add(to))
		}
		// It needs no token: it changes nothing.
		resp, err := h.query.ListOutsideBudgets(ctx, req)
		if err != nil {
			t.Fatalf("ListOutsideBudgets: %v", err)
		}
		var ids []int64
		for _, b := range resp.GetBudgets() {
			ids = append(ids, b.GetId())
		}
		return ids
	}
	if got := list(-1, -1); len(got) != 0 {
		t.Fatalf("budgets before any was set: %v", got)
	}

	// At 0 min one of an hour; at 10 min one of five minutes takes its
	// place; at 12 min that one is cleared; at 30 min one of ten minutes.
	first := h.setBudget(t, budgetFor(2_000_000, time.Hour, "a"))
	h.clock.Advance(10 * time.Minute)
	second := h.setBudget(t, budgetFor(1_500_000, 5*time.Minute, "b"))
	h.clock.Advance(2 * time.Minute)
	if _, err := h.budgets.ClearBudget(ctx, &inventoryv1.ClearBudgetRequest{}); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(18 * time.Minute)
	third := h.setBudget(t, budgetFor(1_000_000, 10*time.Minute, "c"))

	all, err := h.query.ListOutsideBudgets(ctx, &inventoryv1.ListOutsideBudgetsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got := all.GetBudgets()
	if len(got) != 3 || got[0].GetId() != first.GetId() || got[1].GetId() != second.GetId() || got[2].GetId() != third.GetId() {
		t.Fatalf("all budgets: %v, want the three oldest first", got)
	}
	if !got[0].GetReplacedAt().AsTime().Equal(_t0.Add(10*time.Minute)) || got[0].GetClearedAt() != nil {
		t.Errorf("first budget: %v, want replaced at 10 min", got[0])
	}
	if !got[1].GetClearedAt().AsTime().Equal(_t0.Add(12*time.Minute)) || !got[1].GetReplacedAt().AsTime().Equal(_t0.Add(30*time.Minute)) {
		t.Errorf("second budget: %v, want cleared at 12 min", got[1])
	}
	if got[2].GetReplacedAt() != nil || got[2].GetClearedAt() != nil {
		t.Errorf("third budget: %v, want neither replaced nor cleared", got[2])
	}

	for name, tt := range map[string]struct {
		from, to time.Duration
		want     []int64
	}{
		"the first ten minutes":           {0, 10 * time.Minute, []int64{first.GetId()}},
		"from the moment it was replaced": {10 * time.Minute, 11 * time.Minute, []int64{first.GetId(), second.GetId()}},
		"after the first was replaced":    {11 * time.Minute, 12 * time.Minute, []int64{second.GetId()}},
		"after the second was cleared":    {13 * time.Minute, 29 * time.Minute, nil},
		"the last one":                    {31 * time.Minute, -1, []int64{third.GetId()}},
		"after the last one ended":        {41 * time.Minute, -1, nil},
		"up to before the third":          {-1, 30 * time.Minute, []int64{first.GetId(), second.GetId()}},
	} {
		if got := list(tt.from, tt.to); !slices.Equal(got, tt.want) {
			t.Errorf("%s: budgets %v, want %v", name, got, tt.want)
		}
	}
}
