// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// _capTokenShown is how many characters of a cap token are shown before
// "Show" is pressed: its last ones.
const _capTokenShown = 4

// capView is the part "External cap" on the Site page of a real site:
// the cap in force, the site's cap token and the command that sends a
// cap with it.
type capView struct {
	// InForce is true while a cap is in force. Cap is then its power,
	// Until when it ends on the site's clock, such as "18:00 today", and
	// SentBy its source and when it came, such as "ems-hall, at 09:30".
	InForce            bool
	Cap, Until, SentBy string
	// Token is the site's cap token and Masked what stands for it until
	// "Show" is pressed. Problem says why the token cannot be shown.
	Token, Masked, Problem string
	// Command is the command that sends a cap, with a placeholder for
	// the token.
	Command string
}

// capCommand is the command that sends a cap, as docs/external-cap.md
// gives it. The token is not in it: the person copies it from above.
func capCommand() string {
	return "WATTPLANE_BUDGET_TOKEN=<cap token> \\\n  wattplane-ctl budget set 20kW --for 30m --source ems"
}

// capToken returns the cap token of ctx's real site, and makes it first
// when the site has none. The token alone says which site a cap is for.
func (s *Server) capToken(ctx context.Context) (string, error) {
	site := siteIn(ctx)
	if site == 0 {
		return "", errors.New("only a real site has a cap token of its own")
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	s.mu.Lock()
	token := s.capTokens[site]
	s.mu.Unlock()
	if token != "" {
		return token, nil
	}
	nonce, err := sitetoken.NewNonce()
	if err != nil {
		return "", err
	}
	made := sitetoken.Make(s.cfg.TokenKey, nonce)
	resp, err := s.inv.EnsureSiteToken(ctx, &inventoryv1.EnsureSiteTokenRequest{
		Nonce: nonce, TokenHash: sitetoken.Hash(made), SiteId: site, Kind: inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_CAP,
	})
	if err != nil {
		return "", fmt.Errorf("the site's cap token: %w", err)
	}
	stored := resp.GetToken()
	token = sitetoken.Make(s.cfg.TokenKey, stored.GetNonce())
	if !bytes.Equal(sitetoken.Hash(token), stored.GetTokenHash()) {
		return "", errTokenKey
	}
	s.mu.Lock()
	s.capTokens[site] = token
	s.mu.Unlock()
	return token, nil
}

// newCapView reads the part "External cap" of ctx's real site. zone is
// the site's clock.
func (s *Server) newCapView(ctx context.Context, zone *time.Location) *capView {
	view := &capView{Command: capCommand()}
	token, err := s.capToken(ctx)
	switch {
	case errors.Is(err, errTokenKey):
		s.cfg.Logger.Printf("console: %v", err)
		view.Problem = "The site's cap token was made with another token key than the console has now, so it cannot be shown. Start the console with the key it had before."
	case err != nil:
		s.cfg.Logger.Printf("console: %v", err)
		view.Problem = "The inventory manager did not answer, so the site's cap token cannot be shown. Reload the page to try again."
	default:
		view.Token = token
		shown := token[max(len(token)-_capTokenShown, 0):]
		view.Masked = strings.Repeat("•", 20) + shown
	}
	if b := s.capNow(ctx); b != nil {
		now := s.cfg.Now().In(zone)
		until := b.GetValidUntil().AsTime().In(zone)
		view.InForce = true
		view.Cap = kw(float64(b.GetBudgetMw()) / 1000)
		view.Until = until.Format("15:04") + " " + dayWord(now, until)
		view.SentBy = sourceText(b.GetSource()) + ", at " + b.GetReceivedAt().AsTime().In(zone).Format("15:04")
	}
	return view
}

// dayWord says which day at is, as seen from now: "today", "tomorrow",
// or its date.
func dayWord(now, at time.Time) string {
	y, m, d := now.Date()
	ay, am, ad := at.Date()
	switch {
	case y == ay && m == am && d == ad:
		return "today"
	case at.Sub(time.Date(y, m, d, 0, 0, 0, 0, now.Location())) < 48*time.Hour && at.After(now):
		return "tomorrow"
	}
	return "on " + at.Format("2 Jan")
}

// sitePageParts fills what the Site page has beside its form: where the
// box "Inverter and battery" is read, the line under "Delete site", and
// for a real site its part "External cap".
func (s *Server) sitePageParts(r *http.Request, form *siteForm) {
	form.BoxURL = "/site/evcc"
	form.DeleteText = "Removes this site and its replays. GPU servers stay connected."
	if !form.Real {
		return
	}
	name := form.Name
	if name == "" {
		name = DefaultSiteName
	}
	form.DeleteText = "Removes " + name + " and its history. Its GPU servers must then be added to another site."
	zone := time.UTC
	if loc, err := time.LoadLocation(form.Zone); err == nil && form.Zone != "" && form.Zone != "Local" {
		zone = loc
	}
	form.Cap = s.newCapView(r.Context(), zone)
}
