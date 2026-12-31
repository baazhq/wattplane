// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// realSite is a real site of a test with its two tokens: what its node
// agents and what the sender of its cap call with.
type realSite struct {
	h  *harness
	id int64
	// agentToken and capToken are the site's tokens.
	agentToken, capToken string
	agent                inventoryv1.AgentServiceClient
	budgets              inventoryv1.BudgetServiceClient
}

// token makes the site's token of a kind, as the console does.
func (h *harness) token(t *testing.T, site int64, kind inventoryv1.SiteTokenKind) string {
	t.Helper()
	nonce, err := sitetoken.NewNonce()
	if err != nil {
		t.Fatal(err)
	}
	made := sitetoken.Make(_tokenKey, nonce)
	resp, err := h.sites.EnsureSiteToken(context.Background(), &inventoryv1.EnsureSiteTokenRequest{
		Nonce: nonce, TokenHash: sitetoken.Hash(made), SiteId: site, Kind: kind,
	})
	if err != nil {
		t.Fatalf("the token of site %d: %v", site, err)
	}
	return sitetoken.Make(_tokenKey, resp.GetToken().GetNonce())
}

// newRealSite makes a real site and its two tokens.
func (h *harness) newRealSite(t *testing.T) *realSite {
	t.Helper()
	resp, err := h.sites.CreateSite(context.Background(), &inventoryv1.CreateSiteRequest{Source: "live"})
	if err != nil {
		t.Fatalf("make a real site: %v", err)
	}
	s := &realSite{h: h, id: resp.GetSite().GetId()}
	s.agentToken = h.token(t, s.id, inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_AGENT)
	s.capToken = h.token(t, s.id, inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_CAP)
	s.agent = inventoryv1.NewAgentServiceClient(h.dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(s.agentToken))))
	s.budgets = inventoryv1.NewBudgetServiceClient(h.dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(s.capToken))))
	return s
}

func codeOf(err error) codes.Code { return status.Code(err) }

func registrationOf(cluster, name string, mode inventoryv1.LimitMode, uuids ...string) *inventoryv1.RegisterNodeRequest {
	req := &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{Cluster: cluster, Name: name, BasePowerMw: 200_000, LimitMode: mode},
	}
	for i, u := range uuids {
		req.Gpus = append(req.Gpus, gpuInfo(u, int32(i)))
	}
	return req
}

// register registers a server at the site, with one GPU per UUID.
func (s *realSite) register(t *testing.T, cluster, name string, uuids ...string) *inventoryv1.RegisterNodeResponse {
	t.Helper()
	resp, err := s.agent.RegisterNode(context.Background(), registrationOf(cluster, name, inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, uuids...))
	if err != nil {
		t.Fatalf("site %d: register %s/%s: %v", s.id, cluster, name, err)
	}
	return resp
}

// report plays one report of a server's agent: every GPU enforces
// enforcedMw.
func (s *realSite) report(t *testing.T, cluster, name string, enforcedMw int64, uuids ...string) *inventoryv1.ReportSamplesResponse {
	t.Helper()
	req := &inventoryv1.ReportSamplesRequest{Cluster: cluster, NodeName: name}
	for _, u := range uuids {
		req.Samples = append(req.Samples, &inventoryv1.GpuSample{Uuid: u, PowerDrawMw: enforcedMw, EnforcedLimitMw: enforcedMw})
	}
	resp, err := s.agent.ReportSamples(context.Background(), req)
	if err != nil {
		t.Fatalf("site %d: report %s/%s: %v", s.id, cluster, name, err)
	}
	return resp
}

// tick is one tick of the site's loop: a reading, then a limit for each
// GPU.
func (s *realSite) tick(t *testing.T, limits map[string]int64) {
	t.Helper()
	ctx := context.Background()
	resp, err := s.h.control.RecordSupplyReading(ctx, &inventoryv1.RecordSupplyReadingRequest{Reading: goodReading(s.h.clock.Now()), SiteId: s.id})
	if err != nil {
		t.Fatalf("site %d: record a reading: %v", s.id, err)
	}
	req := &inventoryv1.RecordDecisionsRequest{SiteId: s.id}
	for _, uuid := range slices.Sorted(mapKeys(limits)) {
		req.Decisions = append(req.Decisions, &inventoryv1.Decision{
			GpuUuid: uuid, NewLimitMw: limits[uuid], Reason: "supply_follow", SupplyReadingId: resp.GetSupplyReadingId(),
		})
	}
	if len(req.GetDecisions()) == 0 {
		return
	}
	if _, err := s.h.control.RecordDecisions(ctx, req); err != nil {
		t.Fatalf("site %d: record decisions: %v", s.id, err)
	}
}

func mapKeys(m map[string]int64) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func (s *realSite) snapshot(t *testing.T) *inventoryv1.GetClusterSnapshotResponse {
	t.Helper()
	resp, err := s.h.control.GetClusterSnapshot(context.Background(), &inventoryv1.GetClusterSnapshotRequest{SiteId: s.id})
	if err != nil {
		t.Fatalf("site %d: snapshot: %v", s.id, err)
	}
	return resp
}

func (s *realSite) set(t *testing.T, pairs ...string) {
	t.Helper()
	req := changes(pairs...)
	req.SiteId = s.id
	if _, err := s.h.sets.UpdateSettings(context.Background(), req); err != nil {
		t.Fatalf("site %d: update settings %v: %v", s.id, pairs, err)
	}
}

// stored is the site's stored settings by key.
func (h *harness) stored(t *testing.T, site int64) map[string]string {
	t.Helper()
	resp, err := h.sets.ListSettings(context.Background(), &inventoryv1.ListSettingsRequest{SiteId: site})
	if err != nil {
		t.Fatalf("site %d: list settings: %v", site, err)
	}
	out := map[string]string{}
	for _, st := range resp.GetSettings() {
		if st.GetValue() != "" {
			out[st.GetKey()] = st.GetValue()
		}
	}
	return out
}

