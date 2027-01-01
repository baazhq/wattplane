// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"bytes"
	"errors"
	"html"
	"net/http"
	"strings"
	"testing"

	"github.com/baazhq/wattplane/internal/sitetoken"
)

// siteToken returns the token the fake inventory keeps, as the test
// consoles' key makes it; empty while it keeps none.
func (tc *testConsole) siteToken() string {
	tc.inv.mu.Lock()
	defer tc.inv.mu.Unlock()
	if tc.inv.siteToken == nil {
		return ""
	}
	token := sitetoken.Make([]byte(_testTokenKey), tc.inv.siteToken.GetNonce())
	if !bytes.Equal(sitetoken.Hash(token), tc.inv.siteToken.GetTokenHash()) {
		tc.t.Fatal("the stored token is not one the test key makes")
	}
	return token
}

func TestInstallCommand(t *testing.T) {
	got := installCommand("oci://r.example/team/wattplane-node-agent", "im.example:9090", "wp_abc")
	want := `helm install wattplane-agent \
  oci://r.example/team/wattplane-node-agent \
  --namespace wattplane --create-namespace \
  --set inventory.address=im.example:9090 \
  --set site.token=wp_abc`
	if got != want {
		t.Errorf("command:\n%s\nwant:\n%s", got, want)
	}
}

func TestCreateSiteMakesTheToken(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.browser()
	b.signIn(_testEmail, _testPassword)
	page := b.get("/sites/new")
	if tc.siteToken() != "" {
		t.Fatal("a token before the site is created")
	}
	a := b.post("/sites/new", siteValues(b.token(page), "North yard", "8", "5", "20", "15"))
	if a.status != http.StatusSeeOther {
		t.Fatalf("Create site = %d", a.status)
	}
	token := tc.siteToken()
	if !strings.HasPrefix(token, sitetoken.Prefix) {
		t.Fatalf("token %q after Create site", token)
	}

	// "Add servers" shows the command with that token, and the hash is
	// all the inventory keeps of it.
	want := html.EscapeString(installCommand(_testChart, "inventory.example:9090", token))
	for _, path := range []string{"/gpus/add"} {
		body := b.get(path).body
		says(t, body, `<pre id="install-command"`, want, `data-copy="install-command"`)
	}
	if strings.Contains(tc.inv.siteToken.String(), token) {
		t.Error("the inventory keeps the token itself")
	}

	// A console started again with the same key shows the same token,
	// and makes no other.
	tc.start()
	b = tc.browser()
	b.signIn(_testEmail, _testPassword)
	says(t, b.get("/gpus/add").body, want)
	if tc.siteToken() != token {
		t.Error("the token changed with a restart")
	}
}

func TestATokenIsMadeForASiteThatHasNone(t *testing.T) {
	// A site created before tokens existed gets one on its first visit
	// to "Add your GPU servers".
	tc := newTestConsole(t)
	b := tc.signedIn()
	says(t, b.get("/gpus/add").body, html.EscapeString("--set site.token="+tc.siteToken()))
	calls := tc.inv.ensures
	b.get("/gpus/add")
	if tc.inv.ensures != calls {
		t.Error("the token is asked for again on every page")
	}
}

func TestInstallCommandProblems(t *testing.T) {
	t.Run("another key", func(t *testing.T) {
		tc := newTestConsole(t)
		b := tc.signedIn()
		b.get("/gpus/add")
		tc.tokenKey = "another token key, also of 32 bytes or more"
		tc.start()
		b = tc.signedIn()
		body := b.get("/gpus/add").body
		says(t, body, "made with another token key than the console has now")
		saysNot(t, body, `<pre id="install-command"`, "site.token=")
	})
	t.Run("inventory down", func(t *testing.T) {
		tc := newTestConsole(t)
		tc.inv.tokenErr = errors.New("down")
		b := tc.signedIn()
		says(t, b.get("/gpus/add").body, "the site&#39;s token cannot be shown")
		// Once it answers, the command is there.
		tc.inv.mu.Lock()
		tc.inv.tokenErr = nil
		tc.inv.mu.Unlock()
		says(t, b.get("/gpus/add").body, `<pre id="install-command"`)
	})
	t.Run("no chart", func(t *testing.T) {
		tc := newTestConsole(t)
		srv := tc.srv
		srv.cfg.AgentChart = ""
		b := tc.signedIn()
		body := b.get("/gpus/add").body
		says(t, body, "No chart address is set. It is the agent_chart of the console&#39;s config file.")
		saysNot(t, body, `data-copy="install-command"`)
	})
}

func TestNewNeedsATokenKey(t *testing.T) {
	tc := newTestConsole(t)
	tc.tokenKey = "short"
	cfg := tc.srv.cfg
	cfg.TokenKey = []byte("short")
	if _, err := New(tc.inv, cfg); err == nil || !strings.Contains(err.Error(), "token key") {
		t.Errorf("New with a short token key: %v", err)
	}
}
