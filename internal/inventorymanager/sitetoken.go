// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// _maxNonce is the longest nonce stored, in bytes.
const _maxNonce = 64

// _agentMethods starts the full name of every AgentService method.
var _agentMethods = "/" + inventoryv1.AgentService_ServiceDesc.ServiceName + "/"

// EnsureSiteToken implements SiteService.
func (s *Server) EnsureSiteToken(ctx context.Context, req *inventoryv1.EnsureSiteTokenRequest) (*inventoryv1.EnsureSiteTokenResponse, error) {
	nonce := req.GetNonce()
	switch {
	case strings.TrimSpace(nonce) == "" || len(nonce) > _maxNonce:
		return nil, invalid("nonce: 1 to %d characters", _maxNonce)
	case len(req.GetTokenHash()) != sitetoken.HashLen:
		return nil, invalid("token_hash: %d bytes, want the %d of a SHA-256", len(req.GetTokenHash()), sitetoken.HashLen)
	}
	kind := postgres.TokenAgent
	switch req.GetKind() {
	case inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_UNSPECIFIED, inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_AGENT:
	case inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_CAP:
		if req.GetSiteId() == postgres.SimulatedSide {
			return nil, invalid("kind: only a real site has a cap token of its own; without a real site the cap token is the one in the inventory manager's configuration")
		}
		kind = postgres.TokenCap
	default:
		return nil, invalid("kind: %d is not a kind of token", req.GetKind())
	}
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	t, created, err := s.store.EnsureSiteToken(ctx, s.cfg.Now(), kind, nonce, req.GetTokenHash())
	if err != nil {
		return nil, siteStatus(ctx, err, "")
	}
	return &inventoryv1.EnsureSiteTokenResponse{Token: t, Created: created}, nil
}

// ListSites implements SiteService.
func (s *Server) ListSites(ctx context.Context, _ *inventoryv1.ListSitesRequest) (*inventoryv1.ListSitesResponse, error) {
	sites, err := s.store.Sites(ctx, s.cfg.Now())
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.ListSitesResponse{Sites: sites}, nil
}

// CreateSite implements SiteService.
func (s *Server) CreateSite(ctx context.Context, req *inventoryv1.CreateSiteRequest) (*inventoryv1.CreateSiteResponse, error) {
	source := req.GetSource()
	switch source {
	case "", postgres.SourceSimulation, postgres.SourceLive:
	default:
		return nil, invalid("source: %q is neither %q nor %q", source, postgres.SourceSimulation, postgres.SourceLive)
	}
	// The lock is held across the write so that no call caches the old
	// settings of the simulated side after the open site changes.
	s.cache.mu.Lock()
	defer s.cache.mu.Unlock()

	site, stored, err := s.store.CreateSite(ctx, s.cfg.Now(), source)
	if err != nil {
		return nil, siteStatus(ctx, err, "a site is added")
	}
	s.setCurrent(postgres.SimulatedSide, stored)
	return &inventoryv1.CreateSiteResponse{Site: site}, nil
}

// OpenSite implements SiteService.
func (s *Server) OpenSite(ctx context.Context, req *inventoryv1.OpenSiteRequest) (*inventoryv1.OpenSiteResponse, error) {
	s.cache.mu.Lock()
	defer s.cache.mu.Unlock()

	site, stored, err := s.store.OpenSite(ctx, s.cfg.Now(), req.GetSiteId())
	if err != nil {
		return nil, siteStatus(ctx, err, "another site is opened")
	}
	s.setCurrent(postgres.SimulatedSide, stored)
	return &inventoryv1.OpenSiteResponse{Site: site}, nil
}

// DeleteSite implements SiteService.
func (s *Server) DeleteSite(ctx context.Context, req *inventoryv1.DeleteSiteRequest) (*inventoryv1.DeleteSiteResponse, error) {
	// The lock is held across the write so that no call caches the old
	// settings after the site's are removed.
	s.cache.mu.Lock()
	defer s.cache.mu.Unlock()

	settings, runs, stored, err := s.store.DeleteSite(ctx, s.cfg.Now(), req.GetSiteId())
	if err != nil {
		return nil, siteStatus(ctx, err, "the site is deleted")
	}
	s.setCurrent(postgres.SimulatedSide, stored)
	// A real site that is gone has no settings: the next call that names
	// it finds that out.
	delete(s.cache.sites, req.GetSiteId())
	return &inventoryv1.DeleteSiteResponse{SettingsRemoved: int32(settings), RunsRemoved: runs}, nil
}

// siteStatus is the status of a change to the sites that failed. before
// says what a going run must be stopped before.
func siteStatus(ctx context.Context, err error, before string) error {
	switch {
	case errors.Is(err, postgres.ErrRunGoing):
		return status.Errorf(codes.FailedPrecondition, "a replay run is going: stop it before %s", before)
	case errors.Is(err, postgres.ErrLimitsSet):
		return status.Errorf(codes.FailedPrecondition, "limits are being set on real GPUs: stop setting limits before %s", before)
	case errors.Is(err, postgres.ErrNoSite):
		return status.Error(codes.NotFound, "no such site")
	}
	return toStatus(ctx, err)
}

// Interceptor returns what checks the token of every AgentService and
// BudgetService call, and finds the call's site from it.
//
// An AgentService call must carry the agents' token of a real site, and is
// then a call of that site, or Config.AgentToken, and is then a call of
// the simulated side. A BudgetService call must carry the cap token of a
// real site or Config.BudgetToken, in the same way. A call without a
// token, with one the inventory manager does not know, or with a token of
// the other kind fails with UNAUTHENTICATED: an agents' token never sets a
// cap, and a cap token never registers a server. Calls to the other
// services pass unchecked and name their site in the request.
func (s *Server) Interceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		var err error
		switch {
		case strings.HasPrefix(info.FullMethod, _agentMethods):
			ctx, err = s.checkToken(ctx)
		case strings.HasPrefix(info.FullMethod, _budgetMethods):
			ctx, err = s.checkBudgetToken(ctx)
		}
		if err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// checkToken checks the token of an AgentService call and returns ctx with
// the token's site.
func (s *Server) checkToken(ctx context.Context) (context.Context, error) {
	token, err := sitetoken.FromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "no site token: the agent needs the site's token, from the console's install command")
	}
	hash := sitetoken.Hash(token)
	if s.agentTokenHash != nil && subtle.ConstantTimeCompare(hash, s.agentTokenHash) == 1 {
		return postgres.WithSite(ctx, postgres.SimulatedSide), nil
	}
	site, kind, known, err := s.store.TokenSite(ctx, hash)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	if !known || kind != postgres.TokenAgent {
		return nil, status.Error(codes.Unauthenticated, "the site token is not this site's: use the token of the console's install command")
	}
	return postgres.WithSite(ctx, site), nil
}
