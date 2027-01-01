// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

const (
	_testEmail    = "operator@example.com"
	_testPassword = "a password for the tests"
)

// fakeNodes is the inventory manager's ListNodes.
type fakeNodes struct {
	mu    sync.Mutex
	nodes []*inventoryv1.Node
	err   error
}

func (f *fakeNodes) ListNodes(context.Context, *inventoryv1.ListNodesRequest, ...grpc.CallOption) (*inventoryv1.ListNodesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &inventoryv1.ListNodesResponse{Nodes: f.nodes}, f.err
}

func (f *fakeNodes) set(nodes []*inventoryv1.Node, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes, f.err = nodes, err
}

// testGPU is one GPU of a test node: a model with limits from 120 to 400 W.
func testGPU(index int32, pod string, class inventoryv1.WorkloadClass, enforcedW int64) *inventoryv1.Gpu {
	g := &inventoryv1.Gpu{
		Info: &inventoryv1.GpuInfo{
			Uuid: fmt.Sprintf("GPU-%s-%d", pod, index), Index: index, Model: "Test GPU",
			MinLimitMw: 120_000, MaxLimitMw: 400_000,
		},
		Sample: &inventoryv1.GpuSample{EnforcedLimitMw: enforcedW * 1000, UtilizationPct: 100},
	}
	if pod != "" {
		g.Sample.PodNamespace, g.Sample.PodName, g.Sample.WorkloadClass = "jobs", pod, class
	}
	return g
}

// testNodes is two reporting servers: rack-a with a firm and a flexible
// pod, rack-b with a firm pod and a GPU with no pod.
func testNodes() []*inventoryv1.Node {
	firm, flexible := inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM, inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE
	return []*inventoryv1.Node{
		{
			Info: &inventoryv1.NodeInfo{Name: "rack-a", SimulatedPower: true}, Status: inventoryv1.NodeStatus_NODE_STATUS_LIVE,
			// Out of order: the page orders GPUs by index.
			Gpus: []*inventoryv1.Gpu{testGPU(1, "batch-1", flexible, 400), testGPU(0, "serve-1", firm, 400)},
		},
		{
			Info: &inventoryv1.NodeInfo{Name: "rack-b", SimulatedPower: true}, Status: inventoryv1.NodeStatus_NODE_STATUS_LIVE,
			Gpus: []*inventoryv1.Gpu{testGPU(0, "serve-2", firm, 400), testGPU(1, "", firm, 400)},
		},
	}
}

// testConsole is a console with the programs it asks.
type testConsole struct {
	t     *testing.T
	url   string
	nodes *fakeNodes
	inv   *fakeInventory
	sim   *fakeSim
	srv   *Server
	clock *testClock
	// others is the address of the fake simulator and the fake
	// controller.
	others string
	// controllerUp is what the fake controller answers, and marginPct
	// the reserve margin its /status gives: nil for a controller that
	// gives none.
	mu           sync.Mutex
	controllerUp bool
	marginPct    *float64
	// zone is the site_time_zone the controller's /status gives.
	zone string
	// supply is the supply the controller's /status gives, nil for none,
	// and limitMissing its connection_limit_missing.
	supply       map[string]any
	limitMissing bool
	// idle is the idle_gpus the controller's /status gives.
	idle []map[string]any
	// noLoop is the real sites, by id as text, that the controller has
	// no loop for yet: their /status?site= is 404.
	noLoop map[string]bool
	// checked is every evcc address the controller was asked to check.
	checked []string
	// status is more of what the controller's /status gives, by key:
	// "evcc", "source", "stale", "last_read_error" and "last_read_at".
	status map[string]any
	// budgets is the budget service the consoles are started with, and
	// noBudgetToken starts the next one without it.
	budgets       *fakeBudgets
	noBudgetToken bool
	// seed starts the next console with the demo's two sites asked for.
	seed bool
	// garageLimitW and garagePeakW, when set, are the sizes the next
	// console's config gives the demo's garage.
	garageLimitW, garagePeakW float64
	// tokenKey is the key the next console started makes the site's
	// token with.
	tokenKey string
}

// _testTokenKey is the token key of the test consoles.
const _testTokenKey = "the test consoles' token key, of 32 bytes or more"

