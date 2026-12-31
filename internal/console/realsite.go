// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// _realSiteMaxAge is how long the console goes without asking the
// inventory manager again which real site there is.
const _realSiteMaxAge = time.Second

// oneSite is the inventory manager as a console that follows one site at
// a time sees it.
//
// The inventory manager keeps any number of real sites beside the
// simulated side, each with GPU servers, settings, tokens and a cap of
// its own, and a call about a real site names it. The console's pages
// follow one site: the real site, when there is one, and the open
// simulated site otherwise. With two real sites, which only a direct call
// can make, they follow the one made first.
//
// So oneSite names the real site in every call about a site, shows it as
// the open site in the list of sites, and refuses what the pages refuse
// while a real site exists: opening another site, making a site and
// starting a replay. The inventory manager itself no longer refuses
// those.
type oneSite struct {
	Inventory

	mu sync.Mutex
	// id is the real site followed, zero with none, as read at readAt.
	id     int64
	readAt time.Time
}

// follow notes the real site among sites, the one made first, and returns
// its id: zero with none.
func (o *oneSite) follow(sites []*inventoryv1.Site) int64 {
	var id int64
	for _, st := range sites {
		if st.GetReal() {
			id = st.GetId()
			break
		}
	}
	o.mu.Lock()
	o.id, o.readAt = id, time.Now()
	o.mu.Unlock()
	return id
}

// forget makes the next call ask for the sites again: they have changed.
func (o *oneSite) forget() {
	o.mu.Lock()
	o.readAt = time.Time{}
	o.mu.Unlock()
}

// real returns the id of the real site the console follows, or zero when
// there is none and the calls are for the simulated side.
func (o *oneSite) real(ctx context.Context) (int64, error) {
	o.mu.Lock()
	id, fresh := o.id, !o.readAt.IsZero() && time.Since(o.readAt) < _realSiteMaxAge
	o.mu.Unlock()
	if fresh {
		return id, nil
	}
	// A call that cannot tell its site is not made: for the wrong site it
	// would change, or show, what belongs to another.
	resp, err := o.Inventory.ListSites(ctx, &inventoryv1.ListSitesRequest{})
	if err != nil {
		return 0, err
	}
	return o.follow(resp.GetSites()), nil
}

