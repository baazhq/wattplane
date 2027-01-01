// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// sent runs nameSite on req for the site id and returns what was sent.
func sent(t *testing.T, id int64, req any) any {
	t.Helper()
	var got any
	invoker := func(_ context.Context, _ string, r, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		got = r
		return nil
	}
	if err := nameSite(withSite(context.Background(), id), "/x", req, nil, nil, invoker); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSiteFlagNamesTheSiteInCallsAboutASite(t *testing.T) {
	if got := sent(t, 3, &inventoryv1.ListSettingsRequest{}).(*inventoryv1.ListSettingsRequest); got.GetSiteId() != 3 {
		t.Errorf("ListSettings for -site 3 names site %d", got.GetSiteId())
	}
	if got := sent(t, 3, &inventoryv1.ListNodesRequest{}).(*inventoryv1.ListNodesRequest); got.GetSiteId() != 3 {
		t.Errorf("ListNodes for -site 3 names site %d", got.GetSiteId())
	}
	if got := sent(t, 0, &inventoryv1.UpdateSettingsRequest{}).(*inventoryv1.UpdateSettingsRequest); got.GetSiteId() != 0 {
		t.Errorf("UpdateSettings with no -site names site %d, want the simulated side", got.GetSiteId())
	}
	// A call that does not ask for a site is sent as it is.
	sent(t, 3, &inventoryv1.GetBudgetStatusRequest{})
	sent(t, 3, &inventoryv1.ListSitesRequest{})
}

func TestSitesListsEachSiteWithItsID(t *testing.T) {
	var out bytes.Buffer
	err := printSites(&out, []*inventoryv1.Site{
		{Id: 1, Settings: map[string]string{"site.name": "First site", "site.place": "solar_battery"}},
		{Id: 4, Real: true, Settings: map[string]string{"site.name": "Lab rack", "site.place": "rack"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want a heading and two sites:\n%s", len(lines), out.String())
	}
	if f := strings.Fields(lines[1]); f[0] != "1" || f[len(f)-2] != "simulated" || f[len(f)-1] != "none" {
		t.Errorf("simulated site: %q", lines[1])
	}
	if strings.Join(strings.Fields(lines[2]), " ") != "4 Lab rack rack real -site 4" {
		t.Errorf("real site: %q", lines[2])
	}
}

func TestSiteFlagIsReadBeforeTheCommand(t *testing.T) {
	err := run(context.Background(), []string{"-site", "-2", "settings"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "-site -2") {
		t.Errorf("a negative -site: %v", err)
	}
}