// servers describes the servers a list of nodes holds, with each GPU's
// wanted limit: "cluster/name[GPU-a=150000 GPU-b=0]", sorted.
func servers(nodes []*inventoryv1.Node) []string {
	var out []string
	for _, n := range nodes {
		var gpus []string
		for _, g := range n.GetGpus() {
			gpus = append(gpus, fmt.Sprintf("%s=%d", g.GetInfo().GetUuid(), g.GetDesiredLimitMw()))
		}
		slices.Sort(gpus)
		out = append(out, fmt.Sprintf("%s/%s%v", n.GetInfo().GetCluster(), n.GetInfo().GetName(), gpus))
	}
	slices.Sort(out)
	return out
}

// everything is all a site holds that a call could change, as text: its
// servers and their GPUs with the limits wanted, its settings, its cap,
// and how many readings, limits and samples it has.
func (h *harness) everything(t *testing.T, site int64) string {
	t.Helper()
	ctx := context.Background()
	nodes, err := h.query.ListNodes(ctx, &inventoryv1.ListNodesRequest{SiteId: site, IncludeRemovedGpus: true})
	if err != nil {
		t.Fatal(err)
	}
	readings, err := h.query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{SiteId: site, PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	decisions, err := h.query.ListDecisions(ctx, &inventoryv1.ListDecisionsRequest{SiteId: site, PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	samples, err := h.query.ListSamples(ctx, &inventoryv1.ListSamplesRequest{SiteId: site, PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	budgets, err := h.query.ListOutsideBudgets(ctx, &inventoryv1.ListOutsideBudgetsRequest{SiteId: site})
	if err != nil {
		t.Fatal(err)
	}
	recs, err := h.recs.ListRecommendations(ctx, &inventoryv1.ListRecommendationsRequest{SiteId: site, PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var caps []string
	for _, b := range budgets.GetBudgets() {
		caps = append(caps, fmt.Sprintf("%d from %q", b.GetBudgetMw(), b.GetSource()))
	}
	var seen []string
	for _, n := range nodes.GetNodes() {
		seen = append(seen, n.GetLastSeenAt().AsTime().Format(time.RFC3339))
	}
	return fmt.Sprintf("servers %v seen %v; settings %v; caps %v; %d readings, %d limits, %d samples, %d recommendations",
		servers(nodes.GetNodes()), seen, h.stored(t, site), caps,
		len(readings.GetReadings()), len(decisions.GetDecisions()), len(samples.GetSamples()), len(recs.GetRecommendations()))
}

func wantSame(t *testing.T, what, before, after string) {
	t.Helper()
	if before != after {
		t.Errorf("%s changed:\n before %s\n after  %s", what, before, after)
	}
}

// Two sites each have a server "c1/node-1". They are two servers.
func TestTwoSitesWithTheSameClusterAndNodeNameAreTwoServers(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)

	h.register(t, "c1", "node-1", "GPU-sim")
	x.register(t, "c1", "node-1", "GPU-x1", "GPU-x2")
	y.register(t, "c1", "node-1", "GPU-y1")

	if got := servers(x.snapshot(t).GetNodes()); !slices.Equal(got, []string{"c1/node-1[GPU-x1=0 GPU-x2=0]"}) {
		t.Errorf("site X's servers = %v", got)
	}
	if got := servers(y.snapshot(t).GetNodes()); !slices.Equal(got, []string{"c1/node-1[GPU-y1=0]"}) {
		t.Errorf("site Y's servers = %v", got)
	}
	// The simulated side, and so the simulator, sees only its own.
	if got := servers(h.listNodes(t, false)); !slices.Equal(got, []string{"c1/node-1[GPU-sim=0]"}) {
		t.Errorf("the simulated side's servers = %v", got)
	}

	// A report by that name reaches the server of the token's site.
	x.report(t, "c1", "node-1", 250_000, "GPU-x1", "GPU-x2")
	for _, n := range y.snapshot(t).GetNodes() {
		for _, g := range n.GetGpus() {
			if g.GetSample() != nil {
				t.Errorf("site Y's %s has a sample after site X's server reported", g.GetInfo().GetUuid())
			}
		}
	}
	// Each registers again and is still one server of its site.
	x.register(t, "c1", "node-1", "GPU-x1", "GPU-x2")
	y.register(t, "c1", "node-1", "GPU-y1")
	if nx, ny := len(x.snapshot(t).GetNodes()), len(y.snapshot(t).GetNodes()); nx != 1 || ny != 1 {
		t.Errorf("after registering again: %d servers at X and %d at Y, want one each", nx, ny)
	}
}

// Registering, reporting and asking for limits with X's token leaves every
// row of Y, and of the simulated side, as it was.
func TestACallWithASitesTokenNeverChangesARowOfAnotherSite(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)

	h.register(t, "c1", "node-1", "GPU-sim")
	h.tick(t, map[string]int64{"GPU-sim": 140_000})
	y.register(t, "c1", "node-1", "GPU-y1", "GPU-y2")
	y.report(t, "c1", "node-1", 300_000, "GPU-y1", "GPU-y2")
	y.tick(t, map[string]int64{"GPU-y1": 150_000, "GPU-y2": 160_000})
	y.set(t, "site.name", "Site Y")
	beforeY, beforeSim := h.everything(t, y.id), h.everything(t, 0)

	h.clock.Advance(time.Second)
	// Register: a server of the same name, then the same again with
	// another GPU, at X.
	x.register(t, "c1", "node-1", "GPU-x1")
	x.register(t, "c1", "node-1", "GPU-x1", "GPU-x2")
	// Report: for X's own server, for GPUs that are Y's, and for a server
	// X does not have.
	x.report(t, "c1", "node-1", 280_000, "GPU-x1", "GPU-x2")
	resp := x.report(t, "c1", "node-1", 100_000, "GPU-y1", "GPU-y2")
	if !resp.GetRegisterRequired() {
		t.Error("a report at X that names Y's GPUs: the agent is not asked to register")
	}
	if resp := x.report(t, "c1", "node-9", 100_000, "GPU-y1"); !resp.GetRegisterRequired() {
		t.Error("a report at X for a server it does not have: the agent is not asked to register")
	}
	// Limits: X's loop decides for X's GPUs, and X's agent gets only
	// those.
	x.tick(t, map[string]int64{"GPU-x1": 110_000, "GPU-x2": 120_000})
	resp = x.report(t, "c1", "node-1", 280_000, "GPU-x1", "GPU-x2")
	got := map[string]int64{}
	for _, l := range resp.GetLimits() {
		got[l.GetUuid()] = l.GetLimitMw()
	}
	if len(got) != 2 || got["GPU-x1"] != 110_000 || got["GPU-x2"] != 120_000 {
		t.Errorf("the limits X's agent gets = %v, want its own two", got)
	}

	wantSame(t, "site Y", beforeY, h.everything(t, y.id))
	wantSame(t, "the simulated side", beforeSim, h.everything(t, 0))
}

// The site controller's snapshot for X holds X's servers, settings and
// cap, and nothing of Y or of the simulated side.
func TestTheControllersSnapshotForASiteHoldsOnlyThatSite(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	ctx := context.Background()

	h.register(t, "c1", "sim-1", "GPU-sim")
	x.register(t, "c1", "node-1", "GPU-x1")
	y.register(t, "c1", "node-1", "GPU-y1")
	y.register(t, "c2", "node-2", "GPU-y2")
	h.update(t, "controller.raise_cooldown", "11s")
	x.set(t, "site.place", "rack", "site.connection_limit", "28000", "controller.raise_cooldown", "22s")
	y.set(t, "site.place", "room", "site.connection_limit", "9000")
	h.setBudget(t, budgetFor(1_000_000, time.Hour, "simulated"))
	if _, err := x.budgets.SetBudget(ctx, budgetFor(20_000_000, time.Hour, "x")); err != nil {
		t.Fatal(err)
	}

	sx := x.snapshot(t)
	if got := servers(sx.GetNodes()); !slices.Equal(got, []string{"c1/node-1[GPU-x1=0]"}) {
		t.Errorf("X's snapshot has the servers %v", got)
	}
	if set := sx.GetSettings(); set.GetSiteSource() != "live" || set.GetSitePlace() != "rack" ||
		set.GetConnectionLimitMw() != 28_000_000 || set.GetRaiseCooldown().AsDuration() != 22*time.Second {
		t.Errorf("X's snapshot has the settings %v", set)
	}
	if b := sx.GetOutsideBudget(); b.GetBudgetMw() != 20_000_000 || b.GetSource() != "x" {
		t.Errorf("X's snapshot has the cap %v", b)
	}

	sy := y.snapshot(t)
	if got := servers(sy.GetNodes()); !slices.Equal(got, []string{"c1/node-1[GPU-y1=0]", "c2/node-2[GPU-y2=0]"}) {
		t.Errorf("Y's snapshot has the servers %v", got)
	}
	if set := sy.GetSettings(); set.GetSitePlace() != "room" || set.GetConnectionLimitMw() != 9_000_000 || set.GetRaiseCooldown() != nil {
		t.Errorf("Y's snapshot has the settings %v", set)
	}
	if b := sy.GetOutsideBudget(); b != nil {
		t.Errorf("Y's snapshot has the cap %v, want none", b)
	}

	// With no site named the snapshot is the simulated side's.
	ss := h.snapshot(t)
	if got := servers(ss.GetNodes()); !slices.Equal(got, []string{"c1/sim-1[GPU-sim=0]"}) {
		t.Errorf("the simulated side's snapshot has the servers %v", got)
	}
	if set := ss.GetSettings(); set.GetSiteSource() != "" || set.GetRaiseCooldown().AsDuration() != 11*time.Second {
		t.Errorf("the simulated side's snapshot has the settings %v", set)
	}
	if b := ss.GetOutsideBudget(); b.GetBudgetMw() != 1_000_000 {
		t.Errorf("the simulated side's snapshot has the cap %v", b)
	}

	// The real sites, oldest first, are what the controller follows.
	resp, err := h.control.ListControlledSites(ctx, &inventoryv1.ListControlledSitesRequest{})
	if err != nil || !slices.Equal(resp.GetSiteIds(), []int64{x.id, y.id}) {
		t.Errorf("the real sites = %v, %v; want %d then %d", resp.GetSiteIds(), err, x.id, y.id)
	}
	// A site that does not exist has no snapshot.
	_, err = h.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{SiteId: y.id + 100})
	wantCode(t, err, codes.NotFound)
}

// A limit for a GPU of Y in a call for X is refused, and the limits of
// the same call for X's own GPUs are not stored either.
func TestALimitForAGPUOfAnotherSiteIsRefused(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	ctx := context.Background()
	h.register(t, "c1", "sim-1", "GPU-sim")
	x.register(t, "c1", "node-1", "GPU-x1")
	y.register(t, "c1", "node-1", "GPU-y1")
	beforeX, beforeSim := h.everything(t, x.id), h.everything(t, 0)

	for _, uuid := range []string{"GPU-y1", "GPU-sim"} {
		_, err := h.control.RecordDecisions(ctx, &inventoryv1.RecordDecisionsRequest{SiteId: x.id, Decisions: []*inventoryv1.Decision{
			{GpuUuid: "GPU-x1", NewLimitMw: 150_000, Reason: "supply_follow"},
			{GpuUuid: uuid, NewLimitMw: 150_000, Reason: "supply_follow"},
		}})
		wantCode(t, err, codes.NotFound)
	}
	// With no site named the call is the simulated side's, and a real
	// site's GPU is not its own.
	_, err := h.control.RecordDecisions(ctx, &inventoryv1.RecordDecisionsRequest{Decisions: []*inventoryv1.Decision{
		{GpuUuid: "GPU-x1", NewLimitMw: 150_000, Reason: "supply_follow"},
	}})
	wantCode(t, err, codes.NotFound)
	// A reading of Y cannot be named by a limit of X.
	reading, err := h.control.RecordSupplyReading(ctx, &inventoryv1.RecordSupplyReadingRequest{Reading: goodReading(h.clock.Now()), SiteId: y.id})
	if err != nil {
		t.Fatal(err)
	}
	beforeY := h.everything(t, y.id)
	_, err = h.control.RecordDecisions(ctx, &inventoryv1.RecordDecisionsRequest{SiteId: x.id, Decisions: []*inventoryv1.Decision{
		{GpuUuid: "GPU-x1", NewLimitMw: 150_000, Reason: "supply_follow", SupplyReadingId: reading.GetSupplyReadingId()},
	}})
	if err == nil {
		t.Error("a limit of X that names a reading of Y was stored")
	}

	wantSame(t, "site X", beforeX, h.everything(t, x.id))
	wantSame(t, "site Y", beforeY, h.everything(t, y.id))
	wantSame(t, "the simulated side", beforeSim, h.everything(t, 0))
}

// A cap handed in with Y's cap token changes only Y. A site's token is
// refused as a cap token, and a cap token as a site's token.
func TestACapTokenChangesOnlyItsSite(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	ctx := context.Background()
	x.register(t, "c1", "node-1", "GPU-x1")
	y.register(t, "c1", "node-1", "GPU-y1")
	beforeX, beforeSim := h.everything(t, x.id), h.everything(t, 0)

	if _, err := y.budgets.SetBudget(ctx, budgetFor(7_000_000, time.Hour, "y")); err != nil {
		t.Fatalf("a cap with Y's cap token: %v", err)
	}
	if b := y.snapshot(t).GetOutsideBudget(); b.GetBudgetMw() != 7_000_000 {
		t.Errorf("Y's cap = %v, want 7,000 W", b)
	}
	st, err := y.budgets.GetBudgetStatus(ctx, &inventoryv1.GetBudgetStatusRequest{})
	if err != nil || st.GetBudget().GetBudgetMw() != 7_000_000 || st.GetLowestMw() != 300_000 {
		t.Errorf("Y's cap status = %v, %v; want its cap and the lowest of its own server, 300 W", st, err)
	}
	if b := x.snapshot(t).GetOutsideBudget(); b != nil {
		t.Errorf("X has the cap %v after one was set with Y's token", b)
	}
	if b := h.snapshot(t).GetOutsideBudget(); b != nil {
		t.Errorf("the simulated side has the cap %v after one was set with Y's token", b)
	}
	wantSame(t, "site X", beforeX, h.everything(t, x.id))
	wantSame(t, "the simulated side", beforeSim, h.everything(t, 0))

	// Clearing with X's cap token leaves Y's cap.
	if _, err := x.budgets.ClearBudget(ctx, &inventoryv1.ClearBudgetRequest{}); err != nil {
		t.Fatal(err)
	}
	if b := y.snapshot(t).GetOutsideBudget(); b.GetBudgetMw() != 7_000_000 {
		t.Errorf("Y's cap after X cleared its own = %v", b)
	}

	// A site's token sets no cap: Y's, X's and the install's are refused.
	for name, token := range map[string]string{"Y's site token": y.agentToken, "X's site token": x.agentToken, "the install's agent token": _agentToken} {
		budgets := inventoryv1.NewBudgetServiceClient(h.dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(token))))
		if _, err := budgets.SetBudget(ctx, budgetFor(1_000_000, time.Hour, "wrong")); codeOf(err) != codes.Unauthenticated {
			t.Errorf("a cap with %s: %v, want UNAUTHENTICATED", name, err)
		}
		if _, err := budgets.GetBudgetStatus(ctx, &inventoryv1.GetBudgetStatusRequest{}); codeOf(err) != codes.Unauthenticated {
			t.Errorf("the cap's status with %s: %v, want UNAUTHENTICATED", name, err)
		}
	}
	// A cap token registers no server and reports nothing.
	for name, token := range map[string]string{"Y's cap token": y.capToken, "the install's cap token": _budgetToken} {
		agent := inventoryv1.NewAgentServiceClient(h.dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(token))))
		if _, err := agent.RegisterNode(ctx, registrationOf("c1", "node-7", 0, "GPU-z")); codeOf(err) != codes.Unauthenticated {
			t.Errorf("a registration with %s: %v, want UNAUTHENTICATED", name, err)
		}
		if _, err := agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1"}); codeOf(err) != codes.Unauthenticated {
			t.Errorf("a report with %s: %v, want UNAUTHENTICATED", name, err)
		}
	}
	if b := y.snapshot(t).GetOutsideBudget(); b.GetBudgetMw() != 7_000_000 || b.GetSource() != "y" {
		t.Errorf("Y's cap after the refused calls = %v", b)
	}
	// The simulated side has no cap token of its own in the database.
	_, err = h.sites.EnsureSiteToken(ctx, &inventoryv1.EnsureSiteTokenRequest{
		Nonce: "n", TokenHash: sitetoken.Hash("t"), Kind: inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_CAP,
	})
	wantCode(t, err, codes.InvalidArgument)
}

