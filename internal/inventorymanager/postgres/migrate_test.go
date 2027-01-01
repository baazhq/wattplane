// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres_test

import (
	"context"
	"sync"
	"testing"

	"github.com/baazhq/wattplane/internal/inventorymanager/postgres/postgrestest"
)

func TestMigrateIsRepeatable(t *testing.T) {
	store := postgrestest.OpenEmpty(t)
	ctx := context.Background()

	for i := range 2 {
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate, run %d: %v", i+1, err)
		}
	}

	// The schema is usable: an empty inventory lists no nodes.
	nodes, err := store.ListNodes(ctx, true)
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if len(nodes) != 0 {
		t.Errorf("got %d nodes in a new database, want 0", len(nodes))
	}
}

func TestMigrateConcurrentStarts(t *testing.T) {
	store := postgrestest.OpenEmpty(t)
	ctx := context.Background()

	// Several inventory managers starting at once must not apply a
	// migration twice.
	const starts = 4
	errs := make([]error, starts)
	var wg sync.WaitGroup
	for i := range starts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = store.Migrate(ctx)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("migrate, start %d: %v", i+1, err)
		}
	}
}
