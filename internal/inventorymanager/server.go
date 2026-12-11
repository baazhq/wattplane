// Package inventorymanager implements the inventory manager's gRPC API: the
// AgentService, ControlService, QueryService and RecommendationService of wattplane.inventory.v1.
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

// Config holds the inventory manager's settings. A zero duration means its
// default.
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
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// Server implements the four inventory services on one database.
type Server struct {
	inventoryv1.UnimplementedAgentServiceServer
	inventoryv1.UnimplementedControlServiceServer
	inventoryv1.UnimplementedQueryServiceServer
	inventoryv1.UnimplementedRecommendationServiceServer

	store *postgres.Store
	cfg   Config
}

var (
	_ inventoryv1.AgentServiceServer   = (*Server)(nil)
	_ inventoryv1.ControlServiceServer = (*Server)(nil)
	_ inventoryv1.QueryServiceServer   = (*Server)(nil)

	_ inventoryv1.RecommendationServiceServer = (*Server)(nil)
)

// New returns a server that reads and writes store.
func New(store *postgres.Store, cfg Config) *Server {
	if cfg.ReportInterval <= 0 {
		cfg.ReportInterval = DefaultReportInterval
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = DefaultStaleAfter
	}
	if cfg.LimitsValidFor <= 0 {
		cfg.LimitsValidFor = DefaultLimitsValidFor
	}
	switch {
	case cfg.RecommendationToleranceMw == 0:
		cfg.RecommendationToleranceMw = DefaultRecommendationToleranceMw
	case cfg.RecommendationToleranceMw < 0:
		cfg.RecommendationToleranceMw = 0
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Server{store: store, cfg: cfg}
}

// Register adds the four services to a gRPC server.
func (s *Server) Register(r grpc.ServiceRegistrar) {
	inventoryv1.RegisterAgentServiceServer(r, s)
	inventoryv1.RegisterControlServiceServer(r, s)
	inventoryv1.RegisterQueryServiceServer(r, s)
	inventoryv1.RegisterRecommendationServiceServer(r, s)
}

// RegisterNode implements AgentService.
func (s *Server) RegisterNode(ctx context.Context, req *inventoryv1.RegisterNodeRequest) (*inventoryv1.RegisterNodeResponse, error) {
	if err := validateRegistration(req); err != nil {
		return nil, err
	}
	if err := s.store.RegisterNode(ctx, s.cfg.Now(), req.GetNode(), req.GetGpus()); err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.RegisterNodeResponse{
		ReportInterval: durationpb.New(s.cfg.ReportInterval),
	}, nil
}

// ReportSamples implements AgentService.
func (s *Server) ReportSamples(ctx context.Context, req *inventoryv1.ReportSamplesRequest) (*inventoryv1.ReportSamplesResponse, error) {
	if err := validateSamples(req); err != nil {
		return nil, err
	}

	now := s.cfg.Now()
	sampledAt := now
	if req.GetSampledAt() != nil {
		sampledAt = req.GetSampledAt().AsTime()
	}

	res, err := s.store.ReportSamples(ctx, now, req.GetCluster(), req.GetNodeName(), sampledAt, req.GetSamples(),
		postgres.RecommendationRule{
			LimitsValidSince: now.Add(-s.cfg.LimitsValidFor),
			ToleranceMw:      s.cfg.RecommendationToleranceMw,
		})
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	if !res.NodeKnown {
		// No limits and a zero validity: an agent the inventory does not
		// know holds its GPUs at the safe limit until it has registered.
		return &inventoryv1.ReportSamplesResponse{
			LimitsValidFor:   durationpb.New(0),
			RegisterRequired: true,
		}, nil
	}
	return &inventoryv1.ReportSamplesResponse{
		Limits:           res.Limits,
		LimitsValidFor:   durationpb.New(s.limitsValidFor(now, res.ControllerSeenAt)),
		RegisterRequired: len(res.UnknownGPUs) > 0,
	}, nil
}

// limitsValidFor returns how much of the validity window is left, given when
// the site controller was last seen. It is zero if the controller has never
// been seen or the window has run out.
func (s *Server) limitsValidFor(now, controllerSeenAt time.Time) time.Duration {
	if controllerSeenAt.IsZero() {
		return 0
	}
	left := s.cfg.LimitsValidFor - now.Sub(controllerSeenAt)
	switch {
	case left < 0:
		return 0
	case left > s.cfg.LimitsValidFor:
		return s.cfg.LimitsValidFor
	default:
		return left
	}
}

// RecordSupplyReading implements ControlService.
func (s *Server) RecordSupplyReading(ctx context.Context, req *inventoryv1.RecordSupplyReadingRequest) (*inventoryv1.RecordSupplyReadingResponse, error) {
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
func (s *Server) GetClusterSnapshot(ctx context.Context, _ *inventoryv1.GetClusterSnapshotRequest) (*inventoryv1.GetClusterSnapshotResponse, error) {
	now := s.cfg.Now()
	nodes, err := s.listNodes(ctx, now, false)
	if err != nil {
		return nil, err
	}
	return &inventoryv1.GetClusterSnapshotResponse{
		CapturedAt: timestamppb.New(now),
		Nodes:      nodes,
	}, nil
}

// RecordDecisions implements ControlService.
func (s *Server) RecordDecisions(ctx context.Context, req *inventoryv1.RecordDecisionsRequest) (*inventoryv1.RecordDecisionsResponse, error) {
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
	nodes, err := s.listNodes(ctx, s.cfg.Now(), req.GetIncludeRemovedGpus())
	if err != nil {
		return nil, err
	}
	return &inventoryv1.ListNodesResponse{Nodes: nodes}, nil
}

// listNodes reads the nodes and works out each one's status at now.
func (s *Server) listNodes(ctx context.Context, now time.Time, includeRemoved bool) ([]*inventoryv1.Node, error) {
	nodes, err := s.store.ListNodes(ctx, includeRemoved)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	for _, n := range nodes {
		n.Status = inventoryv1.NodeStatus_NODE_STATUS_LIVE
		if now.Sub(n.GetLastSeenAt().AsTime()) > s.cfg.StaleAfter {
			n.Status = inventoryv1.NodeStatus_NODE_STATUS_STALE
		}
	}
	return nodes, nil
}

// ListSupplyReadings implements QueryService.
func (s *Server) ListSupplyReadings(ctx context.Context, req *inventoryv1.ListSupplyReadingsRequest) (*inventoryv1.ListSupplyReadingsResponse, error) {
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
	// A call the client gave up on fails in the store with a context
	// error; report it as that, not as a fault of the inventory manager.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return status.FromContextError(ctxErr).Err()
	}
	return status.Error(codes.Internal, err.Error())
}

// ListRecommendations implements RecommendationService.
func (s *Server) ListRecommendations(ctx context.Context, req *inventoryv1.ListRecommendationsRequest) (*inventoryv1.ListRecommendationsResponse, error) {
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