// With X's loop silent, X's limits run out after
// inventory.limits_valid_for. Y's loop goes on, and Y's limits do not.
func TestASilentLoopRunsOutOnlyItsOwnSitesLimits(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	x.register(t, "c1", "node-1", "GPU-x1")
	y.register(t, "c1", "node-1", "GPU-y1")
	x.tick(t, map[string]int64{"GPU-x1": 150_000})
	y.tick(t, map[string]int64{"GPU-y1": 160_000})
	validFor := func(s *realSite, uuid string) time.Duration {
		return s.report(t, "c1", "node-1", 300_000, uuid).GetLimitsValidFor().AsDuration()
	}
	if vx, vy := validFor(x, "GPU-x1"), validFor(y, "GPU-y1"); vx != inventorymanager.DefaultLimitsValidFor || vy != inventorymanager.DefaultLimitsValidFor {
		t.Fatalf("right after a tick each: X's limits valid for %s, Y's for %s", vx, vy)
	}

	// X's loop stops. Y's ticks every 5 s.
	for range 4 {
		h.clock.Advance(5 * time.Second)
		y.tick(t, nil)
	}
	if got := validFor(x, "GPU-x1"); got != 0 {
		t.Errorf("X's limits are valid for %s after 20 s of its loop's silence, want 0: its agents go to the safe limit", got)
	}
	if got := validFor(y, "GPU-y1"); got != inventorymanager.DefaultLimitsValidFor {
		t.Errorf("Y's limits are valid for %s, want %s: its loop is not silent", got, inventorymanager.DefaultLimitsValidFor)
	}
	// The window is each site's own setting.
	y.set(t, "inventory.limits_valid_for", "40s")
	h.clock.Advance(30 * time.Second)
	if got := validFor(y, "GPU-y1"); got != 10*time.Second {
		t.Errorf("Y's limits are valid for %s after 30 s of silence with a window of 40 s, want 10s", got)
	}
	// A tick of the simulated side renews neither.
	h.recordReading(t, goodReading(h.clock.Now()))
	if got := validFor(x, "GPU-x1"); got != 0 {
		t.Errorf("X's limits are valid for %s after a tick of the simulated side, want 0", got)
	}
}

