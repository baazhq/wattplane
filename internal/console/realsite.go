// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"strconv"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// siteKey is the key of the real site a request is for, in its context.
type siteKey struct{}

// withSite returns ctx for the real site id: the site in use.
func withSite(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, siteKey{}, id)
}

// siteIn is the real site ctx is for. Zero means the simulated side.
func siteIn(ctx context.Context) int64 {
	id, _ := ctx.Value(siteKey{}).(int64)
	return id
}

// siteBase is what the address of every page of the site in use starts
// with: "/sites/ID" for a real site, and nothing on the simulated side.
func siteBase(ctx context.Context) string {
	if id := siteIn(ctx); id != 0 {
		return "/sites/" + strconv.FormatInt(id, 10)
	}
	return ""
}

// bySite is the inventory manager as the pages of one site see it.
//
// The inventory manager keeps any number of real sites beside the
// simulated side, each with GPU servers, settings, tokens and a cap of
// its own, and a call about a real site names it. A real site is chosen
// in the browser: its pages carry it in their address, and the request's
// context carries it from there. Choosing one stores nothing.
//
// So bySite names the context's real site in every call about a site,
// and shows it as the open site in the list of sites. With no real site
// in the context the calls are for the simulated side, whose open site
// is the one the inventory manager keeps open for everyone.
type bySite struct {
	Inventory
}

// ListSites shows the site in use as the open site: the context's real
// site, or else the open simulated site.
func (o *bySite) ListSites(ctx context.Context, in *inventoryv1.ListSitesRequest, opts ...grpc.CallOption) (*inventoryv1.ListSitesResponse, error) {
	resp, err := o.Inventory.ListSites(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	id := siteIn(ctx)
	out := &inventoryv1.ListSitesResponse{Sites: make([]*inventoryv1.Site, len(resp.GetSites()))}
	for i, st := range resp.GetSites() {
		shown := &inventoryv1.Site{}
		proto.Merge(shown, st)
		switch {
		case id != 0:
			shown.Open = st.GetId() == id && st.GetReal()
		case st.GetReal():
			shown.Open = false
		}
		out.Sites[i] = shown
	}
	return out, nil
}

// DeleteSite deletes a site. With none named it is the site in use.
func (o *bySite) DeleteSite(ctx context.Context, in *inventoryv1.DeleteSiteRequest, opts ...grpc.CallOption) (*inventoryv1.DeleteSiteResponse, error) {
	if id := siteIn(ctx); in.GetSiteId() == 0 && id != 0 {
		in = &inventoryv1.DeleteSiteRequest{SiteId: id}
	}
	return o.Inventory.DeleteSite(ctx, in, opts...)
}

// sited is a request that names its site.
type sited[T any] interface {
	*T
	proto.Message
	GetSiteId() int64
}

// forSite returns in, naming the context's real site if it names none. A
// request is never changed in place: the caller may send it again.
func forSite[T any, P sited[T]](ctx context.Context, _ *bySite, in P, set func(P, int64)) (P, error) {
	id := siteIn(ctx)
	if in.GetSiteId() != 0 || id == 0 {
		return in, nil
	}
	named := P(new(T))
	proto.Merge(named, in)
	set(named, id)
	return named, nil
}

func (o *bySite) ListNodes(ctx context.Context, in *inventoryv1.ListNodesRequest, opts ...grpc.CallOption) (*inventoryv1.ListNodesResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListNodesRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListNodes(ctx, in, opts...)
}

func (o *bySite) ListSupplyReadings(ctx context.Context, in *inventoryv1.ListSupplyReadingsRequest, opts ...grpc.CallOption) (*inventoryv1.ListSupplyReadingsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListSupplyReadingsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListSupplyReadings(ctx, in, opts...)
}

func (o *bySite) ListDecisions(ctx context.Context, in *inventoryv1.ListDecisionsRequest, opts ...grpc.CallOption) (*inventoryv1.ListDecisionsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListDecisionsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListDecisions(ctx, in, opts...)
}

func (o *bySite) ListSamples(ctx context.Context, in *inventoryv1.ListSamplesRequest, opts ...grpc.CallOption) (*inventoryv1.ListSamplesResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListSamplesRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListSamples(ctx, in, opts...)
}

func (o *bySite) ListNodePower(ctx context.Context, in *inventoryv1.ListNodePowerRequest, opts ...grpc.CallOption) (*inventoryv1.ListNodePowerResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListNodePowerRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListNodePower(ctx, in, opts...)
}

func (o *bySite) ListOutsideBudgets(ctx context.Context, in *inventoryv1.ListOutsideBudgetsRequest, opts ...grpc.CallOption) (*inventoryv1.ListOutsideBudgetsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListOutsideBudgetsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListOutsideBudgets(ctx, in, opts...)
}

func (o *bySite) ListSettings(ctx context.Context, in *inventoryv1.ListSettingsRequest, opts ...grpc.CallOption) (*inventoryv1.ListSettingsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListSettingsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListSettings(ctx, in, opts...)
}

func (o *bySite) UpdateSettings(ctx context.Context, in *inventoryv1.UpdateSettingsRequest, opts ...grpc.CallOption) (*inventoryv1.UpdateSettingsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.UpdateSettingsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.UpdateSettings(ctx, in, opts...)
}

// EnsureSiteToken makes a token of the site in use: the real site's own,
// or the install's on the simulated side.
func (o *bySite) EnsureSiteToken(ctx context.Context, in *inventoryv1.EnsureSiteTokenRequest, opts ...grpc.CallOption) (*inventoryv1.EnsureSiteTokenResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.EnsureSiteTokenRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.EnsureSiteToken(ctx, in, opts...)
}

// controllerStatusURL is where the site controller's status of the site
// in use is asked: its GET /status for the simulated side, and GET
// /status?site=ID for a real site, whose loop is another one.
func (s *Server) controllerStatusURL(ctx context.Context) string {
	if id := siteIn(ctx); id != 0 {
		return s.cfg.ControllerURL + "/status?site=" + strconv.FormatInt(id, 10)
	}
	return s.cfg.ControllerURL + "/status"
}