// _testChart is the chart address of the test consoles' install command.
const _testChart = "oci://registry.example/team/wattplane-node-agent"

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestConsole(t *testing.T) *testConsole {
	t.Helper()
	tc := &testConsole{
		t: t, nodes: &fakeNodes{nodes: testNodes()}, controllerUp: true,
		// The zone of the test day's clock, +03:00 all year.
		zone: "Etc/GMT-3",
		// The real time at the start: the test browsers' cookie jars
		// drop a cookie that has expired by the real clock.
		clock:    &testClock{now: time.Now().Truncate(time.Second)},
		tokenKey: _testTokenKey,
	}
	others := http.NewServeMux()
	others.HandleFunc("GET /controller/healthz", func(w http.ResponseWriter, _ *http.Request) {
		tc.mu.Lock()
		defer tc.mu.Unlock()
		if !tc.controllerUp {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	others.HandleFunc("GET /controller/status", func(w http.ResponseWriter, r *http.Request) {
		tc.mu.Lock()
		defer tc.mu.Unlock()
		if !tc.controllerUp {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if id := r.URL.Query().Get("site"); id != "" && tc.noLoop[id] {
			// No loop runs for the site yet.
			w.WriteHeader(http.StatusNotFound)
			return
		}
		settings := map[string]any{"poll_interval": "2s", "site_time_zone": tc.zone, "idle_below_pct": 5.0}
		if tc.marginPct != nil {
			settings["reserve_margin_pct"] = *tc.marginPct
		}
		out := map[string]any{"settings": settings, "idle_gpus": tc.idle}
		if tc.supply != nil {
			out["has_supply"], out["supply"] = true, tc.supply
		}
		if tc.limitMissing {
			out["connection_limit_missing"] = true
		}
		for key, value := range tc.status {
			if more, ok := value.(map[string]any); ok && key == "settings" {
				for k, v := range more {
					settings[k] = v
				}
				continue
			}
			out[key] = value
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	// The check of an evcc address: the fake says of every address what
	// its /status says of evcc, and keeps the addresses asked.
	others.HandleFunc("POST /controller/evcc/check", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			URL string `json:"url"`
		}
		tc.mu.Lock()
		defer tc.mu.Unlock()
		if !tc.controllerUp {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.URL == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		tc.checked = append(tc.checked, in.URL)
		stale := "15s"
		if more, ok := tc.status["settings"].(map[string]any); ok {
			if v, ok := more["supply_stale_after"].(string); ok {
				stale = v
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"evcc": tc.status["evcc"], "supply_stale_after": stale})
	})
	tc.sim = &fakeSim{pvPeakW: 8000}
	others.Handle("/sim/", http.StripPrefix("/sim", tc.sim.handler()))
	otherSrv := httptest.NewServer(others)
	t.Cleanup(otherSrv.Close)

	tc.others = otherSrv.URL
	tc.inv = newFakeInventory(tc.nodes, tc.clock.Now)
	tc.start()
	return tc
}

// start starts a console on the test's inventory, simulator and
// controller: the first one, or one more after a restart.
func (tc *testConsole) start() {
	tc.t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(_testPassword), bcrypt.MinCost)
	if err != nil {
		tc.t.Fatal(err)
	}
	srv, err := New(tc.inv, Config{
		Email: _testEmail, PasswordHash: hash, SessionKey: []byte(strings.Repeat("k", 32)),
		SimulatorURL: tc.others + "/sim", ControllerURL: tc.others + "/controller/",
		DocsURL: "https://docs.example/", SourceURL: "https://code.example/wattplane", AgentChart: _testChart, AgentInventory: "inventory.example:9090",
		TokenKey: []byte(tc.tokenKey),
		Budgets:  tc.budgetClient(),
		// Only TestTheDemosTwoSites asks for the demo's sites.
		SeedDemoSites:    tc.seed,
		DemoGarageLimitW: tc.garageLimitW, DemoGaragePeakW: tc.garagePeakW,
		// The fake GPUs do not follow a held limit: no test waits for
		// them. TestAGridRunStartsWithTheGPUsUnderTheLimit sets a wait.
		SettleFor: -1,
		Now:       tc.clock.Now, Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		tc.t.Fatal(err)
	}
	httpSrv := httptest.NewServer(srv.Handler())
	tc.t.Cleanup(httpSrv.Close)
	tc.srv, tc.url = srv, httpSrv.URL
}

func (tc *testConsole) set(controllerUp, replaying bool) {
	tc.mu.Lock()
	tc.controllerUp = controllerUp
	tc.mu.Unlock()
	tc.sim.set(func(f *fakeSim) {
		f.replay = nil
		if replaying {
			f.replay = &simReplay{simPlay: simPlay{Trace: "started-by-hand.csv"}}
		}
	})
}

// browser is one browser: it keeps cookies and does not follow redirects,
// so a test sees where it is sent.
type browser struct {
	t      *testing.T
	base   string
	client *http.Client
	// site is the start of the addresses of a real site's pages, such
	// as "/sites/7": a browser with one asks for that site's pages and
	// reads their links, and where an answer leads, without it. Empty
	// for a browser that asks as written.
	site string
}

var _sitePagePath = regexp.MustCompile(`^/(live|gpus|site|settings)([/?]|$)`)

// at returns the address a path is asked at.
func (b *browser) at(path string) string {
	if b.site != "" && _sitePagePath.MatchString(path) {
		return b.base + b.site + path
	}
	return b.base + path
}

// on returns the browser, asking for the pages of a real site.
func (b *browser) on(site int64) *browser {
	c := *b
	c.site = pageOf(site, "")
	return &c
}

func (tc *testConsole) browser() *browser {
	tc.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		tc.t.Fatal(err)
	}
	return &browser{t: tc.t, base: tc.url, client: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type answer struct {
	status   int
	location string
	body     string
	header   http.Header
}

func (b *browser) do(req *http.Request) answer {
	b.t.Helper()
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	a := answer{status: resp.StatusCode, location: resp.Header.Get("Location"), body: string(body), header: resp.Header}
	if b.site != "" {
		a.location = strings.TrimPrefix(a.location, b.site)
		for _, attr := range []string{"href", "action", "data-src", "data-after"} {
			a.body = strings.ReplaceAll(a.body, attr+`="`+b.site+"/", attr+`="/`)
		}
	}
	return a
}

func (b *browser) get(path string) answer {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodGet, b.at(path), nil)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.do(req)
}

func (b *browser) post(path string, form url.Values) answer {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodPost, b.at(path), strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.do(req)
}

var _tokenRE = regexp.MustCompile(`name="token" value="([^"]+)"`)

// token returns the token of the form on a page.
func (b *browser) token(page answer) string {
	b.t.Helper()
	m := _tokenRE.FindStringSubmatch(page.body)
	if m == nil {
		b.t.Fatalf("no form token on the page (status %d)", page.status)
	}
	return m[1]
}

// signIn fills the sign-in form in and posts it.
func (b *browser) signIn(email, password string) answer {
	b.t.Helper()
	return b.post("/sign-in", url.Values{
		"token": {b.token(b.get("/sign-in"))}, "email": {email}, "password": {password},
	})
}

// signedIn returns a browser with a session.
func (tc *testConsole) signedIn() *browser {
	tc.t.Helper()
	b := tc.browser()
	// Sign-in leads to the first step not done yet, or to Overview.
	if a := b.signIn(_testEmail, _testPassword); a.status != http.StatusSeeOther || a.location == "" || a.location == "/sign-in" {
		tc.t.Fatalf("sign-in: status %d to %q", a.status, a.location)
	}
	return b
}

func wantContains(t *testing.T, what, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s: no %q", what, want)
		}
	}
}

func wantWithout(t *testing.T, what, body string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(body, u) {
			t.Errorf("%s: has %q", what, u)
		}
	}
}

func TestNewRefusesABadAccount(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte(_testPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte(strings.Repeat("k", 32))
	for name, cfg := range map[string]Config{
		"no email":            {PasswordHash: hash, SessionKey: key},
		"a password, no hash": {Email: _testEmail, PasswordHash: []byte(_testPassword), SessionKey: key},
		"a short key":         {Email: _testEmail, PasswordHash: hash, SessionKey: key[:31]},
	} {
		if _, err := New(newFakeInventory(&fakeNodes{}, time.Now), cfg); err == nil {
			t.Errorf("%s: New took it", name)
		}
	}
	if _, err := New(nil, Config{Email: _testEmail, PasswordHash: hash, SessionKey: key}); err == nil {
		t.Error("New took no inventory manager")
	}
}

func TestPagesNeedASession(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.browser()
	for _, path := range []string{"/", "/gpus", "/gpus/live", "/replay", "/settings", "/create-site", "/gpus/add", "/gpus/add/live", "/no-such-page"} {
		if a := b.get(path); a.status != http.StatusSeeOther || a.location != "/sign-in" {
			t.Errorf("GET %s without a session: status %d to %q, want 303 to /sign-in", path, a.status, a.location)
		}
	}
	if a := b.post("/sign-out", url.Values{}); a.status != http.StatusSeeOther || a.location != "/sign-in" {
		t.Errorf("POST /sign-out without a session: status %d to %q", a.status, a.location)
	}

	// Open to everybody: the health check, the static files and sign-in.
	if a := b.get("/healthz"); a.status != http.StatusOK || a.body != "ok\n" {
		t.Errorf("/healthz: %d %q", a.status, a.body)
	}
	for path, contentType := range map[string]string{
		"/static/console.css":                    "text/css",
		"/static/live.js":                        "text/javascript",
		"/static/copy.js":                        "text/javascript",
		"/static/fonts/Geist-Variable.woff2":     "font/woff2",
		"/static/fonts/GeistMono-Variable.woff2": "font/woff2",
		"/static/fonts/OFL.txt":                  "text/plain",
	} {
		a := b.get(path)
		if a.status != http.StatusOK || !strings.HasPrefix(a.header.Get("Content-Type"), contentType) {
			t.Errorf("%s: status %d, type %q, want 200 and %s", path, a.status, a.header.Get("Content-Type"), contentType)
		}
	}
	a := b.get("/sign-in")
	if a.status != http.StatusOK {
		t.Fatalf("/sign-in: status %d", a.status)
	}
	wantContains(t, "sign-in", a.body, "<h1", "Sign in", "The power and efficiency layer for GPU fleets.",
		`<label for="email"`, "Work email", `<label for="password"`, `href="https://docs.example/README.md"`)
	// One account, set in a Secret: no way to reset a password.
	wantWithout(t, "sign-in", a.body, "Forgot password", "fonts.googleapis.com")
	if csp := a.header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("Content-Security-Policy %q: nothing may load from outside", csp)
	}
}

func TestSignIn(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.browser()

	// A wrong password, a wrong email and both: the same answer.
	for name, try := range map[string][2]string{
		"a wrong password": {_testEmail, "not the password"},
		"a wrong email":    {"somebody@example.com", _testPassword},
		"no password":      {_testEmail, ""},
	} {
		a := b.signIn(try[0], try[1])
		if a.status != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, a.status)
		}
		wantContains(t, name, a.body, "The email or the password is not right.", "border: 1px solid var(--bad)", `aria-invalid="true"`)
		if got := b.get("/results"); got.status != http.StatusSeeOther {
			t.Errorf("%s: GET / is %d, want sign-in", name, got.status)
		}
	}

	// The right one, with the email in other letters and spaces.
	// Sign-in leads to the sites.
	a := b.signIn("  Operator@Example.com ", _testPassword)
	if a.status != http.StatusSeeOther || a.location != "/sites" {
		t.Fatalf("the right password: status %d to %q", a.status, a.location)
	}
	var cookie *http.Cookie
	u, _ := url.Parse(tc.url)
	for _, c := range b.client.Jar.Cookies(u) {
		if c.Name == _sessionCookie {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("no session cookie")
	}
	page := b.get("/results")
	if page.status != http.StatusOK {
		t.Fatalf("GET / with a session: status %d", page.status)
	}
	// Signed in already: sign-in leads on.
	if a := b.get("/sign-in"); a.status != http.StatusSeeOther || a.location != "/" {
		t.Errorf("/sign-in with a session: status %d to %q", a.status, a.location)
	}

	// A cookie somebody changed is no session.
	forged := tc.browser()
	req, _ := http.NewRequest(http.MethodGet, tc.url+"/", nil)
	req.AddCookie(&http.Cookie{Name: _sessionCookie, Value: "x" + cookie.Value})
	if a := forged.do(req); a.status != http.StatusSeeOther {
		t.Errorf("a changed cookie: status %d", a.status)
	}

	// Good for 12 hours.
	tc.clock.Advance(SessionLifetime - time.Minute)
	if a := b.get("/results"); a.status != http.StatusOK {
		t.Errorf("a minute before 12 hours: status %d", a.status)
	}
	tc.clock.Advance(time.Minute)
	if a := b.get("/results"); a.status != http.StatusSeeOther || a.location != "/sign-in" {
		t.Errorf("after 12 hours: status %d to %q", a.status, a.location)
	}
}

func TestSessionCookieAttributes(t *testing.T) {
	tc := newTestConsole(t)

	for _, https := range []bool{false, true} {
		b := tc.browser()
		form := url.Values{"token": {b.token(b.get("/sign-in"))}, "email": {_testEmail}, "password": {_testPassword}}
		req, _ := http.NewRequest(http.MethodPost, tc.url+"/sign-in", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if https {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		resp, err := b.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		var found bool
		for _, c := range resp.Cookies() {
			if c.Name != _sessionCookie {
				continue
			}
			found = true
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Secure != https {
				t.Errorf("https=%v: session cookie %+v: want HttpOnly, SameSite=Lax, Path=/ and Secure=%v", https, c, https)
			}
			if left := c.Expires.Sub(tc.clock.Now()); left != SessionLifetime {
				t.Errorf("session cookie expires in %s, want %s", left, SessionLifetime)
			}
		}
		if !found {
			t.Fatalf("https=%v: no session cookie", https)
		}
	}
}

func TestSignInFormNeedsItsToken(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.browser()
	form := url.Values{"email": {_testEmail}, "password": {_testPassword}}

	// No token, and no visitor cookie either.
	if a := b.post("/sign-in", form); a.status != http.StatusForbidden {
		t.Errorf("no token: status %d, want 403", a.status)
	}
	// Another browser's token.
	other := tc.browser()
	form.Set("token", other.token(other.get("/sign-in")))
	b.get("/sign-in")
	if a := b.post("/sign-in", form); a.status != http.StatusForbidden {
		t.Errorf("another browser's token: status %d, want 403", a.status)
	}
	if a := b.get("/results"); a.status != http.StatusSeeOther {
		t.Errorf("signed in without a good token: GET / is %d", a.status)
	}
	// Neither counted as a failed sign-in.
	if a := b.signIn(_testEmail, _testPassword); a.status != http.StatusSeeOther {
		t.Errorf("the right password after them: status %d", a.status)
	}
}

func TestFiveFailedSignInsAMinute(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.browser()
	for i := 1; i <= MaxFailedSignIns; i++ {
		if a := b.signIn(_testEmail, "wrong"); a.status != http.StatusUnauthorized {
			t.Fatalf("failed sign-in %d: status %d", i, a.status)
		}
		tc.clock.Advance(5 * time.Second)
	}
	// The sixth is refused, with the right password too, from any browser
	// at that address.
	for name, br := range map[string]*browser{"the same browser": b, "another browser": tc.browser()} {
		a := br.signIn(_testEmail, _testPassword)
		if a.status != http.StatusTooManyRequests || a.header.Get("Retry-After") == "" {
			t.Errorf("%s after five failures: status %d, want 429 with Retry-After", name, a.status)
		}
		wantContains(t, name, a.body, "Too many tries. Wait a minute, then try again.")
	}
	// A minute after the first failure there is room for one again.
	tc.clock.Advance(FailedSignInWindow - 25*time.Second)
	if a := b.signIn(_testEmail, "wrong"); a.status != http.StatusUnauthorized {
		t.Errorf("a minute after the first failure: status %d, want 401", a.status)
	}
	if a := b.signIn(_testEmail, _testPassword); a.status != http.StatusTooManyRequests {
		t.Errorf("five failures in the last minute again: status %d, want 429", a.status)
	}
	tc.clock.Advance(FailedSignInWindow)
	if a := b.signIn(_testEmail, _testPassword); a.status != http.StatusSeeOther {
		t.Errorf("a quiet minute later: status %d, want 303", a.status)
	}
}

func TestSignOutEndsTheSession(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()
	page := b.get("/results")
	token := b.token(page)
	u, _ := url.Parse(tc.url)
	var old *http.Cookie
	for _, c := range b.client.Jar.Cookies(u) {
		if c.Name == _sessionCookie {
			old = c
		}
	}

	// Without the session's token nothing happens.
	for name, form := range map[string]url.Values{"no token": {}, "a wrong token": {"token": {token + "x"}}} {
		if a := b.post("/sign-out", form); a.status != http.StatusForbidden {
			t.Errorf("sign-out with %s: status %d, want 403", name, a.status)
		}
		if a := b.get("/results"); a.status != http.StatusOK {
			t.Errorf("after sign-out with %s: GET / is %d", name, a.status)
		}
	}
	// Another session's token is a wrong token.
	other := tc.signedIn()
	if a := b.post("/sign-out", url.Values{"token": {other.token(other.get("/results"))}}); a.status != http.StatusForbidden {
		t.Errorf("sign-out with another session's token: status %d", a.status)
	}

	if a := b.post("/sign-out", url.Values{"token": {token}}); a.status != http.StatusSeeOther || a.location != "/sign-in" {
		t.Fatalf("sign-out: status %d to %q", a.status, a.location)
	}
	if a := b.get("/results"); a.status != http.StatusSeeOther {
		t.Errorf("after sign-out: GET / is %d", a.status)
	}
	// The cookie it had is no longer good, wherever it is sent from.
	replay := tc.browser()
	req, _ := http.NewRequest(http.MethodGet, tc.url+"/", nil)
	req.AddCookie(old)
	if a := replay.do(req); a.status != http.StatusSeeOther {
		t.Errorf("the signed-out cookie again: status %d, want sign-in", a.status)
	}
	// The other session goes on.
	if a := other.get("/results"); a.status != http.StatusOK {
		t.Errorf("the other session: status %d", a.status)
	}
}

func TestShellAndOverview(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()

	a := b.get("/results")
	wantContains(t, "overview", a.body,
		"<title>WattPlane Console: Results</title>",
		"Controller connected", "background: var(--good)",
		`<a href="/results" aria-current="page"`, `<a href="/replay" style=`, `<a href="/gpus" style=`, `<a href="/site" style=`, `<a href="/settings" style=`,
		`href="https://docs.example/README.md"`, `action="/sign-out"`, "Sign out",
		"No replay yet", "Replay a day")
	wantWithout(t, "overview", a.body, "Controller not responding", "fonts.googleapis.com", "Demo site")
	if n := strings.Count(a.body, `aria-current="page"`); n != 1 {
		t.Errorf("overview: %d current pages in the sidebar, want 1", n)
	}

	tc.set(false, false)
	a = b.get("/gpus")
	wantContains(t, "gpus with the controller down", a.body, "Controller not responding", "background: var(--bad)",
		`<a href="/gpus" aria-current="page"`, "<title>WattPlane Console: GPUs</title>")
	wantWithout(t, "gpus with the controller down", a.body, "Controller connected")

	// The pages of later steps open in the shell.
	for path, title := range map[string]string{"/replay": "Replay", "/site": "Site", "/settings": "Settings"} {
		a := b.get(path)
		if a.status != http.StatusOK {
			t.Errorf("%s: status %d", path, a.status)
		}
		wantContains(t, path, a.body, "<title>WattPlane Console: "+title+"</title>", `<a href="`+path+`" aria-current="page"`)
	}
	if a := b.get("/no-such-page"); a.status != http.StatusNotFound {
		t.Errorf("a page that does not exist, with a session: status %d", a.status)
	}

	// One server, one GPU.
	nodes := testNodes()[:1]
	nodes[0].Gpus = nodes[0].Gpus[:1]
	tc.nodes.set(nodes, nil)
	// The inventory manager down: the page still opens.
	tc.nodes.set(nil, errors.New("down"))
	if a := b.get("/results"); a.status != http.StatusOK {
		t.Errorf("overview with the inventory manager down: status %d", a.status)
	}
}

// rows returns the table rows of a page, each with its tags taken out and
// its spaces folded.
func rows(body string) []string {
	var out []string
	tag := regexp.MustCompile(`<[^>]*>`)
	for _, row := range regexp.MustCompile(`(?s)<tr>.*?</tr>`).FindAllString(body, -1) {
		out = append(out, strings.Join(strings.Fields(tag.ReplaceAllString(row, " ")), " "))
	}
	return out
}

func TestGPUsPage(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()

	a := b.get("/gpus")
	if a.status != http.StatusOK {
		t.Fatalf("status %d", a.status)
	}
	got := rows(a.body)
	want := []string{
		"GPU Work running Class Use now State Limit now Lowest in the last replay",
		"rack-a 2 × Test GPU, 120 to 400 W each",
		"GPU 0 jobs/serve-1 Firm 100% Working 400 W –",
		"GPU 1 jobs/batch-1 Flexible 100% Working 400 W –",
		"rack-b 2 × Test GPU, 120 to 400 W each",
		"GPU 0 jobs/serve-2 Firm 100% Working 400 W –",
		// No pod: no work, and flexible whatever class the sample names.
		"GPU 1 No work Flexible 100% Working 400 W –",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	wantContains(t, "gpus", a.body,
		"GPUs on this site",
		"Both reporting", "Test GPU, 120 to 400 W", "Keep their power first", "Slow down first",
		"No replay running. Every GPU is at full power.",
		"wattplane.baaz.dev/class: firm", "Read more in the docs",
		`<script src="/static/live.js"></script>`, `data-src="/gpus/live"`,
		`scope="col"`, `scope="row"`, `scope="rowgroup"`)
	// "Add servers" leads to the install command.
	wantContains(t, "gpus", a.body, `<a href="/gpus/add" style=`, "Add servers")

	// The part that reloads holds the same numbers and no shell.
	live := b.get("/gpus/live")
	if live.status != http.StatusOK || strings.Join(rows(live.body), "\n") != strings.Join(want, "\n") {
		t.Errorf("/gpus/live: status %d, rows:\n%s", live.status, strings.Join(rows(live.body), "\n"))
	}
	wantWithout(t, "/gpus/live", live.body, "<html", "<aside", "Sign out")
	wantContains(t, "/gpus/live", live.body, "No replay running. Every GPU is at full power.")
}

func TestGPUsPageLineAboveTheTable(t *testing.T) {
	const atRest = "No replay running. Every GPU is at full power."
	tc := newTestConsole(t)
	b := tc.signedIn()

	// A replay running, every GPU at full power: not both true.
	tc.set(true, true)
	body := b.get("/gpus/live").body
	wantContains(t, "replay running", body, "0 GPUs are below full power.")
	wantWithout(t, "replay running", body, atRest)

	// No replay, one GPU below full power, then two.
	tc.set(true, false)
	nodes := testNodes()
	nodes[0].Gpus[0].Sample.EnforcedLimitMw = 399_000
	tc.nodes.set(nodes, nil)
	body = b.get("/gpus/live").body
	wantContains(t, "one GPU below", body, "1 GPU is below full power.", "399 W")
	wantWithout(t, "one GPU below", body, atRest)
	nodes[1].Gpus[0].Sample.EnforcedLimitMw = 120_000
	body = b.get("/gpus/live").body
	wantContains(t, "two GPUs below", body, "2 GPUs are below full power.", "120 W")

	// The simulator not answering: no replay is running.
	tc.nodes.set(testNodes(), nil)
	tc.set(true, false)
	wantContains(t, "at rest", b.get("/gpus/live").body, atRest)
}

func TestGPUsPageFollowsTheInventory(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()

	// A pod's class label changes: the next reload shows it.
	nodes := testNodes()
	nodes[0].Gpus[0].Sample.WorkloadClass = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM
	tc.nodes.set(nodes, nil)
	got := rows(b.get("/gpus/live").body)
	if got[3] != "GPU 1 jobs/batch-1 Firm 100% Working 400 W –" {
		t.Errorf("after the label changed: %q", got[3])
	}

	// A server that stopped reporting, a GPU with no sample yet, a removed
	// GPU and a second model.
	nodes = testNodes()
	nodes[1].Status = inventoryv1.NodeStatus_NODE_STATUS_STALE
	nodes[1].Gpus[1].Sample = nil
	nodes[1].Gpus[0].Info.Model = "Other GPU"
	gone := testGPU(2, "gone", inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM, 400)
	gone.RemovedAt = nodes[1].GetLastSeenAt()
	tc.nodes.set(nodes, nil)
	body := b.get("/gpus").body
	got = rows(body)
	want := []string{
		"rack-b 2 GPUs, not reporting",
		"GPU 0 jobs/serve-2 Firm 100% Working 400 W –",
		"GPU 1 No work Flexible – – – –",
	}
	if strings.Join(got[4:], "\n") != strings.Join(want, "\n") {
		t.Errorf("rows of the second server:\n%s\nwant:\n%s", strings.Join(got[4:], "\n"), strings.Join(want, "\n"))
	}
	wantContains(t, "one server stale", body, "1 of 2 reporting", "Several models")

	// No server at all.
	tc.nodes.set(nil, nil)
	body = b.get("/gpus").body
	wantContains(t, "no server", body, "No server is reporting yet.", "None reporting")

	// The inventory manager down: the page says so and does not claim
	// that all is well.
	tc.nodes.set(nil, errors.New("down"))
	a := b.get("/gpus/live")
	if a.status != http.StatusOK {
		t.Errorf("/gpus/live with the inventory manager down: status %d", a.status)
	}
	wantContains(t, "inventory manager down", a.body, "The inventory manager is not answering.")
	wantWithout(t, "inventory manager down", a.body, "Every GPU is at full power.")
}

func TestGPUsPageSaysWhenADriverRefusedALimit(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()
	wantWithout(t, "no refusal", b.get("/gpus").body, "Limit refused")

	nodes := testNodes()
	for _, g := range nodes[0].Gpus {
		if g.GetInfo().GetIndex() == 1 {
			g.Sample.LimitError = `NVML: GPU GPU-1: set the limit to 155000 mW: Insufficient Permissions <root>`
		}
	}
	tc.nodes.set(nodes, nil)
	for _, path := range []string{"/gpus", "/gpus/live"} {
		body := b.get(path).body
		got := rows(body)
		// Only that GPU, in its "Limit now" cell, before the limit it
		// still enforces.
		if got[2] != "GPU 0 jobs/serve-1 Firm 100% Working 400 W –" || got[3] != "GPU 1 jobs/batch-1 Flexible 100% Working Limit refused 400 W –" {
			t.Errorf("%s: rows of the first server:\n%s", path, strings.Join(got[2:4], "\n"))
		}
		if n := strings.Count(body, "Limit refused"); n != 1 {
			t.Errorf("%s: \"Limit refused\" %d times, want once", path, n)
		}
		// The driver's own words are the tag's tooltip, escaped.
		wantContains(t, path, body, `title="NVML: GPU GPU-1: set the limit to 155000 mW: Insufficient Permissions &lt;root&gt;"`)
	}
}

func TestPagesEscapeWhatTheyAreTold(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()
	nodes := testNodes()
	nodes[0].Info.Name = `<script>alert(1)</script>`
	nodes[0].Gpus[0].Sample.PodName = `"><img src=x>`
	tc.nodes.set(nodes, nil)
	body := b.get("/gpus").body
	wantWithout(t, "gpus", body, "<script>alert(1)", "<img src=x>")
	wantContains(t, "gpus", body, "&lt;script&gt;alert(1)")
}

func TestWithNoSiteEveryPageLeadsToTheSites(t *testing.T) {
	tc := newTestConsole(t)
	b := tc.signedIn()
	tc.inv.mu.Lock()
	tc.inv.sites = nil
	tc.inv.mu.Unlock()
	for _, path := range []string{"/results", "/replay", "/gpus", "/site"} {
		if a := b.get(path); a.status != http.StatusSeeOther || a.location != "/sites" {
			t.Errorf("%s with no site: status %d to %q, want 303 to /sites", path, a.status, a.location)
		}
	}
	// With no site at all, the Sites page says so and offers New site,
	// which has its way back.
	sites := b.get("/sites")
	if sites.status != http.StatusOK {
		t.Errorf("/sites with no site: status %d to %q, want 200", sites.status, sites.location)
	}
	wantContains(t, "Sites with no site", sites.body, "data-no-site", "No site yet.", `href="/sites/new"`)
	wantContains(t, "the first site", b.get("/sites/new").body, "Site type", "EV charging site", "Data center rack", `<a href="/sites"`, ">Cancel<")
}

// The console offers its own source on the sign-in page and at the foot
// of the side menu, at the address it was given.
func TestTheConsoleOffersItsSource(t *testing.T) {
	tc := newTestConsole(t)
	link := `<a href="https://code.example/wattplane" data-source-code target="_blank" rel="noopener"`
	says(t, tc.browser().get("/sign-in").body, link, "Source code")
	b := tc.signedIn()
	says(t, b.get("/sites").body, link, "Source code")
	says(t, b.get("/gpus").body, link)
}
