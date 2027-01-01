// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package inventorymanager implements the inventory manager's gRPC API: the
// AgentService, BudgetService, ControlService, QueryService,
// RecommendationService, RunService, SettingsService and SiteService of
// wattplane.inventory.v1.
//
// Every row that belongs to a site says which. An AgentService call must
// carry a site's token and a BudgetService call a site's cap token, and
// the site is found from the token: see Interceptor. A call of the other
// services names its site in the request; with none named it means the
// simulated side: the install's own token, the stored settings and the
// open simulated site.
//
// The server checks each request, applies the settings that depend on time
// (node staleness, how long limits stay valid) and leaves the SQL to the
// postgres package.
package inventorymanager

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// Defaults of the settings, as the design document lists them.
const (
	DefaultReportInterval = 2 * time.Second
	DefaultStaleAfter     = 5 * time.Second
	DefaultLimitsValidFor = 15 * time.Second
	// DefaultRecommendationToleranceMw is one watt: the site controller
	// decides limits in whole watts, and a GPU may report the limit it
	// enforces rounded to one.
	DefaultRecommendationToleranceMw = 1000
)

const (
	_defaultPageSize = 100
	_maxPageSize     = 1000
)

// Config holds what the inventory manager starts with. A zero duration
// means its default.
//
// The three durations are the defaults of settings: a value stored through
// SettingsService takes their place. See settings.go.
type Config struct {
	// ReportInterval is how often agents are told to call ReportSamples.
	ReportInterval time.Duration
	// StaleAfter is how long after its last report a node counts as stale.
	StaleAfter time.Duration
	// LimitsValidFor is how long limits stay valid after the site
	// controller last recorded a supply reading.
	LimitsValidFor time.Duration
	// RecommendationToleranceMw is how far the limit a GPU enforces may be
	// from the recommended one and still count as the same limit. Zero
	// means the default; negative means they must be equal.
	RecommendationToleranceMw int64
	// AgentToken is a token AgentService takes besides the site's own,
	// for a cluster whose agents start before a site exists, such as the
	// kind cluster. Empty: only the site's token.
	AgentToken string
	// BudgetToken is the token every BudgetService call must carry: what
	// a system outside WattPlane sets the site's power budget with. It is
	// never the agents' token. Empty: BudgetService takes no call.
	BudgetToken string
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// Server implements the eight inventory services on one database.
type Server struct {
	inventoryv1.UnimplementedAgentServiceServer
	inventoryv1.UnimplementedBudgetServiceServer
	inventoryv1.UnimplementedControlServiceServer
	inventoryv1.UnimplementedQueryServiceServer
	inventoryv1.UnimplementedRecommendationServiceServer
	inventoryv1.UnimplementedRunServiceServer
	inventoryv1.UnimplementedSettingsServiceServer
	inventoryv1.UnimplementedSiteServiceServer

	store *postgres.Store
	cfg   Config
	// defs describes every setting; cache holds the ones in force.
	defs  []settingDef
	cache settingsCache
	// agentTokenHash is the SHA-256 of Config.AgentToken; nil without one.
	agentTokenHash []byte
	// budgetTokenHash is the SHA-256 of Config.BudgetToken; nil without
	// one.
	budgetTokenHash []byte
}

var (
	_ inventoryv1.AgentServiceServer   = (*Server)(nil)
	_ inventoryv1.BudgetServiceServer  = (*Server)(nil)
	_ inventoryv1.ControlServiceServer = (*Server)(nil)
	_ inventoryv1.QueryServiceServer   = (*Server)(nil)

	_ inventoryv1.RecommendationServiceServer = (*Server)(nil)
	_ inventoryv1.RunServiceServer            = (*Server)(nil)
	_ inventoryv1.SettingsServiceServer       = (*Server)(nil)
	_ inventoryv1.SiteServiceServer           = (*Server)(nil)
)

func (c Config) withDefaults() Config {
	if c.ReportInterval <= 0 {
		c.ReportInterval = DefaultReportInterval
	}
	if c.StaleAfter <= 0 {
		c.StaleAfter = DefaultStaleAfter
	}
	if c.LimitsValidFor <= 0 {
		c.LimitsValidFor = DefaultLimitsValidFor
	}
	switch {
	case c.RecommendationToleranceMw == 0:
		c.RecommendationToleranceMw = DefaultRecommendationToleranceMw
	case c.RecommendationToleranceMw < 0:
		c.RecommendationToleranceMw = 0
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return c
}

// New returns a server that reads and writes store.
func New(store *postgres.Store, cfg Config) *Server {
	cfg = cfg.withDefaults()
	srv := &Server{store: store, cfg: cfg, defs: settingDefs(cfg)}
	if cfg.AgentToken != "" {
		srv.agentTokenHash = sitetoken.Hash(cfg.AgentToken)
	}
	if cfg.BudgetToken != "" {
		srv.budgetTokenHash = sitetoken.Hash(cfg.BudgetToken)
	}
	return srv
}

// Register adds the eight services to a gRPC server. The server must be
// made with Interceptor, or AgentService and BudgetService take calls
// without a token.
func (s *Server) Register(r grpc.ServiceRegistrar) {
	inventoryv1.RegisterAgentServiceServer(r, s)
	inventoryv1.RegisterBudgetServiceServer(r, s)
	inventoryv1.RegisterControlServiceServer(r, s)
	inventoryv1.RegisterQueryServiceServer(r, s)
	inventoryv1.RegisterRecommendationServiceServer(r, s)
	inventoryv1.RegisterRunServiceServer(r, s)
	inventoryv1.RegisterSettingsServiceServer(r, s)
	inventoryv1.RegisterSiteServiceServer(r, s)
}

// RegisterNode implements AgentService.
func (s *Server) RegisterNode(ctx context.Context, req *inventoryv1.RegisterNodeRequest) (*inventoryv1.RegisterNodeResponse, error) {
	if err := validateRegistration(req); err != nil {
		return nil, err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	// A GPU that another site holds stays that site's for as long as the
	// site has heard from the GPU's server within its own stale window.
	staleAfter := func(site int64) time.Duration {
		if other, err := s.settings(postgres.WithSite(ctx, site)); err == nil {
			return other.staleAfter
		}
		// A site whose settings cannot be read keeps its servers for the
		// longer of the two windows known here.
		return max(set.staleAfter, s.cfg.StaleAfter)
	}
	if err := s.store.RegisterNodeFrom(ctx, s.cfg.Now(), req.GetNode(), req.GetGpus(), staleAfter); err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.RegisterNodeResponse{
		ReportInterval: durationpb.New(set.reportInterval),
		Settings:       set.agent,
	}, nil
}

// ReportSamples implements AgentService.
func (s *Server) ReportSamples(ctx context.Context, req *inventoryv1.ReportSamplesRequest) (*inventoryv1.ReportSamplesResponse, error) {
	if err := validateSamples(req); err != nil {
		return nil, err
	}

	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	now := s.cfg.Now()
	sampledAt := now
	if req.GetSampledAt() != nil {
		sampledAt = req.GetSampledAt().AsTime()
	}

	res, err := s.store.ReportSamples(ctx, now, req.GetCluster(), req.GetNodeName(), sampledAt, req.GetSamples(), req.GetNodePower(),
		postgres.RecommendationRule{
			LimitsValidSince: now.Add(-set.limitsValidFor),
			ToleranceMw:      s.cfg.RecommendationToleranceMw,
		})
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	// The report may be the one that shows the budget from outside met.
	// A failure to note it is not the agent's: its report is stored.
	_, _, _ = s.noteBudgetMet(ctx, now)
	if !res.NodeKnown {
		// No limits and a zero validity: an agent the inventory does not
		// know holds its GPUs at the safe limit until it has registered.
		return &inventoryv1.ReportSamplesResponse{
			LimitsValidFor:   durationpb.New(0),
			RegisterRequired: true,
			Settings:         set.agent,
		}, nil
	}
	return &inventoryv1.ReportSamplesResponse{
		Limits:           res.Limits,
		LimitsValidFor:   durationpb.New(limitsValidFor(set.limitsValidFor, now, res.ControllerSeenAt)),
		RegisterRequired: len(res.UnknownGPUs) > 0,
		Settings:         set.agent,
	}, nil
}

// limitsValidFor returns how much of the validity window is left, given when
// the site controller was last seen. It is zero if the controller has never
// been seen or the window has run out.
func limitsValidFor(window time.Duration, now, controllerSeenAt time.Time) time.Duration {
	if controllerSeenAt.IsZero() {
		return 0
	}
	left := window - now.Sub(controllerSeenAt)
	switch {
	case left < 0:
		return 0
	case left > window:
		return window
	default:
		return left
	}
}

// RecordSupplyReading implements ControlService.
func (s *Server) RecordSupplyReading(ctx context.Context, req *inventoryv1.RecordSupplyReadingRequest) (*inventoryv1.RecordSupplyReadingResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	if err := validateSupplyReading(req.GetReading()); err != nil {
		return nil, err
	}

	now := s.cfg.Now()
	reading := req.GetReading()
	if reading.GetReadAt() == nil {
		reading.ReadAt = timestamppb.New(now)
	}

	id, err := s.store.RecordSupplyReading(ctx, now, reading)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.RecordSupplyReadingResponse{SupplyReadingId: id}, nil
}

// GetClusterSnapshot implements ControlService.
func (s *Server) GetClusterSnapshot(ctx context.Context, req *inventoryv1.GetClusterSnapshotRequest) (*inventoryv1.GetClusterSnapshotResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	now := s.cfg.Now()
	nodes, err := s.listNodes(ctx, now, false)
	if err != nil {
		return nil, err
	}
	budget, err := s.store.OutsideBudgetInForce(ctx, now)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.GetClusterSnapshotResponse{
		CapturedAt:    timestamppb.New(now),
		Nodes:         nodes,
		Settings:      set.controller,
		OutsideBudget: budget,
	}, nil
}

// ListControlledSites implements ControlService.
func (s *Server) ListControlledSites(ctx context.Context, _ *inventoryv1.ListControlledSitesRequest) (*inventoryv1.ListControlledSitesResponse, error) {
	ids, err := s.store.RealSites(ctx)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.ListControlledSitesResponse{SiteIds: ids}, nil
}

// RecordDecisions implements ControlService.
func (s *Server) RecordDecisions(ctx context.Context, req *inventoryv1.RecordDecisionsRequest) (*inventoryv1.RecordDecisionsResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	if err := validateDecisions(req.GetDecisions()); err != nil {
		return nil, err
	}

	now := timestamppb.New(s.cfg.Now())
	for _, d := range req.GetDecisions() {
		if d.GetDecidedAt() == nil {
			d.DecidedAt = now
		}
	}

	if err := s.store.RecordDecisions(ctx, req.GetDecisions()); err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.RecordDecisionsResponse{}, nil
}

// ListNodes implements QueryService.
func (s *Server) ListNodes(ctx context.Context, req *inventoryv1.ListNodesRequest) (*inventoryv1.ListNodesResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	nodes, err := s.listNodes(ctx, s.cfg.Now(), req.GetIncludeRemovedGpus())
	if err != nil {
		return nil, err
	}
	return &inventoryv1.ListNodesResponse{Nodes: nodes}, nil
}

// listNodes reads the nodes and works out each one's status at now.
func (s *Server) listNodes(ctx context.Context, now time.Time, includeRemoved bool) ([]*inventoryv1.Node, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := s.store.ListNodes(ctx, includeRemoved)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	for _, n := range nodes {
		n.Status = inventoryv1.NodeStatus_NODE_STATUS_LIVE
		if now.Sub(n.GetLastSeenAt().AsTime()) > set.staleAfter {
			n.Status = inventoryv1.NodeStatus_NODE_STATUS_STALE
		}
	}
	return nodes, nil
}

// ListSupplyReadings implements QueryService.
func (s *Server) ListSupplyReadings(ctx context.Context, req *inventoryv1.ListSupplyReadingsRequest) (*inventoryv1.ListSupplyReadingsResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	page, err := pageOf(req.GetStartTime(), req.GetEndTime(), req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}

	// One row more than the page shows whether another page follows.
	size := page.Limit
	page.Limit = size + 1
	readings, err := s.store.ListSupplyReadings(ctx, page, req.GetOmitInverters())
	if err != nil {
		return nil, toStatus(ctx, err)
	}

	resp := &inventoryv1.ListSupplyReadingsResponse{Readings: readings}
	if len(readings) > size {
		resp.Readings = readings[:size]
		last := resp.GetReadings()[size-1]
		resp.NextPageToken = encodePageToken(postgres.Cursor{At: last.GetReadAt().AsTime(), ID: last.GetId()})
	}
	return resp, nil
}

// ListDecisions implements QueryService.
func (s *Server) ListDecisions(ctx context.Context, req *inventoryv1.ListDecisionsRequest) (*inventoryv1.ListDecisionsResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	page, err := pageOf(req.GetStartTime(), req.GetEndTime(), req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}

	size := page.Limit
	page.Limit = size + 1
	decisions, err := s.store.ListDecisions(ctx, page, postgres.DecisionFilter{
		Cluster:  req.GetCluster(),
		NodeName: req.GetNodeName(),
		GPUUUID:  req.GetGpuUuid(),
	})
	if err != nil {
		return nil, toStatus(ctx, err)
	}

	resp := &inventoryv1.ListDecisionsResponse{Decisions: decisions}
	if len(decisions) > size {
		resp.Decisions = decisions[:size]
		last := resp.GetDecisions()[size-1]
		resp.NextPageToken = encodePageToken(postgres.Cursor{At: last.GetDecidedAt().AsTime(), ID: last.GetId()})
	}
	return resp, nil
}

// ListSamples implements QueryService.
func (s *Server) ListSamples(ctx context.Context, req *inventoryv1.ListSamplesRequest) (*inventoryv1.ListSamplesResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	page, err := pageOf(req.GetStartTime(), req.GetEndTime(), req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}

	size := page.Limit
	page.Limit = size + 1
	samples, err := s.store.ListSamples(ctx, page, postgres.SampleFilter{
		Cluster:  req.GetCluster(),
		NodeName: req.GetNodeName(),
		GPUUUID:  req.GetGpuUuid(),
	})
	if err != nil {
		return nil, toStatus(ctx, err)
	}

	resp := &inventoryv1.ListSamplesResponse{Samples: samples}
	if len(samples) > size {
		resp.Samples = samples[:size]
		last := resp.GetSamples()[size-1]
		resp.NextPageToken = encodePageToken(postgres.Cursor{At: last.GetRecordedAt().AsTime(), ID: last.GetId()})
	}
	return resp, nil
}

// ListNodePower implements QueryService.
func (s *Server) ListNodePower(ctx context.Context, req *inventoryv1.ListNodePowerRequest) (*inventoryv1.ListNodePowerResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	page, err := pageOf(req.GetStartTime(), req.GetEndTime(), req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}

	size := page.Limit
	page.Limit = size + 1
	readings, err := s.store.ListNodePower(ctx, page, postgres.SampleFilter{
		Cluster:  req.GetCluster(),
		NodeName: req.GetNodeName(),
	})
	if err != nil {
		return nil, toStatus(ctx, err)
	}

	resp := &inventoryv1.ListNodePowerResponse{Readings: readings}
	if len(readings) > size {
		resp.Readings = readings[:size]
		last := resp.GetReadings()[size-1]
		resp.NextPageToken = encodePageToken(postgres.Cursor{At: last.GetRecordedAt().AsTime(), ID: last.GetId()})
	}
	return resp, nil
}

// toStatus turns a store error into the gRPC status the caller gets.
func toStatus(ctx context.Context, err error) error {
	var notFound *postgres.NotFoundError
	if errors.As(err, &notFound) {
		return status.Error(codes.NotFound, notFound.Error())
	}
	var resolved *postgres.ResolvedError
	if errors.As(err, &resolved) {
		return status.Error(codes.FailedPrecondition, resolved.Error())
	}
	var ended *postgres.RunEndedError
	if errors.As(err, &ended) {
		return status.Error(codes.FailedPrecondition, ended.Error())
	}
	if errors.Is(err, postgres.ErrRunGoing) {
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	var held *postgres.HeldError
	if errors.As(err, &held) {
		return status.Errorf(codes.FailedPrecondition, "the server still reports to another site: GPU %s is on a server that site has heard from lately. Remove the node agent that carries the other site's token; this agent tries again by itself", held.UUID)
	}
	// A call the client gave up on fails in the store with a context
	// error; report it as that, not as a fault of the inventory manager.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return status.FromContextError(ctxErr).Err()
	}
	return status.Error(codes.Internal, err.Error())
}

// ListRecommendations implements RecommendationService.
func (s *Server) ListRecommendations(ctx context.Context, req *inventoryv1.ListRecommendationsRequest) (*inventoryv1.ListRecommendationsResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	page, err := pageOf(req.GetStartTime(), req.GetEndTime(), req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	if err := validateStatuses(req.GetStatuses()); err != nil {
		return nil, err
	}

	size := page.Limit
	page.Limit = size + 1
	recs, err := s.store.ListRecommendations(ctx, page, postgres.RecommendationFilter{
		Statuses: req.GetStatuses(),
		Cluster:  req.GetCluster(),
		NodeName: req.GetNodeName(),
		GPUUUID:  req.GetGpuUuid(),
	})
	if err != nil {
		return nil, toStatus(ctx, err)
	}

	resp := &inventoryv1.ListRecommendationsResponse{Recommendations: recs}
	if len(recs) > size {
		resp.Recommendations = recs[:size]
		last := resp.GetRecommendations()[size-1]
		resp.NextPageToken = encodePageToken(postgres.Cursor{At: last.GetCreatedAt().AsTime(), ID: last.GetId()})
	}
	return resp, nil
}

// DismissRecommendation implements RecommendationService.
func (s *Server) DismissRecommendation(ctx context.Context, req *inventoryv1.DismissRecommendationRequest) (*inventoryv1.DismissRecommendationResponse, error) {
	if req.GetId() <= 0 {
		return nil, invalid("id: required")
	}
	rec, err := s.store.DismissRecommendation(ctx, s.cfg.Now(), req.GetId())
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.DismissRecommendationResponse{Recommendation: rec}, nil
}
