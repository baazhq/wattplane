// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package postgrestest gives tests a private, migrated inventory database.
package postgrestest

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
)

// URLEnv names the environment variable that holds the URL of a Postgres
// database tests may create schemas in.
const URLEnv = "WATTPLANE_TEST_DATABASE_URL"

const _timeout = 30 * time.Second

// Open returns a store on a new, empty schema of the test database, with
// every migration applied. The schema is dropped when the test ends. The
// test is skipped if URLEnv is not set.
func Open(t *testing.T) *postgres.Store {
	t.Helper()

	store := OpenEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), _timeout)
	defer cancel()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return store
}

// OpenEmpty is Open without the migrations.
func OpenEmpty(t *testing.T) *postgres.Store {
	t.Helper()

	base := os.Getenv(URLEnv)
	if base == "" {
		t.Skipf("%s is not set; skipping test that needs Postgres", URLEnv)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse %s: %v", URLEnv, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), _timeout)
	defer cancel()

	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	schema := fmt.Sprintf("wattplane_test_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), _timeout)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		_ = admin.Close(ctx)
	})

	// Every connection of the store works in the new schema only.
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()

	store, err := postgres.Open(ctx, u.String())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(store.Close)
	return store
}
