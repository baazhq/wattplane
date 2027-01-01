// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager

import (
	"context"
	"crypto/subtle"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

const (
	// MaxBudgetFor is the longest a budget from outside may last. The
	// sender renews it before then.
	MaxBudgetFor = 24 * time.Hour
	// _maxBudgetSource is the most characters of a budget's source.
	_maxBudgetSource = 64
)

// _budgetMethods starts the full name of every BudgetService method.
var _budgetMethods = "/" + inventoryv1.BudgetService_ServiceDesc.ServiceName + "/"

// checkBudgetToken checks the token of a BudgetService call and returns
// ctx with the token's site: the cap token of a real site, or
// Config.BudgetToken for the simulated side. An agents' token is not
// taken: a GPU server must not be able to set a site's budget.
func (s *Server) checkBudgetToken(ctx context.Context) (context.Context, error) {
	token, err := sitetoken.FromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "no budget token: a call that sets or reads the budget from outside needs the inventory manager's budget token")
	}
	hash := sitetoken.Hash(token)
	if s.budgetTokenHash != nil && subtle.ConstantTimeCompare(hash, s.budgetTokenHash) == 1 {
		return postgres.WithSite(ctx, postgres.SimulatedSide), nil
	}
	site, kind, known, err := s.store.TokenSite(ctx, hash)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	if known && kind == postgres.TokenCap {
		return postgres.WithSite(ctx, site), nil
	}
	if s.budgetTokenHash == nil && !known {
		return nil, status.Error(codes.Unauthenticated, "the inventory manager has no budget token, so it takes no budget: set one in its configuration")
	}
	return nil, status.Error(codes.Unauthenticated, "the token is not the inventory manager's budget token")
}

// SetBudget implements BudgetService.
func (s *Server) SetBudget(ctx context.Context, req *inventoryv1.SetBudgetRequest) (*inventoryv1.SetBudgetResponse, error) {
	now := s.cfg.Now()
	var until time.Time
	switch {
	case req.BudgetMw == nil:
		return nil, invalid("budget_mw: required")
	case req.GetBudgetMw() < 0:
		return nil, invalid("budget_mw: %d is below zero", req.GetBudgetMw())
	case req.GetEnd() == nil:
		return nil, invalid("a budget always ends: give valid_for or valid_until")
	case req.GetValidFor() != nil:
		if err := req.GetValidFor().CheckValid(); err != nil {
			return nil, invalid("valid_for: not a valid duration")
		}
		d := req.GetValidFor().AsDuration()
		if d <= 0 {
			return nil, invalid("valid_for: %s is not above zero", d)
		}
		if d > MaxBudgetFor {
			return nil, invalid("valid_for: %s is longer than %s; renew the budget instead", d, MaxBudgetFor)
		}
		until = now.Add(d)
	default:
		if err := req.GetValidUntil().CheckValid(); err != nil {
			return nil, invalid("valid_until: not a valid timestamp")
		}
		until = req.GetValidUntil().AsTime()
		if !until.After(now) {
			return nil, invalid("valid_until: %s is not after now, %s", until.Format(time.RFC3339), now.UTC().Format(time.RFC3339))
		}
		if until.Sub(now) > MaxBudgetFor {
			return nil, invalid("valid_until: more than %s from now; renew the budget instead", MaxBudgetFor)
		}
	}
	source := req.GetSource()
	switch {
	case !utf8.ValidString(source):
		return nil, invalid("source: not valid UTF-8")
	case utf8.RuneCountInString(source) > _maxBudgetSource:
		return nil, invalid("source: at most %d characters", _maxBudgetSource)
	case source != strings.TrimSpace(source):
		return nil, invalid("source: no spaces at either end")
	case strings.ContainsFunc(source, unicode.IsControl):
		return nil, invalid("source: one line, with no control characters")
	}

	b, err := s.store.SetOutsideBudget(ctx, now, req.GetBudgetMw(), until, source)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	// A budget the limits are under already is met when it arrives. The
	// budget is stored either way: a failure here is not the sender's.
	if noted, _, err := s.noteBudgetMet(ctx, now); err == nil && noted.GetId() == b.GetId() {
		b = noted
	}
	return &inventoryv1.SetBudgetResponse{Budget: b}, nil
}

