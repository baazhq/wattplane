// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager_test

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// A real site is made beside the simulated side: it is never the open
// site, and opening a site, making a site and a replay go on as if it
// were not there. This was TestARealSiteStaysTheOneOpenSite while an
// install had one real site at the most.
func TestARealSiteIsMadeBesideTheSimulatedSide(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	create := func(source string) (*inventoryv1.Site, error) {
		resp, err := h.sites.CreateSite(ctx, &inventoryv1.CreateSiteRequest{Source: source})
		return resp.GetSite(), err
	}
	sites := func() []*inventoryv1.Site {
		t.Helper()
		resp, err := h.sites.ListSites(ctx, &inventoryv1.ListSitesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return resp.GetSites()
	}
	snapshot := func(site int64) *inventoryv1.ControllerSettings {
		t.Helper()
		resp, err := h.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{SiteId: site})
		if err != nil {
			t.Fatal(err)
		}
		return resp.GetSettings()
	}
	set := func(site int64, pairs ...string) {
		t.Helper()
		req := changes(pairs...)
		req.SiteId = site
		if _, err := h.sets.UpdateSettings(ctx, req); err != nil {
			t.Fatalf("site %d: update %v: %v", site, pairs, err)
		}
	}

	// A site made with no source stores none, a simulated one stores it,
	// and neither reaches the controller as live.
	plain, err := create("")
	if err != nil || plain.GetSettings()["site.source"] != "" {
		t.Fatalf("a site with no source = %v, %v; want no site.source", plain, err)
	}
	if got := h.snapshot(t).GetSettings().GetSiteSource(); got != "" {
		t.Errorf("the controller's site source with none stored = %q, want none", got)
	}
	sim, err := create("simulation")
	if err != nil || sim.GetSettings()["site.source"] != "simulation" {
		t.Fatalf("a simulated site = %v, %v; want site.source simulation", sim, err)
	}
	_, err = create("replay")
	wantCode(t, err, codes.InvalidArgument)

	// The source is set when the site is made and never changed.
	_, err = h.sets.UpdateSettings(ctx, changes("site.source", "live"))
	wantCode(t, err, codes.InvalidArgument)
	_, err = h.sets.UpdateSettings(ctx, changes("site.source", ""))
	wantCode(t, err, codes.InvalidArgument)

	// A real site is made while a replay runs, and the replay goes on.
	run := h.createRun(t, testRun())
	live, err := create("live")
	if err != nil || live.GetOpen() || !live.GetReal() || live.GetSettings()["site.source"] != "live" {
		t.Fatalf("a real site = %v, %v; want it real, not open, with site.source live", live, err)
	}
	if got := h.listRuns(t, inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING); len(got) != 1 || got[0].GetId() != run.GetId() {
		t.Errorf("the going runs after a real site was made = %v, want the one run", got)
	}
	if _, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: run.GetId(), Outcome: _failed, Failure: "stopped for the test"}); err != nil {
		t.Fatal(err)
	}

	// The controller is told the real site's source and its kind of place
	// when it asks for that site, and the simulated side's otherwise.
	set(live.GetId(), "site.name", "Rooftop", "site.place", "rack", "site.connection_limit", "28000")
	cs := snapshot(live.GetId())
	if cs.GetSiteSource() != "live" || cs.GetSitePlace() != "rack" || cs.GetConnectionLimitMw() != 28_000_000 {
		t.Errorf("the controller's settings on a real rack = %v", cs)
	}
	if got := h.snapshot(t).GetSettings(); got.GetSiteSource() != "simulation" || got.GetSitePlace() != "" {
		t.Errorf("the controller's settings of the simulated side beside a real rack = %v", got)
	}

	// While it exists: sites are made, real or simulated, another site is
	// opened, and a replay starts. Opening the real site changes nothing.
	second, err := create("live")
	if err != nil || !second.GetReal() {
		t.Fatalf("a second real site = %v, %v", second, err)
	}
	if _, err := create("simulation"); err != nil {
		t.Errorf("a simulated site beside a real one: %v", err)
	}
	opened, err := h.sites.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: plain.GetId()})
	if err != nil || !opened.GetSite().GetOpen() {
		t.Errorf("opening the first site beside a real one = %v, %v", opened, err)
	}
	if got, err := h.sites.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: live.GetId()}); err != nil || got.GetSite().GetOpen() {
		t.Errorf("opening the real site = %v, %v; want it as it is, not open", got, err)
	}
	beside := h.createRun(t, testRun())
	if _, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: beside.GetId(), Outcome: _failed, Failure: "stopped for the test"}); err != nil {
		t.Fatal(err)
	}
	got := sites()
	if len(got) != 5 {
		t.Fatalf("the sites = %v, want five", got)
	}
	for _, st := range got {
		if st.GetOpen() != (st.GetId() == plain.GetId()) {
			t.Errorf("site %d open = %t, want the first site alone open", st.GetId(), st.GetOpen())
		}
	}
	if s := snapshot(live.GetId()); s.GetSitePlace() != "rack" {
		t.Errorf("the real rack's settings after the simulated side changed = %v", s)
	}

	// A simulated site that is not open can still be deleted, and so can
	// the second real site.
	if _, err := h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: sim.GetId()}); err != nil {
		t.Errorf("deleting a closed simulated site: %v", err)
	}
	if _, err := h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: second.GetId()}); err != nil {
		t.Errorf("deleting the second real site: %v", err)
	}

	// On its real GPUs while limits are being set the real site is not
	// deleted. Limits set on the simulated side do not hold it.
	token := h.token(t, live.GetId(), inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_AGENT)
	agent := inventoryv1.NewAgentServiceClient(h.dial(t, grpc.WithPerRPCCredentials(sitetoken.Credentials(token))))
	if _, err := agent.RegisterNode(ctx, registrationOf("c1", "real-1", inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, "GPU-real-1")); err != nil {
		t.Fatal(err)
	}
	set(live.GetId(), "agent.limit_mode", "autonomous")
	_, err = h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: live.GetId()})
	wantCode(t, err, codes.FailedPrecondition)
	if got := sites(); len(got) != 3 {
		t.Fatalf("the sites after a refused delete = %v, want three", got)
	}

	// After limits stop it is deleted. The first site is still open.
	set(live.GetId(), "agent.limit_mode", "recommend")
	if _, err := h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: live.GetId()}); err != nil {
		t.Fatalf("deleting the real site: %v", err)
	}
	if got := sites(); len(got) != 2 || !got[0].GetOpen() {
		t.Errorf("the sites after the real one is deleted = %v, want the first site open", got)
	}
	if got := h.snapshot(t).GetSettings(); got.GetSiteSource() != "" || got.GetSitePlace() != "" {
		t.Errorf("the controller's settings after the real site is deleted = %v", got)
	}

	// A real site is not made while limits are being set on real GPUs of
	// the simulated side; a simulated one is.
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, "real-2", "GPU-real-2")
	h.update(t, "agent.limit_mode", "autonomous")
	_, err = create("live")
	wantCode(t, err, codes.FailedPrecondition)
	if _, err := create("simulation"); err != nil {
		t.Errorf("a simulated site while limits are being set: %v", err)
	}
}

func TestSimulatedGPUsDoNotHoldARealSite(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	req := &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{Cluster: "c1", Name: "sim-1", LimitMode: inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, SimulatedPower: true},
		Gpus: []*inventoryv1.GpuInfo{gpuInfo("GPU-sim-1", 0)},
	}
	if _, err := h.agent.RegisterNode(ctx, req); err != nil {
		t.Fatal(err)
	}
	h.update(t, "agent.limit_mode", "autonomous")
	made, err := h.sites.CreateSite(ctx, &inventoryv1.CreateSiteRequest{Source: "live"})
	if err != nil {
		t.Fatalf("a real site on simulated GPUs while limits are set: %v", err)
	}
	if _, err := h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: made.GetSite().GetId()}); err != nil {
		t.Errorf("deleting it: %v", err)
	}
}
