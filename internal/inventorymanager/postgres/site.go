// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package postgres

import "context"

// SimulatedSide is the site id of the simulated side: the GPU servers that
// carry the install's own token, the stored settings and everything the
// simulated sites share. A real site has the id of its row in sites.
const SimulatedSide int64 = 0

type siteKey struct{}

// WithSite returns a context whose calls to the store are for the site
// with this id: they read and write that site's rows only. Zero, and a
// context that names no site, is the simulated side.
func WithSite(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, siteKey{}, id)
}

// SiteOf returns the site the calls of ctx are for.
func SiteOf(ctx context.Context) int64 {
	id, _ := ctx.Value(siteKey{}).(int64)
	return id
}
