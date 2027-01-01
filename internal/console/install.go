// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// The release and namespace of the install command.
const (
	_installRelease   = "wattplane-agent"
	_installNamespace = "wattplane"
)

// errTokenKey says that the site's token was made with another key than
// the console's.
var errTokenKey = errors.New("the site's token was made with another token key")

// installCommand is the command that puts the node agent on a cluster's
// GPU servers: the chart at chart, reporting to inventory with token.
func installCommand(chart, inventory, token string) string {
	return fmt.Sprintf("helm install %s \\\n  %s \\\n  --namespace %s --create-namespace \\\n  --set inventory.address=%s \\\n  --set site.token=%s",
		_installRelease, chart, _installNamespace, inventory, token)
}

// removeCommand is the command that takes the node agent off a cluster's
// GPU servers again. It puts every GPU back to its default limit.
func removeCommand() string { return removeCommandOf(_installRelease) }

// removeCommandOf is removeCommand for the release named.
func removeCommandOf(release string) string {
	return fmt.Sprintf("helm uninstall %s --namespace %s", release, _installNamespace)
}

// siteToken returns the token of the site in use, and makes it first
// when the site has none: the real site's own token, or the install's on
// the simulated side.
func (s *Server) siteToken(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	site := siteIn(ctx)
	s.mu.Lock()
	token := s.tokens[site]
	s.mu.Unlock()
	if token != "" {
		return token, nil
	}

	nonce, err := sitetoken.NewNonce()
	if err != nil {
		return "", err
	}
	made := sitetoken.Make(s.cfg.TokenKey, nonce)
	resp, err := s.inv.EnsureSiteToken(ctx, &inventoryv1.EnsureSiteTokenRequest{Nonce: nonce, TokenHash: sitetoken.Hash(made), SiteId: site})
	if err != nil {
		return "", fmt.Errorf("the site's token: %w", err)
	}
	// The site may have had a token already, made by this console or an
	// earlier one: it is the one to show, if the key still makes it.
	stored := resp.GetToken()
	token = sitetoken.Make(s.cfg.TokenKey, stored.GetNonce())
	if !bytes.Equal(sitetoken.Hash(token), stored.GetTokenHash()) {
		return "", errTokenKey
	}
	s.mu.Lock()
	s.tokens[site] = token
	s.mu.Unlock()
	return token, nil
}

// withInstall puts the install command on the page, or says why it
// cannot.
func (s *Server) withInstall(ctx context.Context, p *page) {
	if s.cfg.AgentChart == "" {
		p.InstallProblem = "No chart address is set. It is the agent_chart of the console's config file."
		return
	}
	token, err := s.siteToken(ctx)
	switch {
	case errors.Is(err, errTokenKey):
		s.cfg.Logger.Printf("console: %v", err)
		p.InstallProblem = "The site's token was made with another token key than the console has now, so it cannot be shown. Start the console with the key it had before."
	case err != nil:
		s.cfg.Logger.Printf("console: %v", err)
		p.InstallProblem = "The inventory manager did not answer, so the site's token cannot be shown. Reload the page to try again."
	default:
		p.Install = installCommand(s.cfg.AgentChart, s.cfg.AgentInventory, token)
	}
}
