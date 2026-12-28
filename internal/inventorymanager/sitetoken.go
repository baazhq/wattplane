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
	t, created, err := s.store.EnsureSiteToken(ctx, s.cfg.Now(), nonce, req.GetTokenHash())
	if err != nil {
		return nil, toStatus(ctx, err)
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
	// settings after the open site changes.
	s.cache.mu.Lock()
	defer s.cache.mu.Unlock()

	site, stored, err := s.store.CreateSite(ctx, s.cfg.Now(), source)
	if err != nil {
		return nil, siteStatus(ctx, err, "a site is added")
	}
	s.setCurrent(stored)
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
	s.setCurrent(stored)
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
	s.setCurrent(stored)
	return &inventoryv1.DeleteSiteResponse{SettingsRemoved: int32(settings), RunsRemoved: runs}, nil
}

// siteStatus is the status of a change to the sites that failed. before
// says what a going run must be stopped before.
func siteStatus(ctx context.Context, err error, before string) error {
	switch {
	case errors.Is(err, postgres.ErrRunGoing):
		return status.Errorf(codes.FailedPrecondition, "a replay run is going: stop it before %s", before)
	case errors.Is(err, postgres.ErrLiveSite):
		return status.Errorf(codes.FailedPrecondition, "a real site exists: delete it before %s", before)
	case errors.Is(err, postgres.ErrLimitsSet):
		return status.Errorf(codes.FailedPrecondition, "limits are being set on real GPUs: stop setting limits before %s", before)
	case errors.Is(err, postgres.ErrNoSite):
		return status.Error(codes.NotFound, "no such site")
	}
	return toStatus(ctx, err)
}

// Interceptor returns what checks the site token of every AgentService
// call: a call without a token, or with one that is neither the site's
// nor Config.AgentToken, fails with UNAUTHENTICATED. A BudgetService call
// must carry Config.BudgetToken, and no other token is taken for it. Calls
// to the other services pass unchecked.
func (s *Server) Interceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if strings.HasPrefix(info.FullMethod, _agentMethods) {
			if err := s.checkToken(ctx); err != nil {
				return nil, err
			}
		}
		if strings.HasPrefix(info.FullMethod, _budgetMethods) {
			if err := s.checkBudgetToken(ctx); err != nil {
				return nil, err
			}
		}
		return handler(ctx, req)
	}
}

func (s *Server) checkToken(ctx context.Context) error {
	token, err := sitetoken.FromContext(ctx)
	if err != nil {
		return status.Error(codes.Unauthenticated, "no site token: the agent needs the site's token, from the console's install command")
	}
	hash := sitetoken.Hash(token)
	if s.agentTokenHash != nil && subtle.ConstantTimeCompare(hash, s.agentTokenHash) == 1 {
		return nil
	}
	known, err := s.store.SiteTokenKnown(ctx, hash)
	if err != nil {
		return toStatus(ctx, err)
	}
	if !known {
		return status.Error(codes.Unauthenticated, "the site token is not this site's: use the token of the console's install command")
	}
	return nil
}
