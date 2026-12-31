// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// The values of recommendations.status, by the API's status.
var _statusNames = map[inventoryv1.RecommendationStatus]string{
	inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_PENDING:    "pending",
	inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_APPLIED:    "applied",
	inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_DISMISSED:  "dismissed",
	inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_SUPERSEDED: "superseded",
	inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_EXPIRED:    "expired",
}

// statusOf returns the API's status for a value of recommendations.status.
func statusOf(name string) inventoryv1.RecommendationStatus {
	for status, n := range _statusNames {
		if n == name {
			return status
		}
	}
	return inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_UNSPECIFIED
}

// ResolvedError says a recommendation could not be changed because it is no
// longer pending.
type ResolvedError struct {
	ID     int64
	Status inventoryv1.RecommendationStatus
}

func (e *ResolvedError) Error() string {
	return fmt.Sprintf("recommendation %d is already %s", e.ID, _statusNames[e.Status])
}

// RecommendationRule is how ReportSamples judges a node's recommendations.
type RecommendationRule struct {
	// LimitsValidSince is the start of the limits' validity window: limits
	// are in force only if the site controller was seen after it.
	LimitsValidSince time.Time
	// ToleranceMw is how far the limit a GPU enforces may be from the
	// recommended one and still count as the same limit.
	ToleranceMw int64
}

// syncRecommendations brings the recommendations of one node's GPUs up to
// date with the samples and wanted limits now stored:
//
//   - a pending one whose limit the GPU now enforces becomes applied;
//   - a pending one that no longer holds becomes superseded, or expired if
//     the only cause is that limits are no longer in force;
//   - a GPU whose wanted limit differs from the one it enforces gets a new
//     pending one, unless that same limit was dismissed.
//
// recommend says whether the node is in recommend mode, limitsValid whether
// limits are in force.
func syncRecommendations(ctx context.Context, tx pgx.Tx, site, nodeID int64, now time.Time, recommend, limitsValid bool, toleranceMw int64) error {
	_, err := tx.Exec(ctx, `
		UPDATE recommendations r SET status = 'applied', resolved_at = $2
		FROM gpus g
		WHERE r.gpu_uuid = g.uuid AND g.node_id = $1 AND r.status = 'pending'
			AND g.removed_at IS NULL
			AND abs(g.enforced_limit_mw - r.recommended_limit_mw) <= $3`,
		nodeID, now, toleranceMw)
	if err != nil {
		return fmt.Errorf("mark applied: %w", err)
	}

	_, err = tx.Exec(ctx, `
		UPDATE recommendations r SET
			status = CASE
				WHEN $3 AND g.removed_at IS NULL AND g.desired_limit_mw = r.recommended_limit_mw
				THEN 'expired' ELSE 'superseded' END,
			resolved_at = $2
		FROM gpus g
		WHERE r.gpu_uuid = g.uuid AND g.node_id = $1 AND r.status = 'pending'
			AND (NOT $3 OR NOT $4 OR g.removed_at IS NOT NULL
				OR g.desired_limit_mw IS DISTINCT FROM r.recommended_limit_mw)`,
		nodeID, now, recommend, limitsValid)
	if err != nil {
		return fmt.Errorf("close outdated: %w", err)
	}

	if !recommend || !limitsValid {
		return nil
	}
	// The latest decision of a GPU is the one that set its wanted limit:
	// RecordDecisions writes both together.
	_, err = tx.Exec(ctx, `
		INSERT INTO recommendations (created_at, gpu_uuid, cluster, node_name,
			current_limit_mw, recommended_limit_mw, reason, decision_id, site_id)
		SELECT $2, g.uuid, n.cluster, n.name, g.enforced_limit_mw, g.desired_limit_mw,
			coalesce(d.reason, ''), d.id, $4
		FROM gpus g
		JOIN nodes n ON n.id = g.node_id
		LEFT JOIN LATERAL (
			SELECT id, reason FROM decisions
			WHERE gpu_uuid = g.uuid AND site_id = $4 ORDER BY decided_at DESC, id DESC LIMIT 1
		) d ON true
		LEFT JOIN LATERAL (
			SELECT status, recommended_limit_mw FROM recommendations
			WHERE gpu_uuid = g.uuid AND site_id = $4 ORDER BY created_at DESC, id DESC LIMIT 1
		) last ON true
		WHERE g.node_id = $1 AND g.removed_at IS NULL
			AND abs(g.enforced_limit_mw - g.desired_limit_mw) > $3
			AND NOT coalesce(last.status IN ('pending', 'dismissed')
				AND last.recommended_limit_mw = g.desired_limit_mw, false)`,
		nodeID, now, toleranceMw, site)
	if err != nil {
		return fmt.Errorf("open new: %w", err)
	}
	return nil
}