// A setting changed on X changes neither Y nor the simulated side.
func TestASettingChangedOnASiteChangesNoOtherSite(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	h.update(t, "controller.raise_cooldown", "11s")
	y.set(t, "site.name", "Site Y", "controller.raise_cooldown", "33s")
	beforeY, beforeSim := h.stored(t, y.id), h.stored(t, 0)

	x.set(t, "site.name", "Site X", "site.place", "rack", "controller.raise_cooldown", "22s",
		"agent.report_interval", "1s", "inventory.node_stale_after", "9s")
	if got := h.stored(t, x.id); got["site.name"] != "Site X" || got["controller.raise_cooldown"] != "22s" || got["site.source"] != "live" {
		t.Errorf("X's stored settings = %v", got)
	}
	if got := h.stored(t, y.id); fmt.Sprint(got) != fmt.Sprint(beforeY) {
		t.Errorf("Y's stored settings = %v, want %v as before", got, beforeY)
	}
	if got := h.stored(t, 0); fmt.Sprint(got) != fmt.Sprint(beforeSim) {
		t.Errorf("the simulated side's stored settings = %v, want %v as before", got, beforeSim)
	}
	// What each site's agents and loop are told follows its own.
	if got := x.register(t, "c1", "node-1", "GPU-x1").GetReportInterval().AsDuration(); got != time.Second {
		t.Errorf("X's agents report every %s, want 1s", got)
	}
	if got := y.register(t, "c1", "node-1", "GPU-y1").GetReportInterval().AsDuration(); got != inventorymanager.DefaultReportInterval {
		t.Errorf("Y's agents report every %s, want the default", got)
	}
	if got := y.snapshot(t).GetSettings().GetRaiseCooldown().AsDuration(); got != 33*time.Second {
		t.Errorf("Y's loop has a raise cooldown of %s, want 33s", got)
	}
	if got := h.snapshot(t).GetSettings().GetRaiseCooldown().AsDuration(); got != 11*time.Second {
		t.Errorf("the simulated side's loop has a raise cooldown of %s, want 11s", got)
	}
	// Removing X's value leaves Y's.
	x.set(t, "controller.raise_cooldown", "")
	if got := h.stored(t, y.id)["controller.raise_cooldown"]; got != "33s" {
		t.Errorf("Y's raise cooldown after X's was removed = %q", got)
	}
	// What the loop of X says it runs with is X's alone.
	req := running("controller.poll_interval", "7s")
	req.SiteId = x.id
	if _, err := h.control.ReportRunningSettings(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	for _, site := range []int64{y.id, 0} {
		resp, err := h.sets.ListSettings(context.Background(), &inventoryv1.ListSettingsRequest{SiteId: site})
		if err != nil {
			t.Fatal(err)
		}
		if got := byKey(resp.GetSettings())["controller.poll_interval"].GetRunningValue(); got == "7s" {
			t.Errorf("site %d shows the running value X's loop reported", site)
		}
	}
	// The source of a real site cannot be changed, nor given to the
	// simulated side.
	req2 := changes("site.source", "simulation")
	req2.SiteId = x.id
	_, err := h.sets.UpdateSettings(context.Background(), req2)
	wantCode(t, err, codes.InvalidArgument)
}

// With X in Set limits and Y in Recommend only, X's agents are told to
// set limits and Y's are not.
func TestSetLimitsOnOneSiteLeavesAnotherInRecommendOnly(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	x.set(t, "agent.limit_mode", "autonomous")
	y.set(t, "agent.limit_mode", "recommend")

	const (
		setLimits = inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS
		recommend = inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND
	)
	if got := x.register(t, "c1", "node-1", "GPU-x1").GetSettings().GetLimitMode(); got != setLimits {
		t.Errorf("X's agent is told %s when it registers, want it to set limits", got)
	}
	if got := y.register(t, "c1", "node-1", "GPU-y1").GetSettings().GetLimitMode(); got != recommend {
		t.Errorf("Y's agent is told %s when it registers, want recommend only", got)
	}
	x.tick(t, map[string]int64{"GPU-x1": 150_000})
	y.tick(t, map[string]int64{"GPU-y1": 150_000})
	if got := x.report(t, "c1", "node-1", 300_000, "GPU-x1").GetSettings().GetLimitMode(); got != setLimits {
		t.Errorf("X's agent is told %s with its report, want it to set limits", got)
	}
	if got := y.report(t, "c1", "node-1", 300_000, "GPU-y1").GetSettings().GetLimitMode(); got != recommend {
		t.Errorf("Y's agent is told %s with its report, want recommend only", got)
	}
	// The simulated side's agents are told what its own setting says:
	// nothing stored, so they keep the mode they started with.
	resp, err := h.agent.RegisterNode(context.Background(), registrationOf("c1", "sim-1", recommend, "GPU-sim"))
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.GetSettings().GetLimitMode(); got == setLimits {
		t.Errorf("the simulated side's agent is told to set limits after X was")
	}
}

// Deleting X removes what is X's and leaves the rows of Y and of the
// simulated side. X's tokens are refused from then on.
func TestDeletingASiteLeavesTheRowsOfTheOthers(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	ctx := context.Background()

	h.register(t, "c1", "node-1", "GPU-sim")
	h.tick(t, map[string]int64{"GPU-sim": 140_000})
	h.update(t, "controller.raise_cooldown", "11s")
	h.setBudget(t, budgetFor(1_000_000, time.Hour, "simulated"))
	for _, s := range []*realSite{x, y} {
		gpu := fmt.Sprintf("GPU-%d", s.id)
		s.register(t, "c1", "node-1", gpu)
		s.report(t, "c1", "node-1", 300_000, gpu)
		s.tick(t, map[string]int64{gpu: 150_000})
		s.set(t, "site.name", fmt.Sprintf("Site %d", s.id), "agent.limit_mode", "autonomous")
		if _, err := s.budgets.SetBudget(ctx, budgetFor(5_000_000, time.Hour, "ems")); err != nil {
			t.Fatal(err)
		}
	}
	beforeY, beforeSim := h.everything(t, y.id), h.everything(t, 0)

	// While limits are being set on X's GPUs it is not deleted.
	_, err := h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: x.id})
	wantCode(t, err, codes.FailedPrecondition)
	x.set(t, "agent.limit_mode", "recommend")
	// Y still sets limits: that does not hold X.
	if _, err := h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: x.id}); err != nil {
		t.Fatalf("delete X: %v", err)
	}

	wantSame(t, "site Y", beforeY, h.everything(t, y.id))
	wantSame(t, "the simulated side", beforeSim, h.everything(t, 0))
	resp, err := h.sites.ListSites(ctx, &inventoryv1.ListSitesRequest{})
	if err != nil || len(resp.GetSites()) != 1 || resp.GetSites()[0].GetId() != y.id {
		t.Errorf("the sites after X is deleted = %v, %v; want Y alone", resp.GetSites(), err)
	}
	// Nothing of X is left to read, and its tokens are refused.
	_, err = h.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{SiteId: x.id})
	wantCode(t, err, codes.NotFound)
	_, err = x.agent.RegisterNode(ctx, registrationOf("c1", "node-1", 0, fmt.Sprintf("GPU-%d", x.id)))
	wantCode(t, err, codes.Unauthenticated)
	_, err = x.agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1"})
	wantCode(t, err, codes.Unauthenticated)
	_, err = x.budgets.SetBudget(ctx, budgetFor(1_000_000, time.Hour, "ems"))
	wantCode(t, err, codes.Unauthenticated)
	// Y's tokens still work, and its GPU's server can go to Y's again.
	y.report(t, "c1", "node-1", 300_000, fmt.Sprintf("GPU-%d", y.id))
	// The GPU that was X's is free: another site can register it at once.
	y.register(t, "c1", "node-2", fmt.Sprintf("GPU-%d", x.id))
}

