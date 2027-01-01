// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"bytes"
	"context"
	"io"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// manySites is an inventory manager that keeps real sites beside the
// simulated side and refuses nothing, as far as the console's calls about
// a site go. It notes the site each call named.
type manySites struct {
	Inventory

	mu    sync.Mutex
	sites []*inventoryv1.Site
	// named is "Call=site id" for each call that names a site, in order,
	// and taken the calls on the sites and runs that reached it.
	named, taken []string
	// tokens is the token kept for each site, by id.
	tokens map[int64]*inventoryv1.SiteToken
}

func (m *manySites) note(call string, site int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.named = append(m.named, call+"="+strconv.FormatInt(site, 10))
}

func (m *manySites) calls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.named
	m.named = nil
	return out
}

func (m *manySites) ListSites(context.Context, *inventoryv1.ListSitesRequest, ...grpc.CallOption) (*inventoryv1.ListSitesResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	resp := &inventoryv1.ListSitesResponse{}
	for _, st := range m.sites {
		resp.Sites = append(resp.Sites, proto.Clone(st).(*inventoryv1.Site))
	}
	return resp, nil
}

func (m *manySites) ListNodes(_ context.Context, in *inventoryv1.ListNodesRequest, _ ...grpc.CallOption) (*inventoryv1.ListNodesResponse, error) {
	m.note("ListNodes", in.GetSiteId())
	return &inventoryv1.ListNodesResponse{}, nil
}

func (m *manySites) ListSupplyReadings(_ context.Context, in *inventoryv1.ListSupplyReadingsRequest, _ ...grpc.CallOption) (*inventoryv1.ListSupplyReadingsResponse, error) {
	m.note("ListSupplyReadings", in.GetSiteId())
	return &inventoryv1.ListSupplyReadingsResponse{}, nil
}

func (m *manySites) ListDecisions(_ context.Context, in *inventoryv1.ListDecisionsRequest, _ ...grpc.CallOption) (*inventoryv1.ListDecisionsResponse, error) {
	m.note("ListDecisions", in.GetSiteId())
	return &inventoryv1.ListDecisionsResponse{}, nil
}

func (m *manySites) ListSamples(_ context.Context, in *inventoryv1.ListSamplesRequest, _ ...grpc.CallOption) (*inventoryv1.ListSamplesResponse, error) {
	m.note("ListSamples", in.GetSiteId())
	return &inventoryv1.ListSamplesResponse{}, nil
}

func (m *manySites) ListNodePower(_ context.Context, in *inventoryv1.ListNodePowerRequest, _ ...grpc.CallOption) (*inventoryv1.ListNodePowerResponse, error) {
	m.note("ListNodePower", in.GetSiteId())
	return &inventoryv1.ListNodePowerResponse{}, nil
}

func (m *manySites) ListOutsideBudgets(_ context.Context, in *inventoryv1.ListOutsideBudgetsRequest, _ ...grpc.CallOption) (*inventoryv1.ListOutsideBudgetsResponse, error) {
	m.note("ListOutsideBudgets", in.GetSiteId())
	return &inventoryv1.ListOutsideBudgetsResponse{}, nil
}

func (m *manySites) ListSettings(_ context.Context, in *inventoryv1.ListSettingsRequest, _ ...grpc.CallOption) (*inventoryv1.ListSettingsResponse, error) {
	m.note("ListSettings", in.GetSiteId())
	return &inventoryv1.ListSettingsResponse{}, nil
}

func (m *manySites) UpdateSettings(_ context.Context, in *inventoryv1.UpdateSettingsRequest, _ ...grpc.CallOption) (*inventoryv1.UpdateSettingsResponse, error) {
	m.note("UpdateSettings", in.GetSiteId())
	return &inventoryv1.UpdateSettingsResponse{}, nil
}

func (m *manySites) EnsureSiteToken(_ context.Context, in *inventoryv1.EnsureSiteTokenRequest, _ ...grpc.CallOption) (*inventoryv1.EnsureSiteTokenResponse, error) {
	m.note("EnsureSiteToken", in.GetSiteId())
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tokens == nil {
		m.tokens = map[int64]*inventoryv1.SiteToken{}
	}
	if m.tokens[in.GetSiteId()] == nil {
		m.tokens[in.GetSiteId()] = &inventoryv1.SiteToken{Nonce: in.GetNonce(), TokenHash: in.GetTokenHash()}
	}
	return &inventoryv1.EnsureSiteTokenResponse{Token: m.tokens[in.GetSiteId()]}, nil
}

