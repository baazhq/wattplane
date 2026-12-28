// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// EnsureSiteToken stores nonce and hash as the site's token, at now, when
// the site has none, and returns the site's token either way. created says
// whether the one given was stored.
func (s *Store) EnsureSiteToken(ctx context.Context, now time.Time, nonce string, hash []byte) (*inventoryv1.SiteToken, bool, error) {
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO site_tokens (nonce, token_hash, created_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		nonce, hash, now)
	if err != nil {
		return nil, false, fmt.Errorf("insert site token: %w", err)
	}
	var (
		t       inventoryv1.SiteToken
		created time.Time
	)
	err = s.pool.QueryRow(ctx, `SELECT nonce, token_hash, created_at FROM site_tokens`).Scan(&t.Nonce, &t.TokenHash, &created)
	if err != nil {
		return nil, false, fmt.Errorf("read site token: %w", err)
	}
	t.CreatedAt = timestamppb.New(created)
	return &t, tag.RowsAffected() == 1, nil
}

// SiteTokenKnown says whether hash is the SHA-256 of a site's token.
func (s *Store) SiteTokenKnown(ctx context.Context, hash []byte) (bool, error) {
	var known bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM site_tokens WHERE token_hash = $1)`, hash).Scan(&known)
	if err != nil {
		return false, fmt.Errorf("look up site token: %w", err)
	}
	return known, nil
}

// _siteSettings matches the key of every setting of the site.
const _siteSettings = `site.%`

// DeleteSite removes a site, its settings and every replay run of it, in
// one transaction. An id of zero is the open site; with no site kept at
// all, it is the stored settings whose key starts with "site." and the
// runs that belong to no site. It returns how many settings and runs it
// removed and the stored settings after it. It returns ErrNoSite for a
// site that does not exist and, removing nothing, ErrRunGoing while a
// run is going and ErrLimitsSet for a real site while limits are being
// set on real GPUs.
func (s *Store) DeleteSite(ctx context.Context, now time.Time, id int64) (settings, runs int64, after map[string]StoredSetting, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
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
			if st.Id == id || (id == 0 && st.Open) {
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
		if target.GetSettings()[_keySiteSource] == SourceLive {
			set, err := limitsSet(ctx, tx)
			if err != nil {
				return err
			}
			if set {
				return ErrLimitsSet
			}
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