// ListSites shows the real site followed as the open site, and no other.
func (o *oneSite) ListSites(ctx context.Context, in *inventoryv1.ListSitesRequest, opts ...grpc.CallOption) (*inventoryv1.ListSitesResponse, error) {
	resp, err := o.Inventory.ListSites(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	id := o.follow(resp.GetSites())
	if id == 0 {
		return resp, nil
	}
	out := &inventoryv1.ListSitesResponse{Sites: make([]*inventoryv1.Site, len(resp.GetSites()))}
	for i, st := range resp.GetSites() {
		shown := &inventoryv1.Site{}
		proto.Merge(shown, st)
		shown.Open = st.GetId() == id
		out.Sites[i] = shown
	}
	return out, nil
}

// CreateSite makes a site, unless a real site exists.
func (o *oneSite) CreateSite(ctx context.Context, in *inventoryv1.CreateSiteRequest, opts ...grpc.CallOption) (*inventoryv1.CreateSiteResponse, error) {
	id, err := o.real(ctx)
	if err != nil {
		return nil, err
	}
	if id != 0 {
		return nil, status.Error(codes.FailedPrecondition, "a real site exists: delete it before a site is added")
	}
	defer o.forget()
	return o.Inventory.CreateSite(ctx, in, opts...)
}

// OpenSite opens a site, unless a real site exists and it is another.
func (o *oneSite) OpenSite(ctx context.Context, in *inventoryv1.OpenSiteRequest, opts ...grpc.CallOption) (*inventoryv1.OpenSiteResponse, error) {
	id, err := o.real(ctx)
	if err != nil {
		return nil, err
	}
	if id != 0 && in.GetSiteId() != id {
		return nil, status.Error(codes.FailedPrecondition, "a real site exists: delete it before another site is opened")
	}
	defer o.forget()
	resp, err := o.Inventory.OpenSite(ctx, in, opts...)
	if err == nil && id != 0 && resp.GetSite() != nil {
		resp.Site.Open = true
	}
	return resp, err
}

// DeleteSite deletes a site. With none named it is the site followed.
func (o *oneSite) DeleteSite(ctx context.Context, in *inventoryv1.DeleteSiteRequest, opts ...grpc.CallOption) (*inventoryv1.DeleteSiteResponse, error) {
	if in.GetSiteId() == 0 {
		id, err := o.real(ctx)
		if err != nil {
			return nil, err
		}
		if id != 0 {
			in = &inventoryv1.DeleteSiteRequest{SiteId: id}
		}
	}
	defer o.forget()
	return o.Inventory.DeleteSite(ctx, in, opts...)
}

// CreateRun starts a replay, unless a real site exists.
func (o *oneSite) CreateRun(ctx context.Context, in *inventoryv1.CreateRunRequest, opts ...grpc.CallOption) (*inventoryv1.CreateRunResponse, error) {
	id, err := o.real(ctx)
	if err != nil {
		return nil, err
	}
	if id != 0 {
		return nil, status.Error(codes.FailedPrecondition, "the open site is a real site: a real site has no replays")
	}
	return o.Inventory.CreateRun(ctx, in, opts...)
}

// sited is a request that names its site.
type sited[T any] interface {
	*T
	proto.Message
	GetSiteId() int64
}

// forSite returns in, naming the real site followed if it names none. A
// request is never changed in place: the caller may send it again.
func forSite[T any, P sited[T]](ctx context.Context, o *oneSite, in P, set func(P, int64)) (P, error) {
	if in.GetSiteId() != 0 {
		return in, nil
	}
	id, err := o.real(ctx)
	if err != nil || id == 0 {
		return in, err
	}
	named := P(new(T))
	proto.Merge(named, in)
	set(named, id)
	return named, nil
}

func (o *oneSite) ListNodes(ctx context.Context, in *inventoryv1.ListNodesRequest, opts ...grpc.CallOption) (*inventoryv1.ListNodesResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListNodesRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListNodes(ctx, in, opts...)
}

func (o *oneSite) ListSupplyReadings(ctx context.Context, in *inventoryv1.ListSupplyReadingsRequest, opts ...grpc.CallOption) (*inventoryv1.ListSupplyReadingsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListSupplyReadingsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListSupplyReadings(ctx, in, opts...)
}

func (o *oneSite) ListDecisions(ctx context.Context, in *inventoryv1.ListDecisionsRequest, opts ...grpc.CallOption) (*inventoryv1.ListDecisionsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListDecisionsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListDecisions(ctx, in, opts...)
}

func (o *oneSite) ListSamples(ctx context.Context, in *inventoryv1.ListSamplesRequest, opts ...grpc.CallOption) (*inventoryv1.ListSamplesResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListSamplesRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListSamples(ctx, in, opts...)
}

func (o *oneSite) ListNodePower(ctx context.Context, in *inventoryv1.ListNodePowerRequest, opts ...grpc.CallOption) (*inventoryv1.ListNodePowerResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListNodePowerRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListNodePower(ctx, in, opts...)
}

func (o *oneSite) ListOutsideBudgets(ctx context.Context, in *inventoryv1.ListOutsideBudgetsRequest, opts ...grpc.CallOption) (*inventoryv1.ListOutsideBudgetsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListOutsideBudgetsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListOutsideBudgets(ctx, in, opts...)
}

func (o *oneSite) ListSettings(ctx context.Context, in *inventoryv1.ListSettingsRequest, opts ...grpc.CallOption) (*inventoryv1.ListSettingsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.ListSettingsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.ListSettings(ctx, in, opts...)
}

func (o *oneSite) UpdateSettings(ctx context.Context, in *inventoryv1.UpdateSettingsRequest, opts ...grpc.CallOption) (*inventoryv1.UpdateSettingsResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.UpdateSettingsRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.UpdateSettings(ctx, in, opts...)
}

// EnsureSiteToken makes the token of the site followed: the real site's
// own, or the install's with none.
func (o *oneSite) EnsureSiteToken(ctx context.Context, in *inventoryv1.EnsureSiteTokenRequest, opts ...grpc.CallOption) (*inventoryv1.EnsureSiteTokenResponse, error) {
	in, err := forSite(ctx, o, in, func(r *inventoryv1.EnsureSiteTokenRequest, id int64) { r.SiteId = id })
	if err != nil {
		return nil, err
	}
	return o.Inventory.EnsureSiteToken(ctx, in, opts...)
}

// controllerStatusURL is where the site controller's status of the site
// the console follows is asked: its GET /status for the simulated side,
// and GET /status?site=ID for the real site, whose loop is another one.
// When the site cannot be told it is the simulated side's.
func (s *Server) controllerStatusURL(ctx context.Context) string {
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if id, err := s.one.real(cctx); err == nil && id != 0 {
		return s.cfg.ControllerURL + "/status?site=" + strconv.FormatInt(id, 10)
	}
	return s.cfg.ControllerURL + "/status"
}