func (m *manySites) take(call string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.taken = append(m.taken, call)
}

func (m *manySites) CreateSite(context.Context, *inventoryv1.CreateSiteRequest, ...grpc.CallOption) (*inventoryv1.CreateSiteResponse, error) {
	m.take("CreateSite")
	return &inventoryv1.CreateSiteResponse{Site: &inventoryv1.Site{Id: 50}}, nil
}

func (m *manySites) OpenSite(_ context.Context, in *inventoryv1.OpenSiteRequest, _ ...grpc.CallOption) (*inventoryv1.OpenSiteResponse, error) {
	m.take("OpenSite")
	return &inventoryv1.OpenSiteResponse{Site: &inventoryv1.Site{Id: in.GetSiteId()}}, nil
}

func (m *manySites) DeleteSite(_ context.Context, in *inventoryv1.DeleteSiteRequest, _ ...grpc.CallOption) (*inventoryv1.DeleteSiteResponse, error) {
	m.note("DeleteSite", in.GetSiteId())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sites = slices.DeleteFunc(m.sites, func(st *inventoryv1.Site) bool { return st.GetId() == in.GetSiteId() })
	return &inventoryv1.DeleteSiteResponse{}, nil
}

func (m *manySites) CreateRun(context.Context, *inventoryv1.CreateRunRequest, ...grpc.CallOption) (*inventoryv1.CreateRunResponse, error) {
	m.take("CreateRun")
	return &inventoryv1.CreateRunResponse{Run: &inventoryv1.Run{Id: 1}}, nil
}