// A server that still reports to X is refused at Y, with words that say
// why, and stays X's.
func TestAServerThatStillReportsToItsSiteIsRefusedAtAnother(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	ctx := context.Background()
	x.register(t, "c1", "node-1", "GPU-a", "GPU-b")
	x.tick(t, map[string]int64{"GPU-a": 150_000, "GPU-b": 160_000})
	beforeY := h.everything(t, y.id)

	// The server reports to X every 2 s. Y's token is tried each time,
	// for a minute: under the same name, under another, with one GPU of
	// the two, and with one more.
	tries := []*inventoryv1.RegisterNodeRequest{
		registrationOf("c1", "node-1", 0, "GPU-a", "GPU-b"),
		registrationOf("c9", "other", 0, "GPU-a", "GPU-b"),
		registrationOf("c1", "node-1", 0, "GPU-b"),
		registrationOf("c1", "node-1", 0, "GPU-a", "GPU-b", "GPU-new"),
	}
	for i := range 30 {
		h.clock.Advance(2 * time.Second)
		x.report(t, "c1", "node-1", 300_000, "GPU-a", "GPU-b")
		x.tick(t, nil)
		beforeX := h.everything(t, x.id)
		_, err := y.agent.RegisterNode(ctx, tries[i%len(tries)])
		if codeOf(err) != codes.FailedPrecondition {
			t.Fatalf("after %d s: Y's registration of a server that reports to X: %v, want FAILED_PRECONDITION", 2*(i+1), err)
		}
		if i == 0 {
			if msg := err.Error(); !strings.Contains(msg, "still reports to another site") {
				t.Errorf("the refusal says %q, want that the server still reports to another site", msg)
			}
		}
		wantSame(t, "site X", beforeX, h.everything(t, x.id))
		wantSame(t, "site Y", beforeY, h.everything(t, y.id))
	}
	// The simulated side counts as a site: its token is refused too, and
	// a server of the simulated side that reports is refused at X.
	_, err := h.agent.RegisterNode(ctx, registrationOf("c1", "node-1", 0, "GPU-a"))
	wantCode(t, err, codes.FailedPrecondition)
	h.register(t, "c1", "sim-1", "GPU-sim")
	_, err = x.agent.RegisterNode(ctx, registrationOf("c1", "node-2", 0, "GPU-sim"))
	wantCode(t, err, codes.FailedPrecondition)
	if got := servers(h.listNodes(t, false)); !slices.Equal(got, []string{"c1/sim-1[GPU-sim=0]"}) {
		t.Errorf("the simulated side's servers after X's refused registration = %v", got)
	}
}