// ClearBudget implements BudgetService.
func (s *Server) ClearBudget(ctx context.Context, _ *inventoryv1.ClearBudgetRequest) (*inventoryv1.ClearBudgetResponse, error) {
	b, err := s.store.ClearOutsideBudget(ctx, s.cfg.Now())
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.ClearBudgetResponse{Budget: b}, nil
}

// computePower adds up what compute draws, what it is limited to and the
// lowest it can go, in milliwatts. Draw and limit count every node, a
// stale one with what it last reported. The lowest counts the nodes that
// report, as the site controller's plan does: their base power plus the
// lowest limit of each GPU.
func computePower(nodes []*inventoryv1.Node) (drawMw, limitMw, lowestMw int64) {
	for _, n := range nodes {
		base := n.GetInfo().GetBasePowerMw()
		drawMw += base
		limitMw += base
		live := n.GetStatus() == inventoryv1.NodeStatus_NODE_STATUS_LIVE
		if live {
			lowestMw += base
		}
		for _, g := range n.GetGpus() {
			drawMw += g.GetSample().GetPowerDrawMw()
			limitMw += g.GetSample().GetEnforcedLimitMw()
			if live {
				lowestMw += g.GetInfo().GetMinLimitMw()
			}
		}
	}
	return drawMw, limitMw, lowestMw
}

// noteBudgetMet notes when the budget in force is first met: when base
// power plus the limits the GPUs enforce is at or under it. It is called
// when a budget arrives and after every report of an agent, so the time is
// the first report that showed it. It returns the budget in force, with
// the time if there is one, and the nodes it looked at; nodes is nil if it
// did not need to look.
func (s *Server) noteBudgetMet(ctx context.Context, now time.Time) (*inventoryv1.OutsideBudget, []*inventoryv1.Node, error) {
	b, err := s.store.OutsideBudgetInForce(ctx, now)
	if err != nil {
		return nil, nil, toStatus(ctx, err)
	}
	if b == nil || b.GetFirstMetAt() != nil {
		return b, nil, nil
	}
	nodes, err := s.listNodes(ctx, now, false)
	if err != nil {
		return nil, nil, err
	}
	if _, limitMw, _ := computePower(nodes); limitMw <= b.GetBudgetMw() {
		if err := s.store.MarkOutsideBudgetMet(ctx, b.GetId(), now); err != nil {
			return nil, nil, toStatus(ctx, err)
		}
		b.FirstMetAt = timestamppb.New(now)
	}
	return b, nodes, nil
}

// GetBudgetStatus implements BudgetService.
func (s *Server) GetBudgetStatus(ctx context.Context, _ *inventoryv1.GetBudgetStatusRequest) (*inventoryv1.GetBudgetStatusResponse, error) {
	now := s.cfg.Now()
	b, nodes, err := s.noteBudgetMet(ctx, now)
	if err != nil {
		return nil, err
	}
	if nodes == nil {
		if nodes, err = s.listNodes(ctx, now, false); err != nil {
			return nil, err
		}
	}
	resp := &inventoryv1.GetBudgetStatusResponse{CapturedAt: timestamppb.New(now), Budget: b}
	resp.DrawMw, resp.LimitMw, resp.LowestMw = computePower(nodes)
	if b != nil {
		resp.Met = resp.GetLimitMw() <= b.GetBudgetMw()
		resp.BelowLowest = b.GetBudgetMw() < resp.GetLowestMw()
		if met := b.GetFirstMetAt(); met != nil {
			resp.TimeToMeet = durationpb.New(max(met.AsTime().Sub(b.GetReceivedAt().AsTime()), 0))
		}
	}
	return resp, nil
}

// ListOutsideBudgets implements QueryService.
func (s *Server) ListOutsideBudgets(ctx context.Context, req *inventoryv1.ListOutsideBudgetsRequest) (*inventoryv1.ListOutsideBudgetsResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	if err := checkTime("start_time", req.GetStartTime()); err != nil {
		return nil, err
	}
	if err := checkTime("end_time", req.GetEndTime()); err != nil {
		return nil, err
	}
	var from, to time.Time
	if req.GetStartTime() != nil {
		from = req.GetStartTime().AsTime()
	}
	if req.GetEndTime() != nil {
		to = req.GetEndTime().AsTime()
	}
	budgets, err := s.store.ListOutsideBudgets(ctx, from, to)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.ListOutsideBudgetsResponse{Budgets: budgets}, nil
}
