// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// deleteSitePage is what "Delete this site" shows.
type deleteSitePage struct {
	// Name is the site's name.
	Name string
	// Running says that a replay is going: the site cannot be deleted
	// until it is stopped.
	Running bool
	// Problem is why the site was not deleted, empty before a try.
	Problem string
	// LimitsSet says that the site is a real site and limits are being
	// set on real GPUs: it cannot be deleted until that is stopped.
	LimitsSet bool
	// Real says that the site is a real site, one of several: the page
	// then says what goes with it and what stays.
	Real bool
}

// _stopLimitsThenDelete is what Delete site says of a real site while
// limits are being set on real GPUs.
const _stopLimitsThenDelete = "Stop setting limits, then delete the site."

func (s *Server) handleDeleteSite(w http.ResponseWriter, r *http.Request, sess session) {
	s.renderDeleteSite(w, r, sess, http.StatusOK, "")
}

// renderDeleteSite shows "Delete this site". A site that has not been
// created has nothing to delete: its page is "Create your site".
func (s *Server) renderDeleteSite(w http.ResponseWriter, r *http.Request, sess session, code int, problem string) {
	p := s.newPage(r, sess, "site", "Delete site", nil)
	p.Parent, p.ParentURL = "Site", "/site"
	real := siteIn(r.Context()) != 0
	// A replay is the simulated side's and holds no real site back.
	p.Delete = &deleteSitePage{Name: p.Shell.Site, Real: real, Running: !real && s.replayGoing(r.Context()), Problem: problem}
	p.Delete.LimitsSet = p.Shell.Live && s.limitsSet(r.Context())
	if p.settings == nil && problem == "" {
		code = http.StatusBadGateway
		p.Delete.Problem = "The inventory manager did not answer. Reload the page to try again."
	}
	s.render(w, r, code, s.pages["delete-site"], "layout", p)
}

// replayGoing reports whether a replay is going, as the inventory manager
// has it. False when it does not answer: the delete itself checks again.
func (s *Server) replayGoing(ctx context.Context) bool {
	if s.live() != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.ListRuns(ctx, &inventoryv1.ListRunsRequest{
		Outcomes: []inventoryv1.RunOutcome{inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING}, PageSize: 1,
	})
	if err != nil {
		s.cfg.Logger.Printf("console: list runs: %v", err)
		return false
	}
	return len(resp.GetRuns()) > 0
}

func (s *Server) handleDeleteSitePost(w http.ResponseWriter, r *http.Request, sess session) {
	// A real site is not deleted while limits are being set on real
	// GPUs: they would be left with the limits and no site to follow.
	// The inventory manager refuses it too.
	if settings, err := s.settings(r.Context()); err == nil && isLive(settings) && s.limitsSet(r.Context()) {
		s.renderDeleteSite(w, r, sess, http.StatusConflict, "")
		return
	}
	err := s.deleteSite(r.Context())
	switch {
	case err == nil:
		http.Redirect(w, r, "/sites", http.StatusSeeOther)
	case status.Code(err) == codes.FailedPrecondition && strings.Contains(status.Convert(err).Message(), "limits"):
		s.renderDeleteSite(w, r, sess, http.StatusConflict, _stopLimitsThenDelete)
	case status.Code(err) == codes.FailedPrecondition:
		s.renderDeleteSite(w, r, sess, http.StatusConflict, "A replay is running. Stop it, then delete the site.")
	default:
		s.cfg.Logger.Printf("console: delete the site: %v", err)
		s.renderDeleteSite(w, r, sess, http.StatusBadGateway, "The site could not be deleted: the inventory manager did not answer. Nothing was removed. Try again.")
	}
}

// deleteSite asks the inventory manager to delete the site. No replay
// starts while it does. The error of a site with a replay going has the
// code FAILED_PRECONDITION.
func (s *Server) deleteSite(ctx context.Context) error {
	if siteIn(ctx) != 0 {
		// A real site: no replay is its own, and none waits for it.
		cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
		defer cancel()
		if _, err := s.inv.DeleteSite(cctx, &inventoryv1.DeleteSiteRequest{}); err != nil {
			return fmt.Errorf("delete site: %w", err)
		}
		s.forgetRealSites()
		return nil
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.live() != nil {
		return status.Error(codes.FailedPrecondition, "a replay is going")
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if _, err := s.inv.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{}); err != nil {
		return fmt.Errorf("delete site: %w", err)
	}
	s.forgetResult()
	return nil
}
