// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// ErrNoSite is returned for a site that does not exist.
var ErrNoSite = errors.New("no such site")

// _sitePrefix starts the key of every setting of a site.
const _sitePrefix = "site."

// lockSites takes the locks every change to the sites holds: no setting is
// stored and no run starts while the open site changes. It returns
// ErrRunGoing while a run is going.
func lockSites(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `LOCK TABLE settings, replay_runs, sites IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return fmt.Errorf("lock the sites: %w", err)
	}
	var going bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM replay_runs WHERE outcome = 'running')`).Scan(&going); err != nil {
		return fmt.Errorf("look for a going run: %w", err)
	}
	if going {
		return ErrRunGoing
	}
	return nil
}

// siteSettings returns the stored settings of the open site by key.
func siteSettings(ctx context.Context, q querier) (map[string]string, error) {
	all, err := readSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for key, st := range all {
		if strings.HasPrefix(key, _sitePrefix) {
			out[key] = st.Value
		}
	}
	return out, nil
}

// adoptSite makes the first site out of stored settings that belong to no
// site, and gives it the runs that belong to none: a site made before
// sites were kept. It does nothing when a site is open or no setting of a
// site is stored.
func adoptSite(ctx context.Context, tx pgx.Tx, now time.Time) error {
	var open bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sites WHERE open)`).Scan(&open); err != nil {
		return fmt.Errorf("look for the open site: %w", err)
	}
	if open {
		return nil
	}
	stored, err := siteSettings(ctx, tx)
	if err != nil || len(stored) == 0 {
		return err
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO sites (open, created_at) VALUES (true, $1) RETURNING id`, now).Scan(&id); err != nil {
		return fmt.Errorf("keep the site made before: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE replay_runs SET site_id = $1 WHERE site_id IS NULL`, id); err != nil {
		return fmt.Errorf("give the site its runs: %w", err)
	}
	return nil
}

// park keeps the open site's settings aside in its row and removes them
// from the stored settings: no site is open after it.
func park(ctx context.Context, tx pgx.Tx) error {
	stored, err := siteSettings(ctx, tx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE sites SET open = false, settings = $1 WHERE open`, raw); err != nil {
		return fmt.Errorf("keep the open site's settings aside: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM settings WHERE key LIKE $1`, _siteSettings); err != nil {
		return fmt.Errorf("remove the open site's settings: %w", err)
	}
	return nil
}

// readSites returns every site, oldest first, each with its newest run.
func readSites(ctx context.Context, q querier) ([]*inventoryv1.Site, error) {
	rows, err := q.Query(ctx, `SELECT id, open, settings, created_at FROM sites ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("read sites: %w", err)
	}
	sites, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*inventoryv1.Site, error) {
		var (
			s       = &inventoryv1.Site{}
			raw     []byte
			created time.Time
		)
		if err := row.Scan(&s.Id, &s.Open, &raw, &created); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &s.Settings); err != nil {
			return nil, err
		}
		s.CreatedAt = timestamppb.New(created)
		return s, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read sites: %w", err)
	}
	for _, s := range sites {
		if s.Open {
			if s.Settings, err = siteSettings(ctx, q); err != nil {
				return nil, err
			}
		}
		rows, err := q.Query(ctx, `SELECT `+_runColumns+` FROM replay_runs WHERE site_id = $1 ORDER BY started_at DESC, id DESC LIMIT 1`, s.Id)
		if err != nil {
			return nil, fmt.Errorf("read the site's newest run: %w", err)
		}
		runs, err := pgx.CollectRows(rows, scanRun)
		if err != nil {
			return nil, fmt.Errorf("read the site's newest run: %w", err)
		}
		if len(runs) > 0 {
			s.LastRun = runs[0]
		}
	}
	return sites, nil
}

// Sites returns every site, oldest first. Stored settings of a site that
// belong to no site become the first site, at now.
func (s *Store) Sites(ctx context.Context, now time.Time) (sites []*inventoryv1.Site, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE sites IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return fmt.Errorf("lock the sites: %w", err)
		}
		if err := adoptSite(ctx, tx, now); err != nil {
			return err
		}
		sites, err = readSites(ctx, tx)
		return err
	})
	return sites, err
}

// site returns one of sites by id.
func site(sites []*inventoryv1.Site, id int64) *inventoryv1.Site {
	for _, s := range sites {
		if s.Id == id {
			return s
		}
	}
	return nil
}

// CreateSite adds a site with no settings, at now, and opens it. It
// returns the site and the stored settings after it. While a run is going
// it changes nothing and returns ErrRunGoing.
func (s *Store) CreateSite(ctx context.Context, now time.Time) (created *inventoryv1.Site, after map[string]StoredSetting, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockSites(ctx, tx); err != nil {
			return err
		}
		if err := adoptSite(ctx, tx, now); err != nil {
			return err
		}
		if err := park(ctx, tx); err != nil {
			return err
		}
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO sites (open, created_at) VALUES (true, $1) RETURNING id`, now).Scan(&id); err != nil {
			return fmt.Errorf("add the site: %w", err)
		}
		sites, err := readSites(ctx, tx)
		if err != nil {
			return err
		}
		created = site(sites, id)
		after, err = readSettings(ctx, tx)
		return err
	})
	return created, after, err
}

// OpenSite makes the site the open one, at now. It returns the site and
// the stored settings after it. It returns ErrNoSite for a site that does
// not exist, and ErrRunGoing, changing nothing, while a run is going.
func (s *Store) OpenSite(ctx context.Context, now time.Time, id int64) (opened *inventoryv1.Site, after map[string]StoredSetting, err error) {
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
		target := site(sites, id)
		if target == nil {
			return ErrNoSite
		}
		if !target.Open {
			if err := park(ctx, tx); err != nil {
				return err
			}
			for key, value := range target.Settings {
				if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, $3)`, key, value, now); err != nil {
					return fmt.Errorf("store the site's setting %s: %w", key, err)
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE sites SET open = true, settings = '{}' WHERE id = $1`, id); err != nil {
				return fmt.Errorf("open the site: %w", err)
			}
			target.Open = true
		}
		opened = target
		after, err = readSettings(ctx, tx)
		return err
	})
	return opened, after, err
}
