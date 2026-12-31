// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres_test

import (
	"context"
	"strings"
	"testing"

	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres/postgrestest"
)

// oldRealSite stores what a release before migration 24 kept of an
// install with a simulated site and a real one: the real site is the open
// site, its settings are in the settings table beside the others, and its
// GPU server carries no site.
func oldRealSite(t *testing.T, store *postgres.Store, limitMode string) {
	t.Helper()
	exec(t, store, `INSERT INTO sites (open, settings, created_at) VALUES
		(false, '{"site.name": "Simulated", "site.source": "simulation"}', $1), (true, '{}', $1)`, _t0)
	exec(t, store, `INSERT INTO settings (key, value, updated_at) VALUES
		('site.source', 'live', $1), ('site.name', 'Lab rack', $1), ('site.place', 'rack', $1), ('site.connection_limit', '5000', $1),
		('controller.raise_cooldown', '30s', $1), ('agent.limit_mode', $2, $1)`, _t0, limitMode)
	exec(t, store, `INSERT INTO nodes (cluster, name, simulated_power) VALUES ('c1', 'node-1', false)`)
	exec(t, store, `INSERT INTO gpus (uuid, node_id, gpu_index, model, min_limit_mw, max_limit_mw, default_limit_mw)
		SELECT 'GPU-a', id, 0, 'NVIDIA-L40S', 100000, 350000, 350000 FROM nodes`)
}

// An install with a real site is upgraded: the site becomes a real site
// with every stored setting as its own, and what was stored before is the
// simulated side's.
func TestMigration24MakesTheOpenRealSiteARealSite(t *testing.T) {
	store := postgrestest.OpenEmpty(t)
	ctx := context.Background()
	if err := store.MigrateTo(ctx, 23); err != nil {
		t.Fatalf("migrate to version 23: %v", err)
	}
	oldRealSite(t, store, "recommend")
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	sites, err := store.Sites(ctx, _t0)
	if err != nil || len(sites) != 2 {
		t.Fatalf("the sites = %v, %v; want two", sites, err)
	}
	sim, real := sites[0], sites[1]
	if sim.GetReal() || sim.GetOpen() || sim.GetSettings()["site.name"] != "Simulated" {
		t.Errorf("the simulated site after the upgrade = %v", sim)
	}
	if !real.GetReal() || real.GetOpen() || real.GetSettings()["site.source"] != "live" || real.GetSettings()["site.name"] != "Lab rack" {
		t.Errorf("the real site after the upgrade = %v", real)
	}
	ids, err := store.RealSites(ctx)
	if err != nil || len(ids) != 1 || ids[0] != real.GetId() {
		t.Errorf("the real sites = %v, %v", ids, err)
	}

	// Every stored setting is the real site's own.
	own, err := store.Settings(postgres.WithSite(ctx, real.GetId()))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"site.source": "live", "site.name": "Lab rack", "site.connection_limit": "5000",
		"controller.raise_cooldown": "30s", "agent.limit_mode": "recommend",
	} {
		if own[key].Value != want {
			t.Errorf("the real site's %s = %q, want %q", key, own[key].Value, want)
		}
	}
	// The simulated side keeps the settings that are no site's, and has
	// no open site.
	side, err := store.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if side["controller.raise_cooldown"].Value != "30s" || side["agent.limit_mode"].Value != "recommend" {
		t.Errorf("the simulated side's settings after the upgrade = %v", side)
	}
	for key := range side {
		if strings.HasPrefix(key, "site.") {
			t.Errorf("the simulated side still has %s", key)
		}
	}
	// The GPU server stored before is the simulated side's: its agent
	// carries the install's token.
	nodes, err := store.ListNodes(ctx, false)
	if err != nil || len(nodes) != 1 || len(nodes[0].GetGpus()) != 1 {
		t.Errorf("the simulated side's servers after the upgrade = %v, %v", nodes, err)
	}
	nodes, err = store.ListNodes(postgres.WithSite(ctx, real.GetId()), false)
	if err != nil || len(nodes) != 0 {
		t.Errorf("the real site's servers after the upgrade = %v, %v; want none until its agents carry its token", nodes, err)
	}
}

// An install whose real site has limits being set on real GPUs is not
// upgraded, and nothing of it changes.
func TestMigration24RefusesWhileARealSiteSetsLimits(t *testing.T) {
	store := postgrestest.OpenEmpty(t)
	ctx := context.Background()
	if err := store.MigrateTo(ctx, 23); err != nil {
		t.Fatalf("migrate to version 23: %v", err)
	}
	oldRealSite(t, store, "autonomous")
	err := store.Migrate(ctx)
	if err == nil || !strings.Contains(err.Error(), "stop setting limits") {
		t.Fatalf("migrate while a real site sets limits: %v, want it refused with words that say to stop setting limits", err)
	}
	// Still at version 23: the old tables are as they were.
	exec(t, store, `SELECT id FROM site_tokens LIMIT 0`)
	if err := store.Exec(ctx, `SELECT 1 FROM site_settings LIMIT 0`); err == nil {
		t.Error("site_settings exists after a refused upgrade")
	}
	// Once limits are no longer set, the upgrade goes through.
	exec(t, store, `UPDATE settings SET value = 'recommend' WHERE key = 'agent.limit_mode'`)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate after limits stopped: %v", err)
	}
}