// RecommendationFilter narrows ListRecommendations. An empty field matches
// everything.
type RecommendationFilter struct {
	Statuses []inventoryv1.RecommendationStatus
	Cluster  string
	NodeName string
	GPUUUID  string
}

const _recommendationColumns = `id, created_at, cluster, node_name, gpu_uuid, current_limit_mw,
	recommended_limit_mw, reason, decision_id, status, resolved_at`

func scanRecommendation(row pgx.CollectableRow) (*inventoryv1.Recommendation, error) {
	var (
		r          = &inventoryv1.Recommendation{}
		createdAt  time.Time
		decisionID *int64
		status     string
		resolvedAt *time.Time
	)
	if err := row.Scan(&r.Id, &createdAt, &r.Cluster, &r.NodeName, &r.GpuUuid, &r.CurrentLimitMw,
		&r.RecommendedLimitMw, &r.Reason, &decisionID, &status, &resolvedAt); err != nil {
		return nil, err
	}
	r.CreatedAt = timestamppb.New(createdAt)
	r.DecisionId = deref(decisionID)
	r.Status = statusOf(status)
	if resolvedAt != nil {
		r.ResolvedAt = timestamppb.New(*resolvedAt)
	}
	return r, nil
}

// ListRecommendations returns one page of recommendations, newest first.
func (s *Store) ListRecommendations(ctx context.Context, page Page, filter RecommendationFilter) ([]*inventoryv1.Recommendation, error) {
	var cond conditions
	cond.add("site_id = ?", SiteOf(ctx))
	if len(filter.Statuses) > 0 {
		names := make([]string, 0, len(filter.Statuses))
		for _, st := range filter.Statuses {
			names = append(names, _statusNames[st])
		}
		cond.add("status = ANY(?)", names)
	}
	if filter.Cluster != "" {
		cond.add("cluster = ?", filter.Cluster)
	}
	if filter.NodeName != "" {
		cond.add("node_name = ?", filter.NodeName)
	}
	if filter.GPUUUID != "" {
		cond.add("gpu_uuid = ?", filter.GPUUUID)
	}
	cond.addPage("created_at", page)
	cond.args = append(cond.args, page.Limit)

	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT %s FROM recommendations %s
		ORDER BY created_at DESC, id DESC LIMIT $%d`,
		_recommendationColumns, cond.where(), len(cond.args)), cond.args...)
	if err != nil {
		return nil, fmt.Errorf("list recommendations: %w", err)
	}
	recs, err := pgx.CollectRows(rows, scanRecommendation)
	if err != nil {
		return nil, fmt.Errorf("list recommendations: %w", err)
	}
	return recs, nil
}

// DismissRecommendation marks a pending recommendation as dismissed and
// returns it. One that is already dismissed is returned unchanged. It
// returns a *NotFoundError if there is no such recommendation and a
// *ResolvedError if it has any other status.
func (s *Store) DismissRecommendation(ctx context.Context, now time.Time, id int64) (*inventoryv1.Recommendation, error) {
	var rec *inventoryv1.Recommendation

	err := s.inTx(ctx, func(tx pgx.Tx) error {
		// The row stays locked until commit, so a report cannot resolve
		// the recommendation between the read and the update.
		rows, err := tx.Query(ctx,
			`SELECT `+_recommendationColumns+` FROM recommendations WHERE id = $1 FOR UPDATE`, id)
		if err != nil {
			return fmt.Errorf("read recommendation %d: %w", id, err)
		}
		rec, err = pgx.CollectExactlyOneRow(rows, scanRecommendation)
		if errors.Is(err, pgx.ErrNoRows) {
			return &NotFoundError{Kind: "recommendation", Key: strconv.FormatInt(id, 10)}
		}
		if err != nil {
			return fmt.Errorf("read recommendation %d: %w", id, err)
		}

		switch rec.GetStatus() {
		case inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_DISMISSED:
			return nil
		case inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_PENDING:
		default:
			return &ResolvedError{ID: id, Status: rec.GetStatus()}
		}

		if _, err := tx.Exec(ctx,
			`UPDATE recommendations SET status = 'dismissed', resolved_at = $2 WHERE id = $1`,
			id, now); err != nil {
			return fmt.Errorf("dismiss recommendation %d: %w", id, err)
		}
		rec.Status = inventoryv1.RecommendationStatus_RECOMMENDATION_STATUS_DISMISSED
		rec.ResolvedAt = timestamppb.New(now)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}
