// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// The site in use.
//
// A simulated site is opened for everyone, and one is open at a time: the
// inventory manager keeps which. A real site is chosen in the browser.
// Its pages are under /sites/ID, so a link opens the site it was copied
// from, two tabs show two sites, and choosing a site stores nothing. The
// same pages with no site in their address are the open simulated site's.

// _sitePath is the address of a page of a real site: the site's id, and
// the page's own address after it.
var _sitePath = regexp.MustCompile(`^/sites/([1-9][0-9]{0,17})(/.*)$`)

// _sitePages are the pages a real site has, by their own address. Every
// other page under /sites/ID leads to the site's Live page.
var _sitePages = map[string]bool{
	"/live": true, "/live/live": true,
	"/site": true, "/site/evcc": true, "/site/delete": true,
	"/gpus": true, "/gpus/live": true,
	"/gpus/set-limits": true, "/gpus/stop-limits": true,
	"/gpus/add": true, "/gpus/add/live": true,
	"/settings": true,
}

// _siteLinks finds, in a page, the links to the pages a real site has.
var _siteLinks = regexp.MustCompile(`\b(href|action|data-src|data-after)="(/(?:live|gpus|site|settings)(?:[/?][^"]*)?)"`)

// forSiteInUse serves the pages of a real site: a request for
// /sites/ID/PAGE is served as PAGE, with the site in its context.
func (s *Server) forSiteInUse(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := _sitePath.FindStringSubmatch(r.URL.Path)
		if m == nil {
			next.ServeHTTP(w, r)
			return
		}
		id, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		ctx := withSite(r.Context(), id)
		if !_sitePages[m[2]] {
			// Replay, Results and the rest: a real site has Live.
			s.signedIn(func(w http.ResponseWriter, r *http.Request, _ session) {
				http.Redirect(w, r, siteBase(ctx)+"/live", http.StatusSeeOther)
			}).ServeHTTP(w, r)
			return
		}
		r2 := r.Clone(ctx)
		r2.URL.Path = m[2]
		r2.URL.RawPath = ""
		next.ServeHTTP(w, r2)
	})
}

// inUse puts the site in use into the links of a page: on a real site
// every link to one of its pages leads to that page of the same site.
func inUse(r *http.Request, page []byte) []byte {
	base := siteBase(r.Context())
	if base == "" {
		return page
	}
	return _siteLinks.ReplaceAll(page, []byte(`$1="`+base+`$2"`))
}

// sitePage is the address of a page of the site in use: path is the
// page's own address, such as "/gpus".
func sitePage(r *http.Request, path string) string {
	return siteBase(r.Context()) + path
}

// pageOf is the address of path for the real site id.
func pageOf(id int64, path string) string {
	return "/sites/" + strconv.FormatInt(id, 10) + path
}

// gone reports whether the request is for a real site that is not there:
// one that was deleted, or never was. When the inventory manager does not
// answer the site is taken to be there, and its page says what failed.
func (s *Server) gone(r *http.Request) bool {
	id := siteIn(r.Context())
	if id == 0 {
		return false
	}
	all, _, err := s.sites(r.Context())
	if err != nil {
		return false
	}
	for _, st := range all {
		if st.GetId() == id && st.GetReal() {
			return false
		}
	}
	return true
}

// isFragment reports whether path is a part of a page that reloads.
func isFragment(path string) bool {
	return strings.HasSuffix(path, "/live") && path != "/live" || path == "/site/evcc" || path == "/sites/new/evcc"
}
