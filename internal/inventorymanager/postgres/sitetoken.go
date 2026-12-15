package postgres

import (
	"context"
	"fmt"
	"time"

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
