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

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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

// about makes every call the console makes about a site.
func about(t *testing.T, inv Inventory) {
	t.Helper()
	ctx := context.Background()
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

// With a real site, every call of the console about a site names it: the
// one made first when there are two. It is shown as the open site, and
// the console refuses to open another site, make a site or start a
// replay, though the inventory manager would take each. With no real
// site the calls name none, which is the simulated side.
func TestTheConsoleNamesTheRealSiteInItsCalls(t *testing.T) {
	ctx := context.Background()
	inv := &manySites{sites: []*inventoryv1.Site{
		{Id: 1, Open: true, Settings: map[string]string{"site.name": "First site"}},
		{Id: 7, Real: true, Settings: map[string]string{"site.source": "live", "site.name": "Lab rack"}},
		{Id: 9, Real: true, Settings: map[string]string{"site.source": "live", "site.name": "Second rack"}},
	}}
	one := &oneSite{Inventory: inv}

	about(t, one)
	got := inv.calls()
	slices.Sort(got)
	want := []string{"EnsureSiteToken=7", "ListDecisions=7", "ListNodePower=7", "ListNodes=7", "ListOutsideBudgets=7",
		"ListSamples=7", "ListSettings=7", "ListSupplyReadings=7", "UpdateSettings=7"}
	if !slices.Equal(got, want) {
		t.Errorf("with real sites 7 and 9 the calls named\n %v, want\n %v", got, want)
	}

	// The real site made first is the open site of the list.
	resp, err := one.ListSites(ctx, &inventoryv1.ListSitesRequest{})
	if err != nil || len(resp.GetSites()) != 3 {
		t.Fatalf("the sites = %v, %v", resp, err)
	}
	for _, st := range resp.GetSites() {
		if st.GetOpen() != (st.GetId() == 7) {
			t.Errorf("site %d is shown open: %t; want site 7 alone", st.GetId(), st.GetOpen())
		}
	}

	// What the pages refuse while a real site exists never reaches the
	// inventory manager.
	_, err = one.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: 1})
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("open the first site: %v, want FAILED_PRECONDITION", err)
	}
	_, err = one.CreateSite(ctx, &inventoryv1.CreateSiteRequest{Source: "simulation"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("make a site: %v, want FAILED_PRECONDITION", err)
	}
	_, err = one.CreateSite(ctx, &inventoryv1.CreateSiteRequest{Source: "live"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("make a second real site: %v, want FAILED_PRECONDITION", err)
	}
	_, err = one.CreateRun(ctx, &inventoryv1.CreateRunRequest{})
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("start a replay: %v, want FAILED_PRECONDITION", err)
	}
	if len(inv.taken) != 0 {
		t.Errorf("the inventory manager was called: %v", inv.taken)
	}

	// "Delete site" deletes the real site followed, and then the calls
	// name the next: with two real sites, the one made first.
	if _, err := one.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := inv.calls(); !slices.Equal(got, []string{"DeleteSite=7"}) {
		t.Errorf("Delete site named %v, want site 7", got)
	}
	if _, err := one.ListNodes(ctx, &inventoryv1.ListNodesRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := inv.calls(); !slices.Equal(got, []string{"ListNodes=9"}) {
		t.Errorf("after site 7 is deleted the call named %v, want site 9", got)
	}

	// With no real site the calls name none, and nothing is refused.
	if _, err := one.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{}); err != nil {
		t.Fatal(err)
	}
	inv.calls()
	about(t, one)
	for _, call := range inv.calls() {
		if !strings.HasSuffix(call, "=0") {
			t.Errorf("with no real site: %s, want no site named", call)
		}
	}
	if _, err := one.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: 1}); err != nil {
		t.Errorf("open the first site with no real site: %v", err)
	}
	if _, err := one.CreateRun(ctx, &inventoryv1.CreateRunRequest{}); err != nil {
		t.Errorf("start a replay with no real site: %v", err)
	}
	if _, err := one.CreateSite(ctx, &inventoryv1.CreateSiteRequest{}); err != nil {
		t.Errorf("make a site with no real site: %v", err)
	}
	if !slices.Equal(inv.taken, []string{"OpenSite", "CreateRun", "CreateSite"}) {
		t.Errorf("the inventory manager took %v", inv.taken)
	}
}

// The install command for a real site carries that site's token, not the
// install's own.
func TestTheInstallCommandOfARealSiteCarriesItsToken(t *testing.T) {
	inv := &manySites{sites: []*inventoryv1.Site{{Id: 1, Open: true}}}
	one := &oneSite{Inventory: inv}
	s := &Server{inv: one, one: one, tokens: map[int64]string{}}
	s.cfg.TokenKey = []byte(_testTokenKey)
	s.cfg.Timeout = _realSiteMaxAge
	s.cfg.AgentChart, s.cfg.AgentInventory = _testChart, "inventory.example:9090"
	s.cfg.Logger = log.New(io.Discard, "", 0)
	command := func() string {
		t.Helper()
		var p page
		s.withInstall(context.Background(), &p)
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

	installs := command()
	if want := "--set site.token=" + token(0); !strings.HasSuffix(installs, want) {
		t.Errorf("with no real site the command is\n%s\nwant it to end with the install's own token, %s", installs, want)
	}

	// A real site is made: the command now carries its token.
	inv.mu.Lock()
	inv.sites = append(inv.sites, &inventoryv1.Site{Id: 7, Real: true})
	inv.mu.Unlock()
	one.forget()
	real := command()
	if want := "--set site.token=" + token(7); !strings.HasSuffix(real, want) {
		t.Errorf("with a real site the command is\n%s\nwant it to end with the site's token, %s", real, want)
	}
	if token(7) == token(0) {
		t.Error("the real site's token is the install's own")
	}
	if again := command(); again != real {
		t.Errorf("the command changed between two pages:\n%s\n%s", real, again)
	}

	// With the site gone the install's own token is shown again.
	inv.mu.Lock()
	inv.sites = inv.sites[:1]
	inv.mu.Unlock()
	one.forget()
	if again := command(); again != installs {
		t.Errorf("after the real site is gone the command is\n%s\nwant the first one\n%s", again, installs)
	}
}
