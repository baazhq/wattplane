// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// StoredSetting is the value a person stored for one setting.
type StoredSetting struct {
	Value     string
	UpdatedAt time.Time
}

// Settings returns every stored setting of the site of ctx by key: the
// stored settings for the simulated side, and a real site's own for a real
// site. It returns ErrNoSite for a site that is not a real site.
func (s *Store) Settings(ctx context.Context) (map[string]StoredSetting, error) {
	site := SiteOf(ctx)
	if site == SimulatedSide {
		return readSettings(ctx, s.pool)
	}
	var real bool
	err := s.pool.QueryRow(ctx, `SELECT real FROM sites WHERE id = $1`, site).Scan(&real)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !real) {
		return nil, ErrNoSite
	}
	if err != nil {
		return nil, fmt.Errorf("look up site %d: %w", site, err)
	}
	return readSiteSettings(ctx, s.pool, site)
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readSettings(ctx context.Context, q querier) (map[string]StoredSetting, error) {
	rows, err := q.Query(ctx, `SELECT key, value, updated_at FROM settings`)
	return scanSettings(rows, err)
}

// readSiteSettings returns every stored setting of the real site by key.
func readSiteSettings(ctx context.Context, q querier, site int64) (map[string]StoredSetting, error) {
	rows, err := q.Query(ctx, `SELECT key, value, updated_at FROM site_settings WHERE site_id = $1`, site)
	return scanSettings(rows, err)
}

func scanSettings(rows pgx.Rows, err error) (map[string]StoredSetting, error) {
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	defer rows.Close()

	out := make(map[string]StoredSetting)
	for rows.Next() {
		var (
			key string
			st  StoredSetting
		)
		if err := rows.Scan(&key, &st.Value, &st.UpdatedAt); err != nil {
			return nil, fmt.Errorf("read settings: %w", err)
		}
		out[key] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	return out, nil
}

// UpdateSettings stores a value for each key of set and removes the stored
// value of each key of remove, in one transaction. Before it commits it
// hands every stored setting, as they would then be, to check; an error
// from check is returned as it is and nothing is stored. It returns the
// stored settings after the change.
func (s *Store) UpdateSettings(ctx context.Context, now time.Time, set map[string]string, remove []string, check func(map[string]StoredSetting) error) (map[string]StoredSetting, error) {
	var out map[string]StoredSetting

	if site := SiteOf(ctx); site != SimulatedSide {
		err := s.inTx(ctx, func(tx pgx.Tx) error {
			// One change of the site at a time, so that check sees what
			// will be stored.
			var real bool
			err := tx.QueryRow(ctx, `SELECT real FROM sites WHERE id = $1 FOR UPDATE`, site).Scan(&real)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && !real) {
				return ErrNoSite
			}
			if err != nil {
				return fmt.Errorf("lock site %d: %w", site, err)
			}
			for key, value := range set {
				_, err := tx.Exec(ctx, `
					INSERT INTO site_settings (site_id, key, value, updated_at) VALUES ($1, $2, $3, $4)
					ON CONFLICT (site_id, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at
					WHERE site_settings.value <> EXCLUDED.value`,
					site, key, value, now)
				if err != nil {
					return fmt.Errorf("store setting %s of site %d: %w", key, site, err)
				}
			}
			if len(remove) > 0 {
				if _, err := tx.Exec(ctx, `DELETE FROM site_settings WHERE site_id = $1 AND key = ANY($2)`, site, remove); err != nil {
					return fmt.Errorf("remove settings of site %d: %w", site, err)
				}
			}
			if out, err = readSiteSettings(ctx, tx, site); err != nil {
				return err
			}
			return check(out)
		})
		if err != nil {
			return nil, err
		}
		return out, nil
	}

	err := s.inTx(ctx, func(tx pgx.Tx) error {
		// One change at a time, so that check sees what will be stored.
		if _, err := tx.Exec(ctx, `LOCK TABLE settings IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return fmt.Errorf("lock settings: %w", err)
		}
		for key, value := range set {
			_, err := tx.Exec(ctx, `
				INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, $3)
				ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at
				WHERE settings.value <> EXCLUDED.value`,
				key, value, now)
			if err != nil {
				return fmt.Errorf("store setting %s: %w", key, err)
			}
		}
		if len(remove) > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM settings WHERE key = ANY($1)`, remove); err != nil {
				return fmt.Errorf("remove settings: %w", err)
			}
		}

		var err error
		if out, err = readSettings(ctx, tx); err != nil {
			return err
		}
		return check(out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RunningSetting is the value of one setting that a program reported it is
// running with.
type RunningSetting struct {
	Value string
	// ReportedAt is when the program first reported this value.
	ReportedAt time.Time
}

// RunningSettings returns every reported running value by key.
func (s *Store) RunningSettings(ctx context.Context) (map[string]RunningSetting, error) {
	rows, err := s.pool.Query(ctx, `SELECT key, value, reported_at FROM running_settings WHERE site_id = $1`, SiteOf(ctx))
	if err != nil {
		return nil, fmt.Errorf("read running settings: %w", err)
	}
	defer rows.Close()

	out := make(map[string]RunningSetting)
	for rows.Next() {
		var (
			key string
			rs  RunningSetting
		)
		if err := rows.Scan(&key, &rs.Value, &rs.ReportedAt); err != nil {
			return nil, fmt.Errorf("read running settings: %w", err)
		}
		out[key] = rs
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read running settings: %w", err)
	}
	return out, nil
}

// ReplaceRunningSettings makes values the running values of the keys that
// start with prefix, in one transaction: each key of values is stored, and
// every other row under prefix is removed. A value that is the one already
// stored keeps its reported_at.
func (s *Store) ReplaceRunningSettings(ctx context.Context, now time.Time, prefix string, values map[string]string) error {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	site := SiteOf(ctx)
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`DELETE FROM running_settings WHERE site_id = $3 AND starts_with(key, $1) AND NOT (key = ANY($2))`, prefix, keys, site); err != nil {
			return fmt.Errorf("remove running settings: %w", err)
		}
		for key, value := range values {
			_, err := tx.Exec(ctx, `
				INSERT INTO running_settings (key, value, reported_at, site_id) VALUES ($1, $2, $3, $4)
				ON CONFLICT (site_id, key) DO UPDATE SET value = EXCLUDED.value, reported_at = EXCLUDED.reported_at
				WHERE running_settings.value <> EXCLUDED.value`,
				key, value, now, site)
			if err != nil {
				return fmt.Errorf("store running setting %s: %w", key, err)
			}
		}
		return nil
	})
}
