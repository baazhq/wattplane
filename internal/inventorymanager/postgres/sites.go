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

// ErrLimitsSet says a real site was not made because limits are being set
// on real GPUs of the simulated side, or not deleted because limits are
// being set on its own real GPUs.
var ErrLimitsSet = errors.New("limits are being set on real GPUs")

// The setting that says what a site follows, and its two values. A site
// with none stored is a simulation.
const (
	_keySiteSource   = "site.source"
	SourceSimulation = "simulation"
	SourceLive       = "live"
)

// limitsSet reports whether limits are being set on real GPUs of a site:
// its stored agent.limit_mode is "autonomous" and one of its servers
// reports real power. site is a real site's id, or SimulatedSide.
func limitsSet(ctx context.Context, q pgx.Tx, site int64) (bool, error) {
	var set bool
	err := q.QueryRow(ctx, `
		SELECT (CASE WHEN $1 = 0
				THEN EXISTS (SELECT 1 FROM settings WHERE key = 'agent.limit_mode' AND value = 'autonomous')
				ELSE EXISTS (SELECT 1 FROM site_settings WHERE site_id = $1 AND key = 'agent.limit_mode' AND value = 'autonomous')
			END)
			AND EXISTS (SELECT 1 FROM nodes WHERE site_id = $1 AND left_at IS NULL AND NOT coalesce(simulated_power, false))`,
		site).Scan(&set)
	if err != nil {
		return false, fmt.Errorf("look for limits being set: %w", err)
	}
	return set, nil
}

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
	rows, err := q.Query(ctx, `
		SELECT s.id, s.open, CASE WHEN s.real THEN coalesce((
				SELECT jsonb_object_agg(st.key, st.value) FROM site_settings st
				WHERE st.site_id = s.id AND st.key LIKE 'site.%'), '{}')
			ELSE s.settings END, s.created_at, s.real
		FROM sites s ORDER BY s.id`)
	if err != nil {
		return nil, fmt.Errorf("read sites: %w", err)
	}
	sites, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*inventoryv1.Site, error) {
		var (
			s       = &inventoryv1.Site{}
			raw     []byte
			created time.Time
		)
		if err := row.Scan(&s.Id, &s.Open, &raw, &created, &s.Real); err != nil {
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

// CreateSite adds a site, at now. A simulated site is opened, and its one
// setting is site.source when source is SourceSimulation; with an empty
// source it has none. A real site (SourceLive) is made beside every other
// site and opens nothing: the open site and a going run are the simulated
// side's and stay as they are. It returns the site and the stored
// settings of the simulated side after it. It changes nothing and returns
// ErrRunGoing for a simulated site while a run is going, and ErrLimitsSet
// for a real site while limits are being set on real GPUs of the
// simulated side.
func (s *Store) CreateSite(ctx context.Context, now time.Time, source string) (created *inventoryv1.Site, after map[string]StoredSetting, err error) {
	if source == SourceLive {
		return s.createRealSite(ctx, now)
	}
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
		if source != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, $3)`, _keySiteSource, source, now); err != nil {
				return fmt.Errorf("store the site's source: %w", err)
			}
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

// createRealSite adds a real site, at now, with site.source as its one
// setting.
func (s *Store) createRealSite(ctx context.Context, now time.Time) (created *inventoryv1.Site, after map[string]StoredSetting, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		set, err := limitsSet(ctx, tx, SimulatedSide)
		if err != nil {
			return err
		}
		if set {
			return ErrLimitsSet
		}
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO sites (open, real, created_at) VALUES (false, true, $1) RETURNING id`, now).Scan(&id); err != nil {
			return fmt.Errorf("add the site: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO site_settings (site_id, key, value, updated_at) VALUES ($1, $2, $3, $4)`, id, _keySiteSource, SourceLive, now); err != nil {
			return fmt.Errorf("store the site's source: %w", err)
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

// OpenSite makes the simulated site the open one, at now. It returns the
// site and the stored settings of the simulated side after it. A real
// site is never the open one: for a real site it changes nothing and
// returns the site. It returns ErrNoSite for a site that does not exist
// and, changing nothing, ErrRunGoing for a simulated site while a run is
// going.
func (s *Store) OpenSite(ctx context.Context, now time.Time, id int64) (opened *inventoryv1.Site, after map[string]StoredSetting, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		var real bool
		err := tx.QueryRow(ctx, `SELECT real FROM sites WHERE id = $1`, id).Scan(&real)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("look up site %d: %w", id, err)
		}
		if real {
			sites, err := readSites(ctx, tx)
			if err != nil {
				return err
			}
			if opened = site(sites, id); opened == nil {
				return ErrNoSite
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
		target := site(sites, id)
		if target == nil || target.Real {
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

// RealSites returns the ids of the real sites, oldest first.
func (s *Store) RealSites(ctx context.Context) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM sites WHERE real ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list the real sites: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("list the real sites: %w", err)
	}
	return ids, nil
}
