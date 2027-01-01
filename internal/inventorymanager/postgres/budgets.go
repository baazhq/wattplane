// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

const _budgetColumns = `id, budget_mw, received_at, valid_until, source, cleared_at, first_met_at`

// _maxBudgetsListed is the most budgets ListOutsideBudgets returns.
const _maxBudgetsListed = 1000

func scanBudget(row pgx.Row) (*inventoryv1.OutsideBudget, error) {
	var (
		b               = &inventoryv1.OutsideBudget{}
		received, until time.Time
		cleared, met    *time.Time
	)
	if err := row.Scan(&b.Id, &b.BudgetMw, &received, &until, &b.Source, &cleared, &met); err != nil {
		return nil, err
	}
	if met != nil {
		b.FirstMetAt = timestamppb.New(*met)
	}
	b.ReceivedAt = timestamppb.New(received)
	b.ValidUntil = timestamppb.New(until)
	if cleared != nil {
		b.ClearedAt = timestamppb.New(*cleared)
	}
	return b, nil
}

// SetOutsideBudget stores a budget from outside, received at now, and
// returns it with its id. It is the budget in force from now on: the last
// one received is.
func (s *Store) SetOutsideBudget(ctx context.Context, now time.Time, budgetMw int64, until time.Time, source string) (*inventoryv1.OutsideBudget, error) {
	b, err := scanBudget(s.pool.QueryRow(ctx, `
		INSERT INTO outside_budgets (received_at, budget_mw, valid_until, source, site_id)
		VALUES ($1, $2, $3, $4, $5) RETURNING `+_budgetColumns,
		now, budgetMw, until, source, SiteOf(ctx)))
	if err != nil {
		return nil, fmt.Errorf("insert outside budget: %w", err)
	}
	return b, nil
}

// OutsideBudgetInForce returns the budget from outside in force at now: the
// last one received, unless it has ended or was cleared. Nil if none is.
func (s *Store) OutsideBudgetInForce(ctx context.Context, now time.Time) (*inventoryv1.OutsideBudget, error) {
	b, err := scanBudget(s.pool.QueryRow(ctx, `
		SELECT `+_budgetColumns+` FROM outside_budgets WHERE site_id = $1 ORDER BY id DESC LIMIT 1`, SiteOf(ctx)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read outside budget: %w", err)
	}
	if b.GetClearedAt() != nil || !b.GetValidUntil().AsTime().After(now) {
		return nil, nil
	}
	return b, nil
}

// ClearOutsideBudget ends the budget in force at now and returns it. Nil
// if none is in force.
func (s *Store) ClearOutsideBudget(ctx context.Context, now time.Time) (*inventoryv1.OutsideBudget, error) {
	b, err := scanBudget(s.pool.QueryRow(ctx, `
		UPDATE outside_budgets SET cleared_at = $1
		WHERE id = (SELECT max(id) FROM outside_budgets WHERE site_id = $2) AND cleared_at IS NULL AND valid_until > $1
		RETURNING `+_budgetColumns, now, SiteOf(ctx)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("clear outside budget: %w", err)
	}
	return b, nil
}

// MarkOutsideBudgetMet notes that the budget id was first met at now, if
// no time is noted for it yet.
func (s *Store) MarkOutsideBudgetMet(ctx context.Context, id int64, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE outside_budgets SET first_met_at = $2 WHERE id = $1 AND first_met_at IS NULL`, id, now)
	if err != nil {
		return fmt.Errorf("mark outside budget met: %w", err)
	}
	return nil
}

// ListOutsideBudgets returns the budgets from outside that were in force at
// some moment from from to to, oldest first, each with the time a later
// one took its place. A zero time is no bound. At most the
// _maxBudgetsListed received last are returned.
func (s *Store) ListOutsideBudgets(ctx context.Context, from, to time.Time) ([]*inventoryv1.OutsideBudget, error) {
	var start, end *time.Time
	if !from.IsZero() {
		start = &from
	}
	if !to.IsZero() {
		end = &to
	}
	rows, err := s.pool.Query(ctx, `
		SELECT * FROM (
			SELECT `+_budgetColumns+`, lead(received_at) OVER (ORDER BY id) AS replaced_at
			FROM outside_budgets WHERE site_id = $4
		) b
		WHERE ($1::timestamptz IS NULL OR least(valid_until, cleared_at, replaced_at) >= $1)
			AND ($2::timestamptz IS NULL OR received_at < $2)
		ORDER BY id DESC LIMIT $3`, start, end, _maxBudgetsListed, SiteOf(ctx))
	if err != nil {
		return nil, fmt.Errorf("list outside budgets: %w", err)
	}
	budgets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*inventoryv1.OutsideBudget, error) {
		var (
			b                      = &inventoryv1.OutsideBudget{}
			received, until        time.Time
			cleared, met, replaced *time.Time
		)
		if err := row.Scan(&b.Id, &b.BudgetMw, &received, &until, &b.Source, &cleared, &met, &replaced); err != nil {
			return nil, err
		}
		b.ReceivedAt, b.ValidUntil = timestamppb.New(received), timestamppb.New(until)
		for at, field := range map[*time.Time]**timestamppb.Timestamp{cleared: &b.ClearedAt, met: &b.FirstMetAt, replaced: &b.ReplacedAt} {
			if at != nil {
				*field = timestamppb.New(*at)
			}
		}
		return b, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list outside budgets: %w", err)
	}
	slices.Reverse(budgets)
	return budgets, nil
}
