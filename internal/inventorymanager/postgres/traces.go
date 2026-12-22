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

// SaveTrace stores a trace a person brought, saved at now, and returns it
// as stored, without its content.
func (s *Store) SaveTrace(ctx context.Context, now time.Time, t *inventoryv1.SavedTrace) (*inventoryv1.SavedTrace, error) {
	var id int64
	err := s.pool.QueryRow(ctx,
		`INSERT INTO saved_traces (name, content, saved_at) VALUES ($1, $2, $3) RETURNING id`,
		t.GetName(), t.GetContent(), now).Scan(&id)
	if err != nil {
		return nil, fmt.Errorf("insert saved trace: %w", err)
	}
	return &inventoryv1.SavedTrace{
		Id: id, Name: t.GetName(), SavedAt: timestamppb.New(now), SizeBytes: int64(len(t.GetContent())),
	}, nil
}

// ListTraces returns every saved trace, oldest first, without content.
func (s *Store) ListTraces(ctx context.Context) ([]*inventoryv1.SavedTrace, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, name, saved_at, octet_length(content) FROM saved_traces ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list saved traces: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*inventoryv1.SavedTrace, error) {
		var (
			t     inventoryv1.SavedTrace
			saved time.Time
		)
		if err := row.Scan(&t.Id, &t.Name, &saved, &t.SizeBytes); err != nil {
			return nil, err
		}
		t.SavedAt = timestamppb.New(saved)
		return &t, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list saved traces: %w", err)
	}
	return out, nil
}

// GetTrace returns one saved trace with its content, or a *NotFoundError.
func (s *Store) GetTrace(ctx context.Context, id int64) (*inventoryv1.SavedTrace, error) {
	var (
		t     inventoryv1.SavedTrace
		saved time.Time
	)
	err := s.pool.QueryRow(ctx,
		`SELECT id, name, content, saved_at FROM saved_traces WHERE id = $1`, id).Scan(&t.Id, &t.Name, &t.Content, &saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &NotFoundError{Kind: "saved trace", Key: strconv.FormatInt(id, 10)}
	}
	if err != nil {
		return nil, fmt.Errorf("get saved trace %d: %w", id, err)
	}
	t.SavedAt, t.SizeBytes = timestamppb.New(saved), int64(len(t.Content))
	return &t, nil
}
