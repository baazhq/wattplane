// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager_test

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

func TestARealSiteStaysTheOneOpenSite(t *testing.T) {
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

	// No real site is made while a replay runs.
	run := h.createRun(t, testRun())
	_, err = create("live")
	wantCode(t, err, codes.FailedPrecondition)
	if _, err := h.runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{Id: run.GetId(), Outcome: _failed, Failure: "stopped for the test"}); err != nil {
		t.Fatal(err)
	}

	// A real site opens when it is made, and the controller is told its
	// source and its kind of place.
	live, err := create("live")
	if err != nil || !live.GetOpen() || live.GetSettings()["site.source"] != "live" {
		t.Fatalf("a real site = %v, %v; want it open with site.source live", live, err)
	}
	h.update(t, "site.name", "Rooftop", "site.place", "rack", "site.connection_limit", "28000")
	cs := h.snapshot(t).GetSettings()
	if cs.GetSiteSource() != "live" || cs.GetSitePlace() != "rack" || cs.GetConnectionLimitMw() != 28_000_000 {
		t.Errorf("the controller's settings on a real rack = %v", cs)
	}

	// While it exists: no site is made, real or simulated, no other site
	// is opened, and no replay starts. Opening the real site is fine.
	for _, source := range []string{"", "simulation", "live"} {
		_, err = create(source)
		wantCode(t, err, codes.FailedPrecondition)
	}
	_, err = h.sites.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: plain.GetId()})
	wantCode(t, err, codes.FailedPrecondition)
	if _, err := h.sites.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: live.GetId()}); err != nil {
		t.Errorf("opening the real site: %v", err)
	}
	_, err = h.runs.CreateRun(ctx, &inventoryv1.CreateRunRequest{Run: testRun()})
	wantCode(t, err, codes.FailedPrecondition)
	if got := sites(); len(got) != 3 || !got[2].GetOpen() {
		t.Fatalf("the sites after the refusals = %v, want three with the real one open", got)
	}

	// A simulated site that is not open can still be deleted.
	if _, err := h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: sim.GetId()}); err != nil {
		t.Errorf("deleting a closed simulated site: %v", err)
	}

	// On real GPUs while limits are being set the real site is not
	// deleted. Simulated GPUs do not hold it.
	h.registerMode(t, inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS, "real-1", "GPU-real-1")
	h.update(t, "agent.limit_mode", "autonomous")
	_, err = h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: live.GetId()})
	wantCode(t, err, codes.FailedPrecondition)
	_, err = h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{})
	wantCode(t, err, codes.FailedPrecondition)
	if got := sites(); len(got) != 2 {
		t.Fatalf("the sites after a refused delete = %v, want two", got)
	}

	// After limits stop it is deleted, and the first site opens again.
	h.update(t, "agent.limit_mode", "recommend")
	if _, err := h.sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: live.GetId()}); err != nil {
		t.Fatalf("deleting the real site: %v", err)
	}
	if _, err := h.sites.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: plain.GetId()}); err != nil {
		t.Errorf("opening the first site after the real one is deleted: %v", err)
	}
	if got := h.snapshot(t).GetSettings(); got.GetSiteSource() != "" || got.GetSitePlace() != "" {
		t.Errorf("the controller's settings after the real site is deleted = %v", got)
	}

	// A real site is not made on real GPUs while limits are being set; a
	// simulated one is.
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