// Once X has not heard from a server for inventory.node_stale_after, Y's
// token registers it, and X no longer lists it or its GPUs. X keeps its
// past readings, limits and reasons.
func TestAStaleServerMovesToTheSiteThatRegistersIt(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	ctx := context.Background()
	x.set(t, "inventory.node_stale_after", "20s", "inventory.limits_valid_for", "30s")
	x.register(t, "c1", "node-1", "GPU-a", "GPU-b")
	x.register(t, "c1", "node-2", "GPU-c")
	x.report(t, "c1", "node-1", 300_000, "GPU-a", "GPU-b")
	x.tick(t, map[string]int64{"GPU-a": 150_000, "GPU-b": 160_000, "GPU-c": 170_000})
	samples := func(site int64) int {
		resp, err := h.query.ListSamples(ctx, &inventoryv1.ListSamplesRequest{SiteId: site, PageSize: 1000})
		if err != nil {
			t.Fatal(err)
		}
		return len(resp.GetSamples())
	}
	limits := func(site int64) []*inventoryv1.Decision {
		return h.listDecisions(t, &inventoryv1.ListDecisionsRequest{SiteId: site, PageSize: 1000}).GetDecisions()
	}
	pastSamples, pastLimits := samples(x.id), len(limits(x.id))
	if pastSamples != 2 || pastLimits != 3 {
		t.Fatalf("X starts with %d samples and %d limits, want 2 and 3", pastSamples, pastLimits)
	}

	// The window is X's own, 20 s: Y's default of 5 s does not count.
	move := registrationOf("c1", "node-1", 0, "GPU-a", "GPU-b")
	h.clock.Advance(20 * time.Second)
	_, err := y.agent.RegisterNode(ctx, move)
	wantCode(t, err, codes.FailedPrecondition)
	x.tick(t, nil)

	h.clock.Advance(time.Second)
	if _, err := y.agent.RegisterNode(ctx, move); err != nil {
		t.Fatalf("Y's registration 21 s after the server last reported to X: %v", err)
	}
	if got := servers(y.snapshot(t).GetNodes()); !slices.Equal(got, []string{"c1/node-1[GPU-a=0 GPU-b=0]"}) {
		t.Errorf("Y's servers after the move = %v, want the server with no limit wanted", got)
	}
	// X lists neither the server nor its GPUs, also not as removed ones.
	all, err := h.query.ListNodes(ctx, &inventoryv1.ListNodesRequest{SiteId: x.id, IncludeRemovedGpus: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := servers(all.GetNodes()); !slices.Equal(got, []string{"c1/node-2[GPU-c=170000]"}) {
		t.Errorf("X's servers after the move = %v, want node-2 alone", got)
	}
	// X keeps what it stored.
	if got := samples(x.id); got != pastSamples {
		t.Errorf("X has %d samples after the move, want its %d", got, pastSamples)
	}
	kept := limits(x.id)
	if len(kept) != pastLimits {
		t.Errorf("X has %d limits after the move, want its %d", len(kept), pastLimits)
	}
	for _, d := range kept {
		if d.GetReason() != "supply_follow" || d.GetNodeName() == "" {
			t.Errorf("X's limit for %s after the move has the reason %q and the server %q", d.GetGpuUuid(), d.GetReason(), d.GetNodeName())
		}
	}
	if got := samples(y.id) + len(limits(y.id)); got != 0 {
		t.Errorf("Y has %d samples and limits of the server's time at X, want none", got)
	}
	// X's loop can no longer set a limit on them, Y's can.
	_, err = h.control.RecordDecisions(ctx, &inventoryv1.RecordDecisionsRequest{SiteId: x.id, Decisions: []*inventoryv1.Decision{
		{GpuUuid: "GPU-a", NewLimitMw: 120_000, Reason: "supply_follow"},
	}})
	wantCode(t, err, codes.NotFound)
	y.tick(t, map[string]int64{"GPU-a": 130_000})
	got := map[string]int64{}
	for _, l := range y.report(t, "c1", "node-1", 300_000, "GPU-a", "GPU-b").GetLimits() {
		got[l.GetUuid()] = l.GetLimitMw()
	}
	if len(got) != 1 || got["GPU-a"] != 130_000 {
		t.Errorf("the limits Y's agent gets = %v, want Y's own for GPU-a", got)
	}
	// An agent with X's token that reports for the server is asked to
	// register, and its registration is now the one refused.
	req := &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: "node-1", Samples: []*inventoryv1.GpuSample{{Uuid: "GPU-a", EnforcedLimitMw: 300_000}}}
	resp, err := x.agent.ReportSamples(ctx, req)
	if err != nil || !resp.GetRegisterRequired() || len(resp.GetLimits()) != 0 {
		t.Errorf("a report with X's token after the move = %v, %v; want no limits and a request to register", resp, err)
	}
	_, err = x.agent.RegisterNode(ctx, move)
	wantCode(t, err, codes.FailedPrecondition)

	// A server of the simulated side moves the same way, and back.
	h.register(t, "c1", "sim-1", "GPU-sim")
	h.clock.Advance(6 * time.Second)
	y.register(t, "c1", "sim-1", "GPU-sim")
	if got := servers(h.listNodes(t, true)); len(got) != 0 {
		t.Errorf("the simulated side's servers after its server moved to Y = %v, want none", got)
	}
	h.clock.Advance(6 * time.Second)
	h.register(t, "c1", "sim-1", "GPU-sim")
	if got := servers(h.listNodes(t, false)); !slices.Equal(got, []string{"c1/sim-1[GPU-sim=0]"}) {
		t.Errorf("the simulated side's servers after its server came back = %v", got)
	}
}

// Two agents with different tokens run on one server. The first keeps the
// server for as long as it reports, and at no moment is a GPU in two
// sites.
func TestTwoAgentsWithDifferentTokensOnOneServer(t *testing.T) {
	h := newHarness(t)
	x, y := h.newRealSite(t), h.newRealSite(t)
	ctx := context.Background()
	gpus := []string{"GPU-a", "GPU-b"}
	reg := registrationOf("c1", "node-1", 0, gpus...)

	// holders says which sites list each GPU.
	check := func(when string, want *realSite) {
		t.Helper()
		in := map[string][]int64{}
		for _, site := range []int64{0, x.id, y.id} {
			resp, err := h.query.ListNodes(ctx, &inventoryv1.ListNodesRequest{SiteId: site})
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range resp.GetNodes() {
				for _, g := range n.GetGpus() {
					in[g.GetInfo().GetUuid()] = append(in[g.GetInfo().GetUuid()], site)
				}
			}
		}
		for _, uuid := range gpus {
			if got := in[uuid]; len(got) != 1 || got[0] != want.id {
				t.Fatalf("%s: %s is in the sites %v, want site %d alone", when, uuid, got, want.id)
			}
		}
	}
	// agent is one step of an agent: it reports, and registers when it
	// is asked to or when it is not yet registered. It says whether the
	// site has the server after it.
	agent := func(s *realSite, registered bool) bool {
		t.Helper()
		if registered {
			resp, err := s.agent.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{
				Cluster: "c1", NodeName: "node-1",
				Samples: []*inventoryv1.GpuSample{{Uuid: "GPU-a", EnforcedLimitMw: 300_000}, {Uuid: "GPU-b", EnforcedLimitMw: 300_000}},
			})
			if err != nil {
				t.Fatalf("site %d: report: %v", s.id, err)
			}
			if !resp.GetRegisterRequired() {
				return true
			}
		}
		_, err := s.agent.RegisterNode(ctx, reg)
		switch codeOf(err) {
		case codes.OK:
			return true
		case codes.FailedPrecondition:
			return false
		}
		t.Fatalf("site %d: register: %v", s.id, err)
		return false
	}

	// X's agent is first. Both run for two minutes, a second apart, each
	// every 2 s: Y's never gets the server.
	hasX, hasY := agent(x, false), false
	check("at the start", x)
	for i := range 60 {
		h.clock.Advance(time.Second)
		hasY = agent(y, hasY)
		check(fmt.Sprintf("after Y's try %d", i+1), x)
		h.clock.Advance(time.Second)
		hasX = agent(x, hasX)
		check(fmt.Sprintf("after X's report %d", i+1), x)
		if !hasX || hasY {
			t.Fatalf("round %d: X has the server: %t, Y has it: %t; want X alone", i+1, hasX, hasY)
		}
	}

	// X's agent stops. Y's goes on trying, and gets the server once X has
	// not heard from it for the stale window of 5 s: not before.
	for i := range 2 {
		h.clock.Advance(2 * time.Second)
		if hasY = agent(y, hasY); hasY {
			t.Fatalf("%d s after X's agent stopped Y has the server, want it held for 5 s", 2*(i+1))
		}
		check(fmt.Sprintf("%d s after X's agent stopped", 2*(i+1)), x)
	}
	h.clock.Advance(2 * time.Second)
	if hasY = agent(y, hasY); !hasY {
		t.Fatal("6 s after X's agent stopped Y still does not have the server")
	}
	check("once Y has the server", y)

	// X's agent starts again. Now Y's is the first, and keeps the server.
	hasX = true
	for i := range 10 {
		h.clock.Advance(time.Second)
		hasX = agent(x, hasX)
		check(fmt.Sprintf("after X's try %d to take the server back", i+1), y)
		h.clock.Advance(time.Second)
		hasY = agent(y, hasY)
		if hasX || !hasY {
			t.Fatalf("round %d after the move: X has the server: %t, Y has it: %t; want Y alone", i+1, hasX, hasY)
		}
	}

	// Both at the same moment, with neither holding the server: one wins,
	// and the GPUs are in one site.
	z := h.newRealSite(t)
	h.clock.Advance(time.Minute)
	errs := make(chan error, 2)
	for _, s := range []*realSite{x, z} {
		go func() {
			_, err := s.agent.RegisterNode(ctx, reg)
			errs <- err
		}()
	}
	first, second := codeOf(<-errs), codeOf(<-errs)
	oneTaken := (first == codes.OK && second == codes.FailedPrecondition) || (first == codes.FailedPrecondition && second == codes.OK)
	if !oneTaken {
		t.Fatalf("two registrations at the same moment: %s and %s, want one taken and one refused", first, second)
	}
	in := 0
	for _, site := range []int64{0, x.id, y.id, z.id} {
		resp, err := h.query.ListNodes(ctx, &inventoryv1.ListNodesRequest{SiteId: site})
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range resp.GetNodes() {
			in += len(n.GetGpus())
		}
	}
	if in != len(gpus) {
		t.Errorf("after two registrations at the same moment the sites list %d GPUs, want %d", in, len(gpus))
	}
}
