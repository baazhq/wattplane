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

// DeleteSite removes the stored settings of the site, those whose key
// starts with "site.", and every replay run, in one transaction. It
// returns how many of each it removed and the stored settings after it.
// While a run is going it removes nothing and returns ErrRunGoing.
func (s *Store) DeleteSite(ctx context.Context) (settings, runs int64, after map[string]StoredSetting, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		// No setting is stored and no run starts while the site goes.
		if _, err := tx.Exec(ctx, `LOCK TABLE settings, replay_runs IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return fmt.Errorf("lock the site: %w", err)
		}
		var going bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM replay_runs WHERE outcome = 'running')`).Scan(&going); err != nil {
			return fmt.Errorf("look for a going run: %w", err)
		}
		if going {
			return ErrRunGoing
		}
		tag, err := tx.Exec(ctx, `DELETE FROM settings WHERE key LIKE $1`, _siteSettings)
		if err != nil {
			return fmt.Errorf("remove the site's settings: %w", err)
		}
		settings = tag.RowsAffected()
		if tag, err = tx.Exec(ctx, `DELETE FROM replay_runs`); err != nil {
			return fmt.Errorf("remove the replay runs: %w", err)
		}
		runs = tag.RowsAffected()
		after, err = readSettings(ctx, tx)
		return err
	})
	if err != nil {
		return 0, 0, nil, err
	}
	return settings, runs, after, nil
}
