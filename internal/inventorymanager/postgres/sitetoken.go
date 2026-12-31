// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// The kinds of token a site has.
const (
	// TokenAgent is what a site's node agents send with every call.
	TokenAgent = "agent"
	// TokenCap is what sets and reads a real site's cap from outside.
	TokenCap = "cap"
)

// EnsureSiteToken stores nonce and hash as the token of kind of the site
// of ctx, at now, when the site has none of that kind, and returns the
// site's token of that kind either way. created says whether the one
// given was stored. The simulated side has an agents' token only. It
// returns ErrNoSite for a site that is not a real site.
func (s *Store) EnsureSiteToken(ctx context.Context, now time.Time, kind, nonce string, hash []byte) (*inventoryv1.SiteToken, bool, error) {
	site := SiteOf(ctx)
	var (
		t       inventoryv1.SiteToken
		stored  bool
		created time.Time
	)
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if site != SimulatedSide {
			var real bool
			err := tx.QueryRow(ctx, `SELECT real FROM sites WHERE id = $1 FOR SHARE`, site).Scan(&real)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && !real) {
				return ErrNoSite
			}
			if err != nil {
				return fmt.Errorf("look up site %d: %w", site, err)
			}
		}
		tag, err := tx.Exec(ctx,
			`INSERT INTO site_tokens (site_id, kind, nonce, token_hash, created_at) VALUES ($1, $2, $3, $4, $5) ON CONFLICT (site_id, kind) DO NOTHING`,
			site, kind, nonce, hash, now)
		if err != nil {
			return fmt.Errorf("insert site token: %w", err)
		}
		stored = tag.RowsAffected() == 1
		err = tx.QueryRow(ctx, `SELECT nonce, token_hash, created_at FROM site_tokens WHERE site_id = $1 AND kind = $2`, site, kind).Scan(&t.Nonce, &t.TokenHash, &created)
		if err != nil {
			return fmt.Errorf("read site token: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	t.CreatedAt = timestamppb.New(created)
	return &t, stored, nil
}

// TokenSite returns the site whose token has the SHA-256 hash, and the
// token's kind. known is false when no site has such a token.
func (s *Store) TokenSite(ctx context.Context, hash []byte) (site int64, kind string, known bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT site_id, kind FROM site_tokens WHERE token_hash = $1`, hash).Scan(&site, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, fmt.Errorf("look up site token: %w", err)
	}
	return site, kind, true, nil
}

// _siteSettings matches the key of every setting of the site.
const _siteSettings = `site.%`

// DeleteSite removes a site, in one transaction.
//
// For a simulated site it removes the site, its settings and every replay
// run of it. An id of zero is the open site; with no site kept at all, it
// is the stored settings whose key starts with "site." and the runs that
// belong to no site.
//
// For a real site it removes what is the site's own and nothing else: its
// settings, its tokens, its GPU servers and their GPUs, its samples,
// readings, limits and reasons, its recommendations, its caps and its
// heartbeat. Its tokens are refused from then on.
//
// It returns how many settings of the site and how many runs it removed,
// and the stored settings of the simulated side after it. It returns
// ErrNoSite for a site that does not exist and, removing nothing,
// ErrRunGoing for a simulated site while a run is going and ErrLimitsSet
// for a real site while limits are being set on its real GPUs.
func (s *Store) DeleteSite(ctx context.Context, now time.Time, id int64) (settings, runs int64, after map[string]StoredSetting, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		var real bool
		if id != 0 {
			err := tx.QueryRow(ctx, `SELECT real FROM sites WHERE id = $1 FOR UPDATE`, id).Scan(&real)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("look up site %d: %w", id, err)
			}
		}
		if real {
			var err error
			if settings, err = deleteRealSite(ctx, tx, id); err != nil {
				return err
			}
			after, err = readSettings(ctx, tx)
			return err
		}
		if err := lockSites(ctx, tx); err != nil {
			return err
		}
		if err := adoptSite(ctx, tx, now); err != nil {
			return err
		}
		sites, err := readSites(ctx, tx)
		if err != nil {
			return err
		}
		var target *inventoryv1.Site
		for _, st := range sites {
			if !st.Real && (st.Id == id || (id == 0 && st.Open)) {
				target = st
			}
		}
		switch {
		case target == nil && id != 0:
			return ErrNoSite
		case target == nil:
			// No site is open: nothing of a site is stored.
			after, err = readSettings(ctx, tx)
			return err
		}
		settings = int64(len(target.Settings))
		if target.Open {
			if _, err := tx.Exec(ctx, `DELETE FROM settings WHERE key LIKE $1`, _siteSettings); err != nil {
				return fmt.Errorf("remove the site's settings: %w", err)
			}
		}
		tag, err := tx.Exec(ctx, `DELETE FROM replay_runs WHERE site_id = $1`, target.Id)
		if err != nil {
			return fmt.Errorf("remove the site's replay runs: %w", err)
		}
		runs = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `DELETE FROM sites WHERE id = $1`, target.Id); err != nil {
			return fmt.Errorf("remove the site: %w", err)
		}
		after, err = readSettings(ctx, tx)
		return err
	})
	if err != nil {
		return 0, 0, nil, err
	}
	return settings, runs, after, nil
}

// deleteRealSite removes the real site and every row that is its own. It
// returns how many settings whose key starts with "site." it had.
func deleteRealSite(ctx context.Context, tx pgx.Tx, id int64) (int64, error) {
	set, err := limitsSet(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	if set {
		return 0, ErrLimitsSet
	}
	var settings int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM site_settings WHERE site_id = $1 AND key LIKE $2`, id, _siteSettings).Scan(&settings); err != nil {
		return 0, fmt.Errorf("count the site's settings: %w", err)
	}
	// The tokens go first: from here on a call with one finds no site.
	// The history goes before what it points at.
	for _, step := range []struct{ what, sql string }{
		{"tokens", `DELETE FROM site_tokens WHERE site_id = $1`},
		{"recommendations", `DELETE FROM recommendations WHERE site_id = $1`},
		{"limits and reasons", `DELETE FROM decisions WHERE site_id = $1`},
		{"GPU samples", `DELETE FROM gpu_samples WHERE site_id = $1`},
		{"server power samples", `DELETE FROM node_power_samples WHERE site_id = $1`},
		{"readings", `DELETE FROM supply_readings WHERE site_id = $1`},
		{"caps", `DELETE FROM outside_budgets WHERE site_id = $1`},
		{"running settings", `DELETE FROM running_settings WHERE site_id = $1`},
		{"heartbeat", `DELETE FROM control_state WHERE site_id = $1`},
		{"GPUs", `DELETE FROM gpus WHERE node_id IN (SELECT id FROM nodes WHERE site_id = $1)`},
		{"GPU servers", `DELETE FROM nodes WHERE site_id = $1`},
		// Its settings go with its row.
		{"site", `DELETE FROM sites WHERE id = $1`},
	} {
		if _, err := tx.Exec(ctx, step.sql, id); err != nil {
			return 0, fmt.Errorf("remove the site's %s: %w", step.what, err)
		}
	}
	return settings, nil
}