// aboutIn makes every call the console makes about a site, from a page
// of the site in ctx.
func aboutIn(ctx context.Context, t *testing.T, inv Inventory) {
	t.Helper()
	for name, call := range map[string]func() error{
		"ListNodes": func() error { _, err := inv.ListNodes(ctx, &inventoryv1.ListNodesRequest{}); return err },
		"ListSupplyReadings": func() error {
			_, err := inv.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{})
			return err
		},
		"ListDecisions": func() error { _, err := inv.ListDecisions(ctx, &inventoryv1.ListDecisionsRequest{}); return err },
		"ListSamples":   func() error { _, err := inv.ListSamples(ctx, &inventoryv1.ListSamplesRequest{}); return err },
		"ListNodePower": func() error { _, err := inv.ListNodePower(ctx, &inventoryv1.ListNodePowerRequest{}); return err },
		"ListOutsideBudgets": func() error {
			_, err := inv.ListOutsideBudgets(ctx, &inventoryv1.ListOutsideBudgetsRequest{})
			return err
		},
		"ListSettings":   func() error { _, err := inv.ListSettings(ctx, &inventoryv1.ListSettingsRequest{}); return err },
		"UpdateSettings": func() error { _, err := inv.UpdateSettings(ctx, &inventoryv1.UpdateSettingsRequest{}); return err },
		"EnsureSiteToken": func() error {
			_, err := inv.EnsureSiteToken(ctx, &inventoryv1.EnsureSiteTokenRequest{})
			return err
		},
	} {
		if err := call(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The console names the site of the page in every call that is a site's
// own: the site in the page's address, and none on the simulated side.
// Nothing is refused beside a real site.
func TestTheConsoleNamesTheSiteOfThePageInItsCalls(t *testing.T) {
	inv := &manySites{sites: []*inventoryv1.Site{
		{Id: 1, Open: true, Settings: map[string]string{"site.name": "First site"}},
		{Id: 7, Real: true, Settings: map[string]string{"site.source": "live", "site.name": "Lab rack"}},
		{Id: 9, Real: true, Settings: map[string]string{"site.source": "live", "site.name": "Second rack"}},
	}}
	by := &bySite{Inventory: inv}
	named := func(ctx context.Context, site string) {
		t.Helper()
		aboutIn(ctx, t, by)
		got := inv.calls()
		slices.Sort(got)
		var want []string
		for _, call := range []string{"EnsureSiteToken", "ListDecisions", "ListNodePower", "ListNodes", "ListOutsideBudgets",
			"ListSamples", "ListSettings", "ListSupplyReadings", "UpdateSettings"} {
			want = append(want, call+"="+site)
		}
		if !slices.Equal(got, want) {
			t.Errorf("for site %s the calls named\n %v, want\n %v", site, got, want)
		}
	}
	ctx := context.Background()
	named(ctx, "0")
	named(withSite(ctx, 7), "7")
	named(withSite(ctx, 9), "9")

	// The site of the page is the open site of the list, and a real
	// site is never open on a page of another.
	for _, c := range []struct {
		ctx  context.Context
		open int64
	}{{ctx, 1}, {withSite(ctx, 7), 7}, {withSite(ctx, 9), 9}} {
		resp, err := by.ListSites(c.ctx, &inventoryv1.ListSitesRequest{})
		if err != nil || len(resp.GetSites()) != 3 {
			t.Fatalf("the sites = %v, %v", resp, err)
		}
		for _, st := range resp.GetSites() {
			if st.GetOpen() != (st.GetId() == c.open) {
				t.Errorf("on a page of site %d, site %d is shown open: %t", c.open, st.GetId(), st.GetOpen())
			}
		}
	}

	// Beside two real sites a simulated site opens, a site is made and
	// a replay starts.
	if _, err := by.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: 1}); err != nil {
		t.Errorf("open the first site: %v", err)
	}
	if _, err := by.CreateRun(ctx, &inventoryv1.CreateRunRequest{}); err != nil {
		t.Errorf("start a replay: %v", err)
	}
	if _, err := by.CreateSite(ctx, &inventoryv1.CreateSiteRequest{}); err != nil {
		t.Errorf("make a site: %v", err)
	}
	if !slices.Equal(inv.taken, []string{"OpenSite", "CreateRun", "CreateSite"}) {
		t.Errorf("the inventory manager took %v", inv.taken)
	}

	// "Delete site" deletes the site of the page and no other.
	inv.calls()
	if _, err := by.DeleteSite(withSite(ctx, 9), &inventoryv1.DeleteSiteRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := inv.calls(); !slices.Equal(got, []string{"DeleteSite=9"}) {
		t.Errorf("Delete site named %v, want site 9", got)
	}
}

// The install command of a real site's page carries that site's token,
// and the simulated side's the install's own.
func TestTheInstallCommandOfARealSiteCarriesItsToken(t *testing.T) {
	inv := &manySites{sites: []*inventoryv1.Site{{Id: 1, Open: true}, {Id: 7, Real: true}, {Id: 9, Real: true}}}
	s := &Server{inv: &bySite{Inventory: inv}, tokens: map[int64]string{}}
	s.cfg.TokenKey = []byte(_testTokenKey)
	s.cfg.Timeout = 3 * time.Second
	s.cfg.AgentChart, s.cfg.AgentInventory = _testChart, "inventory.example:9090"
	s.cfg.Logger = log.New(io.Discard, "", 0)
	command := func(site int64) string {
		t.Helper()
		var p page
		s.withInstall(withSite(context.Background(), site), &p)
		if p.InstallProblem != "" || p.Install == "" {
			t.Fatalf("the install command: %q, problem %q", p.Install, p.InstallProblem)
		}
		return p.Install
	}
	token := func(site int64) string {
		t.Helper()
		stored := inv.tokens[site]
		made := sitetoken.Make(s.cfg.TokenKey, stored.GetNonce())
		if stored == nil || !bytes.Equal(sitetoken.Hash(made), stored.GetTokenHash()) {
			t.Fatalf("site %d has no token the console's key makes", site)
		}
		return made
	}
	seen := map[string]int64{}
	for _, site := range []int64{0, 7, 9} {
		got := command(site)
		if want := "--set site.token=" + token(site); !strings.HasSuffix(got, want) {
			t.Errorf("the command of site %d is\n%s\nwant it to end with %s", site, got, want)
		}
		if other, ok := seen[token(site)]; ok {
			t.Errorf("sites %d and %d have one token", other, site)
		}
		seen[token(site)] = site
		if again := command(site); again != got {
			t.Errorf("the command of site %d changed between two pages", site)
		}
	}
}
