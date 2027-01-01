// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import "context"

// MigrateTo applies the migrations up to and including version, so a test
// can build the schema of an earlier release.
func (s *Store) MigrateTo(ctx context.Context, version int) error {
	return s.migrate(ctx, version)
}

// Exec runs one statement, so a test can store rows the way an earlier
// release did, or rows that nothing writes yet.
func (s *Store) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := s.pool.Exec(ctx, sql, args...)
	return err
}
