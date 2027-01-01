// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/driver/evcc"
	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/inventorymanager"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres/postgrestest"
	"github.com/baazhq/wattplane/internal/site"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// The tests of many real sites run the site controller's loops against a
// real inventory manager on its own Postgres database, which finds each
// site from the token of its node agents, as it does in an install.

const (
	_sideToken = "wp_test-side-token"
	_testKey   = "test-key-of-the-console"
)

// movingClock is a clock a test can move: the real time plus what the
// test added, or a fixed time the test advances.
type movingClock struct {
	mu     sync.Mutex
	fixed  time.Time
	offset time.Duration
}

func (c *movingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.fixed.IsZero() {
		return c.fixed
	}
	return time.Now().Add(c.offset)
}

func (c *movingClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.fixed.IsZero() {
		c.fixed = c.fixed.Add(d)
		return
	}
	c.offset += d
}

// install is one inventory manager with its database.
type install struct {
	t        *testing.T
	clock    *movingClock
	dial     func(token string) *grpc.ClientConn
	control  inventoryv1.ControlServiceClient
	query    inventoryv1.QueryServiceClient
	settings inventoryv1.SettingsServiceClient
	sites    inventoryv1.SiteServiceClient
	runs     inventoryv1.RunServiceClient
	// side is the simulated side: its agents carry the install's token.
	side *testRealSite
}

// newInstall starts an inventory manager. With a zero start the clock is
// the real one.
func newInstall(t *testing.T, start time.Time) *install {
	t.Helper()
	db := postgrestest.Open(t)
	in := &install{t: t, clock: &movingClock{fixed: start}}
	inv := inventorymanager.New(db, inventorymanager.Config{Now: in.clock.Now, AgentToken: _sideToken})
	srv := grpc.NewServer(grpc.UnaryInterceptor(inv.Interceptor()))
	inv.Register(srv)
	lis := bufconn.Listen(1 << 20)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		<-done
	})
	in.dial = func(token string) *grpc.ClientConn {
		opts := []grpc.DialOption{
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		}
		if token != "" {
			opts = append(opts, grpc.WithPerRPCCredentials(sitetoken.Credentials(token)))
		}
		conn, err := grpc.NewClient("passthrough:///inventory", opts...)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	conn := in.dial("")
	in.control = inventoryv1.NewControlServiceClient(conn)
	in.query = inventoryv1.NewQueryServiceClient(conn)
	in.settings = inventoryv1.NewSettingsServiceClient(conn)
	in.sites = inventoryv1.NewSiteServiceClient(conn)
	in.runs = inventoryv1.NewRunServiceClient(conn)
	in.side = &testRealSite{in: in, agent: inventoryv1.NewAgentServiceClient(in.dial(_sideToken))}
	return in
}

// store is the controller's store, for the simulated side.
func (in *install) store() *inventory.Client {
	return inventory.NewClient(in.control, nil)
}

// testRealSite is a real site of a test, or the simulated side with id
// zero, with the client its node agents call with.
type testRealSite struct {
	in    *install
	id    int64
	agent inventoryv1.AgentServiceClient
	// servers is the site's GPU servers and their GPUs, as registered.
	servers map[string][]string
}

// realSite makes a real site of a kind of place, with its token and the
// settings given.
func (in *install) realSite(place string, pairs ...string) *testRealSite {
	in.t.Helper()
	ctx := context.Background()
	resp, err := in.sites.CreateSite(ctx, &inventoryv1.CreateSiteRequest{Source: "live"})
	if err != nil {
		in.t.Fatalf("make a real site: %v", err)
	}
	s := &testRealSite{in: in, id: resp.GetSite().GetId()}
	nonce, err := sitetoken.NewNonce()
	if err != nil {
		in.t.Fatal(err)
	}
	made := sitetoken.Make([]byte(_testKey), nonce)
	tok, err := in.sites.EnsureSiteToken(ctx, &inventoryv1.EnsureSiteTokenRequest{
		Nonce: nonce, TokenHash: sitetoken.Hash(made), SiteId: s.id, Kind: inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_AGENT,
	})
	if err != nil {
		in.t.Fatalf("the token of site %d: %v", s.id, err)
	}
	s.agent = inventoryv1.NewAgentServiceClient(in.dial(sitetoken.Make([]byte(_testKey), tok.GetToken().GetNonce())))
	s.set(append([]string{"site.place", place, "controller.raise_cooldown", "0s"}, pairs...)...)
	return s
}

func (s *testRealSite) set(pairs ...string) {
	s.in.t.Helper()
	req := &inventoryv1.UpdateSettingsRequest{SiteId: s.id}
	for i := 0; i < len(pairs); i += 2 {
		req.Changes = append(req.Changes, &inventoryv1.SettingChange{Key: pairs[i], Value: pairs[i+1]})
	}
	if _, err := s.in.settings.UpdateSettings(context.Background(), req); err != nil {
		s.in.t.Fatalf("site %d: update settings %v: %v", s.id, pairs, err)
	}
}

// register registers a GPU server at the site in Set limits, with GPUs
// of 150 W to 600 W and 200 W of base power, and plays its first report.
func (s *testRealSite) register(name string, uuids ...string) {
	s.in.t.Helper()
	req := &inventoryv1.RegisterNodeRequest{Node: &inventoryv1.NodeInfo{
		Cluster: "c1", Name: name, BasePowerMw: 200_000, LimitMode: inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS,
	}}
	for i, u := range uuids {
		req.Gpus = append(req.Gpus, &inventoryv1.GpuInfo{
			Uuid: u, Index: int32(i), Model: "Test GPU 600W",
			MinLimitMw: 150_000, MaxLimitMw: 600_000, DefaultLimitMw: 600_000, SafeLimitMw: 150_000,
		})
	}
	if _, err := s.agent.RegisterNode(context.Background(), req); err != nil {
		s.in.t.Fatalf("site %d: register %s: %v", s.id, name, err)
	}
	if s.servers == nil {
		s.servers = map[string][]string{}
	}
	s.servers[name] = uuids
	s.report(600_000)
}

// report plays one report of every server's agent, each GPU enforcing
// enforcedMW, and returns the limits the agents are told, by GPU.
func (s *testRealSite) report(enforcedMW int64) map[string]int64 {
	s.in.t.Helper()
	out := map[string]int64{}
	for name, uuids := range s.servers {
		req := &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: name}
		for _, u := range uuids {
			req.Samples = append(req.Samples, &inventoryv1.GpuSample{Uuid: u, PowerDrawMw: enforcedMW, EnforcedLimitMw: enforcedMW})
		}
		resp, err := s.agent.ReportSamples(context.Background(), req)
		if err != nil {
			s.in.t.Fatalf("site %d: report of %s: %v", s.id, name, err)
		}
		for _, l := range resp.GetLimits() {
			out[l.GetUuid()] = l.GetLimitMw()
		}
	}
	return out
}

// loop is the site's loop, as the controller makes it: with no device of
// the config file, and the config file's evcc timeout.
func (s *testRealSite) loop(cfg Config) *Server {
	if cfg.Logger == nil {
		cfg.Logger = log.New(io.Discard, "", 0)
	}
	cfg.Now = s.in.clock.Now
	if cfg.StaleAfter == 0 {
		cfg.StaleAfter = 15 * time.Second
	}
	if cfg.DecisionOptions.MinRaiseMW == 0 {
		cfg.DecisionOptions.MinRaiseMW = 5_000
	}
	if cfg.Evcc == nil {
		cfg.Evcc = &evcc.Client{Timeout: time.Second}
	}
	return New(noSupply{}, s.in.store().ForSite(s.id), cfg)
}

// noSupply is the supply reader of a real site's loop.
type noSupply struct{}

func (noSupply) ReadAll(context.Context) (site.Supply, error) {
	return site.Supply{}, fmt.Errorf("%s: the loop of a real site reads no device", ErrWordSiteTypeUnknown)
}

func (s *testRealSite) readings() []*inventoryv1.SupplyReading {
	s.in.t.Helper()
	resp, err := s.in.query.ListSupplyReadings(context.Background(), &inventoryv1.ListSupplyReadingsRequest{PageSize: 1000, SiteId: s.id})
	if err != nil {
		s.in.t.Fatalf("site %d: list readings: %v", s.id, err)
	}
	return resp.GetReadings()
}

func (s *testRealSite) decisions() []*inventoryv1.Decision {
	s.in.t.Helper()
	resp, err := s.in.query.ListDecisions(context.Background(), &inventoryv1.ListDecisionsRequest{PageSize: 1000, SiteId: s.id})
	if err != nil {
		s.in.t.Fatalf("site %d: list decisions: %v", s.id, err)
	}
	return resp.GetDecisions()
}

// tickAll moves the clock 3 s on, plays a report of every site and one
// tick of every loop.
func (in *install) tickAll(sites []*testRealSite, loops []*Server) {
	in.t.Helper()
	in.clock.Advance(3 * time.Second)
	for i, s := range sites {
		s.report(600_000)
		if err := loops[i].Step(context.Background()); err != nil {
			in.t.Fatalf("site %d: Step: %v", s.id, err)
		}
	}
}

func limitsText(limits map[string]int64) string {
	keys := make([]string, 0, len(limits))
	for k := range limits {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%d W ", k, limits[k]/1000)
	}
	return strings.TrimSpace(b.String())
}

// hangingEvcc is an evcc that accepts every connection and never answers.
func hangingEvcc(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := lis.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = lis.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return "http://" + lis.Addr().String()
}

// supervised runs a Supervisor over the install until the test ends or
// stop is called. Its loops tick every interval on the real clock.
func (in *install) supervised(interval time.Duration) (v *Supervisor, stop func()) {
	in.t.Helper()
	quiet := log.New(io.Discard, "", 0)
	cfg := func() Config {
		return Config{
			PollInterval: interval, StaleAfter: 15 * time.Second, Now: in.clock.Now, Logger: quiet,
			DecisionOptions: decision.Options{MinRaiseMW: 5_000},
			Evcc:            &evcc.Client{Timeout: 2 * time.Second},
		}
	}
	side := New(&fakeSupply{sup: site.Supply{AvailableNowMW: 3_000_000}}, in.store(), cfg())
	v = NewSupervisor(side, in.store(), func(id int64) *Server {
		return New(noSupply{}, in.store().ForSite(id), cfg())
	}, 200*time.Millisecond, quiet)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		v.Run(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	in.t.Cleanup(stop)
	return v, stop
}

// status is the Supervisor's GET /status, or GET /status?site=ID.
func supervisorStatus(t *testing.T, v *Supervisor, query string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	v.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status"+query, nil))
	var out map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return rec.Code, out
}

// gaps is the longest and the mean time between two readings of a site
// that were read at or after since, and how many readings that is.
func (s *testRealSite) gaps(since time.Time) (longest, mean time.Duration, n int) {
	var at []time.Time
	for _, r := range s.readings() {
		if t := r.GetReadAt().AsTime(); !t.Before(since) {
			at = append(at, t)
		}
	}
	slices.SortFunc(at, func(a, b time.Time) int { return a.Compare(b) })
	if len(at) < 2 {
		return 0, 0, len(at)
	}
	for i := 1; i < len(at); i++ {
		longest = max(longest, at[i].Sub(at[i-1]))
	}
	return longest, at[len(at)-1].Sub(at[0]) / time.Duration(len(at)-1), len(at)
}

func waitFor(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("after %s: %s", within, what)
}

// A loop starts within 10 seconds of its site being made and stops when
// the site is deleted, with no restart, and /status lists every loop.
func TestALoopStartsWhenItsSiteIsMadeAndStopsWhenItIsDeleted(t *testing.T) {
	in := newInstall(t, time.Time{})
	v, _ := in.supervised(200 * time.Millisecond)

	if _, st := supervisorStatus(t, v, ""); st["source"] != "none" && st["source"] != "simulator" {
		t.Errorf("with no real site: /status source = %v", st["source"])
	}
	made := time.Now()
	x := in.realSite("rack", "site.connection_limit", "3000")
	x.register("node-a", "GPU-X0", "GPU-X1")
	waitFor(t, 10*time.Second, "the new site has no reading", func() bool { return len(x.readings()) > 0 })
	t.Logf("the loop of a new site stored its first reading %s after the site was made", time.Since(made).Round(10*time.Millisecond))

	_, st := supervisorStatus(t, v, "")
	lines, _ := st["sites"].([]any)
	if len(lines) != 1 {
		t.Fatalf("/status sites = %v, want one loop", st["sites"])
	}
	line, _ := lines[0].(map[string]any)
	if line["site_id"] != float64(x.id) || line["source"] != "fixed" || line["last_read_error"] != "" || line["last_tick_at"] == nil || line["last_read_at"] == nil {
		t.Errorf("/status sites[0] = %v", line)
	}
	code, own := supervisorStatus(t, v, fmt.Sprintf("?site=%d", x.id))
	if code != http.StatusOK || own["site_id"] != float64(x.id) || own["source"] != "fixed" {
		t.Errorf("/status?site=%d = %d %v", x.id, code, own["source"])
	}
	if code, _ := supervisorStatus(t, v, "?site=987654"); code != http.StatusNotFound {
		t.Errorf("/status of a site with no loop = %d, want 404", code)
	}

	if _, err := in.sites.DeleteSite(context.Background(), &inventoryv1.DeleteSiteRequest{SiteId: x.id}); err != nil {
		t.Fatalf("delete the site: %v", err)
	}
	waitFor(t, 10*time.Second, "the deleted site's loop still runs", func() bool { return len(v.Sites()) == 0 })
}

// X's evcc accepts the connection and never answers. Y's ticks keep
// their interval, measured.
func TestASiteWhoseEvccNeverAnswersDelaysNoOtherSite(t *testing.T) {
	const interval = 250 * time.Millisecond
	in := newInstall(t, time.Time{})
	x := in.realSite("solar_battery", "site.evcc_url", hangingEvcc(t),
		"site.rated_ac", "3000", "site.battery_max_discharge", "3000", "site.battery_reserve", "20")
	x.register("node-a", "GPU-X0", "GPU-X1")
	y := in.realSite("rack", "site.connection_limit", "3000")
	y.register("node-a", "GPU-Y0", "GPU-Y1")
	in.supervised(interval)

	waitFor(t, 10*time.Second, "Y has no reading", func() bool { return len(y.readings()) > 2 })
	since := time.Now()
	time.Sleep(6 * time.Second)
	longest, mean, n := y.gaps(since)
	xLongest, xMean, xn := x.gaps(since)
	t.Logf("Y, poll interval %s: %d ticks in 6 s, mean interval %s, longest %s", interval, n, mean.Round(time.Millisecond), longest.Round(time.Millisecond))
	t.Logf("X, whose evcc never answers (timeout 2 s): %d ticks, mean interval %s, longest %s", xn, xMean.Round(time.Millisecond), xLongest.Round(time.Millisecond))
	if n < 18 || longest > 2*interval {
		t.Errorf("Y's ticks did not keep their interval of %s: %d ticks in 6 s, the longest gap %s", interval, n, longest)
	}
	if xn == 0 {
		t.Fatal("X has no reading: a failed read is stored too")
	}
	if got := x.readings()[0].GetError(); !strings.HasPrefix(got, "evcc_unreachable") {
		t.Errorf("X's reading says %q, want evcc_unreachable", got)
	}
}

// Thirty real sites, one of which never answers: the other twenty-nine
// keep their interval, measured.
func TestThirtySitesOneOfWhichNeverAnswers(t *testing.T) {
	const interval = 500 * time.Millisecond
	in := newInstall(t, time.Time{})
	hung := in.realSite("solar_battery", "site.evcc_url", hangingEvcc(t),
		"site.rated_ac", "3000", "site.battery_max_discharge", "3000", "site.battery_reserve", "20")
	hung.register("node-a", "GPU-H0")
	var others []*testRealSite
	for i := range 29 {
		s := in.realSite("rack", "site.connection_limit", "3000")
		// Every site has a server of the same cluster and node name.
		s.register("node-a", fmt.Sprintf("GPU-%02d-0", i), fmt.Sprintf("GPU-%02d-1", i))
		others = append(others, s)
	}
	v, _ := in.supervised(interval)
	waitFor(t, 20*time.Second, "not every site has a loop and readings", func() bool {
		if len(v.Sites()) != 30 {
			return false
		}
		for _, s := range others {
			if len(s.readings()) < 2 {
				return false
			}
		}
		return true
	})
	since := time.Now()
	time.Sleep(8 * time.Second)
	var worst, sum time.Duration
	fewest := 1 << 30
	for _, s := range others {
		longest, mean, n := s.gaps(since)
		worst, sum, fewest = max(worst, longest), sum+mean, min(fewest, n)
		if n < 12 || longest > 2*interval {
			t.Errorf("site %d did not keep its interval of %s: %d ticks in 8 s, the longest gap %s", s.id, interval, n, longest)
		}
	}
	_, _, hn := hung.gaps(since)
	t.Logf("29 sites, poll interval %s, 8 s: mean interval %s, the longest gap of any %s, the fewest ticks of any %d; the site that never answers ticked %d times",
		interval, (sum / 29).Round(time.Millisecond), worst.Round(time.Millisecond), fewest, hn)
	_, st := supervisorStatus(t, v, "")
	if lines, _ := st["sites"].([]any); len(lines) != 30 {
		t.Errorf("/status lists %d loops, want 30", len(lines))
	}
}

// X's evcc is down. After controller.supply_stale_after X's GPUs are at
// the safe limit with the reason, and Y's limits are as they were.
func TestASiteWhoseEvccIsDownGoesToItsSafeLimitAlone(t *testing.T) {
	in := newInstall(t, _t0)
	f := newFakeEvcc(t, "day.json")
	x := in.realSite("solar_battery", "site.evcc_url", f.srv.URL,
		"site.rated_ac", "3000", "site.battery_max_discharge", "3000", "site.battery_reserve", "20", "site.battery_capacity", "13500")
	// Eight GPUs want 4,800 W at their fullest, more than the inverter's
	// 3,000 W: the site's loop lowers them.
	x.register("node-a", "GPU-X0", "GPU-X1", "GPU-X2", "GPU-X3")
	x.register("node-b", "GPU-X4", "GPU-X5", "GPU-X6", "GPU-X7")
	y := in.realSite("rack", "site.connection_limit", "1000")
	y.register("node-a", "GPU-Y0", "GPU-Y1")
	sites := []*testRealSite{x, y}
	loops := []*Server{x.loop(Config{}), y.loop(Config{})}
	for range 4 {
		in.tickAll(sites, loops)
	}
	xBefore, yBefore := x.report(600_000), y.report(600_000)
	if len(xBefore) != 8 || len(yBefore) != 2 {
		t.Fatalf("before: X is told %q and Y %q, want a limit for each GPU", limitsText(xBefore), limitsText(yBefore))
	}
	if got := x.readings()[0].GetError(); got != "" {
		t.Fatalf("X's read failed before its evcc went down: %s", got)
	}

	f.fail(http.StatusInternalServerError)
	// 15 s is controller.supply_stale_after: six ticks of 3 s pass it.
	for range 6 {
		in.tickAll(sites, loops)
	}
	xAfter, yAfter := x.report(600_000), y.report(600_000)
	for uuid, mw := range xAfter {
		if mw != 150_000 {
			t.Errorf("X's %s is told %d W after its evcc went down, want its safe limit of 150 W", uuid, mw/1000)
		}
	}
	if len(xAfter) != 8 {
		t.Errorf("X is told %q, want its eight GPUs at the safe limit", limitsText(xAfter))
	}
	var reasons []string
	for _, d := range x.decisions() {
		if d.GetNewLimitMw() == 150_000 && !slices.Contains(reasons, d.GetReason()) {
			reasons = append(reasons, d.GetReason())
		}
	}
	if !slices.Equal(reasons, []string{"supply_stale"}) {
		t.Errorf("X's GPUs went to the safe limit with the reasons %q, want %q", reasons, "supply_stale")
	}
	if got := x.readings()[0].GetError(); !strings.HasPrefix(got, "evcc_unreachable") {
		t.Errorf("X's reading says %q, want evcc_unreachable", got)
	}
	if limitsText(yAfter) != limitsText(yBefore) {
		t.Errorf("Y's limits changed while X's evcc was down: %q, were %q", limitsText(yAfter), limitsText(yBefore))
	}
	for _, d := range y.decisions() {
		if d.GetStale() || d.GetReason() == "supply_stale" {
			t.Errorf("Y has a decision made on a stale supply: %v", d)
		}
	}
	t.Logf("X before %q, after %q (%s); Y before and after %q", limitsText(xBefore), limitsText(xAfter), strings.Join(reasons, ","), limitsText(yAfter))
}

// Two sites with different controller.margin are each planned with their
// own.
func TestTwoSitesAreEachPlannedWithTheirOwnMargin(t *testing.T) {
	in := newInstall(t, _t0)
	// 1,000 W on the connection, 200 W of base power: 800 W for two GPUs.
	x := in.realSite("rack", "site.connection_limit", "1000")
	x.register("node-a", "GPU-X0", "GPU-X1")
	y := in.realSite("rack", "site.connection_limit", "1000", "controller.margin", "200")
	y.register("node-a", "GPU-Y0", "GPU-Y1")
	sites := []*testRealSite{x, y}
	loops := []*Server{x.loop(Config{}), y.loop(Config{})}
	for range 4 {
		in.tickAll(sites, loops)
	}
	sum := func(limits map[string]int64) (total int64) {
		for _, mw := range limits {
			total += mw
		}
		return total
	}
	xl, yl := x.report(600_000), y.report(600_000)
	if sum(xl) != 800_000 || sum(yl) != 600_000 {
		t.Errorf("X, with no margin, is told %q and Y, with a margin of 200 W, %q: want 800 W and 600 W in all", limitsText(xl), limitsText(yl))
	}
	// X's margin changes: Y's plan does not.
	x.set("controller.margin", "400")
	for range 3 {
		in.tickAll(sites, loops)
	}
	xl, yl2 := x.report(600_000), y.report(600_000)
	if sum(xl) != 400_000 || limitsText(yl2) != limitsText(yl) {
		t.Errorf("after X's margin became 400 W: X is told %q and Y %q, want 400 W in all for X and Y as it was, %q", limitsText(xl), limitsText(yl2), limitsText(yl))
	}
}

// Two sites in different time zones each reach controller.ready_by on
// their own clock.
func TestTwoSitesInDifferentTimeZonesEachFollowTheirOwnClock(t *testing.T) {
	in := newInstall(t, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	// One evcc answer for both, so that only the clock differs: sun, and
	// a battery that is not full.
	f := newFakeEvcc(t, "day.json")
	mk := func(zone, gpu string) *testRealSite {
		s := in.realSite("solar_battery", "site.evcc_url", f.srv.URL, "site.time_zone", zone,
			"site.rated_ac", "3000", "site.battery_max_discharge", "3000", "site.battery_reserve", "20", "site.battery_capacity", "13500",
			"controller.battery_until", "07:30", "controller.ready_by", "16:00")
		s.register("node-a", gpu+"0", gpu+"1", gpu+"2", gpu+"3")
		return s
	}
	// In June Tashkent is 5 hours ahead of UTC and Denver 6 behind.
	x, y := mk("Asia/Tashkent", "GPU-X"), mk("America/Denver", "GPU-Y")
	sites := []*testRealSite{x, y}
	loops := []*Server{x.loop(Config{}), y.loop(Config{})}
	for range 3 {
		in.tickAll(sites, loops)
	}
	plan := func(s *testRealSite) string {
		r := s.readings()[0]
		return fmt.Sprintf("%s %d W", r.GetBudgetRule(), r.GetBudgetMw()/1000)
	}
	// The plan of each site at every hour of a day, by the hour on the
	// site's own clock.
	byHour := map[*testRealSite]map[int]string{x: {}, y: {}}
	differed := 0
	for range 24 {
		in.tickAll(sites, loops)
		in.tickAll(sites, loops)
		now := in.clock.Now()
		for _, s := range sites {
			zone, err := time.LoadLocation(map[*testRealSite]string{x: "Asia/Tashkent", y: "America/Denver"}[s])
			if err != nil {
				t.Fatal(err)
			}
			byHour[s][now.In(zone).Hour()] = plan(s)
		}
		if plan(x) != plan(y) {
			differed++
		}
		in.clock.Advance(time.Hour - 6*time.Second)
	}
	for hour := range 24 {
		if byHour[x][hour] != byHour[y][hour] {
			t.Errorf("at %02d:00 on its own clock X plans %q and Y %q: want the same", hour, byHour[x][hour], byHour[y][hour])
		}
	}
	// The hour before ready_by the day's plan saves for the night; in the
	// morning it does not.
	if byHour[x][15] == byHour[x][9] {
		t.Errorf("X plans %q at 15:00 and at 09:00 on its clock: the test's day has no rule to see", byHour[x][15])
	}
	if differed == 0 {
		t.Error("at no hour of the day did the two sites plan differently: they are not on different clocks")
	}
	t.Logf("on its own clock each site plans %q at 09:00 and %q at 15:00, the hour before ready_by; at the same moment they planned differently in %d of 24 hours",
		byHour[x][9], byHour[x][15], differed)
	for _, s := range sites {
		if got := loops[slices.Index(sites, s)].Status()["settings"].(map[string]any)["site_time_zone"]; got != map[*testRealSite]string{x: "Asia/Tashkent", y: "America/Denver"}[s] {
			t.Errorf("site %d: /status site_time_zone = %v", s.id, got)
		}
	}
}

// After a restart of the controller every site's loop runs again and
// renews its limits.
func TestAfterARestartEverySitesLoopRunsAgain(t *testing.T) {
	in := newInstall(t, time.Time{})
	var sites []*testRealSite
	for i := range 3 {
		s := in.realSite("rack", "site.connection_limit", "1000")
		s.register("node-a", fmt.Sprintf("GPU-%d-0", i), fmt.Sprintf("GPU-%d-1", i))
		sites = append(sites, s)
	}
	// How long the limits its agents hold stay valid: zero once the
	// site's loop has been silent for inventory.limits_valid_for.
	validFor := func(s *testRealSite) time.Duration {
		resp, err := s.agent.ReportSamples(context.Background(), &inventoryv1.ReportSamplesRequest{
			Cluster: "c1", NodeName: "node-a",
			Samples: []*inventoryv1.GpuSample{{Uuid: s.servers["node-a"][0], PowerDrawMw: 400_000, EnforcedLimitMw: 400_000}},
		})
		if err != nil {
			t.Fatalf("site %d: report: %v", s.id, err)
		}
		return resp.GetLimitsValidFor().AsDuration()
	}
	told := func(s *testRealSite) bool { return len(s.report(600_000)) == 2 && validFor(s) > 0 }
	all := func(ok func(*testRealSite) bool) bool {
		for _, s := range sites {
			if !ok(s) {
				return false
			}
		}
		return true
	}

	_, stop := in.supervised(200 * time.Millisecond)
	waitFor(t, 10*time.Second, "not every site's agents are told limits", func() bool { return all(told) })
	stop()

	// The controller is down for longer than inventory.limits_valid_for,
	// 15 s: every site's limits have run out.
	in.clock.Advance(20 * time.Second)
	for _, s := range sites {
		if got := validFor(s); got != 0 {
			t.Fatalf("site %d: with the controller down for 20 s its limits are still valid for %s", s.id, got)
		}
	}
	before := map[int64]int{}
	for _, s := range sites {
		before[s.id] = len(s.readings())
	}

	v, _ := in.supervised(200 * time.Millisecond)
	waitFor(t, 10*time.Second, "after the restart not every site has a loop, new readings and limits again", func() bool {
		return len(v.Sites()) == 3 && all(func(s *testRealSite) bool { return len(s.readings()) > before[s.id] && told(s) })
	})
}

// With a real site live, the simulated side's loop goes on with its own
// GPU servers, as it does through a replay, and neither changes a limit
// of the other.
func TestTheSimulatedSideAndARealSiteLimitOnlyTheirOwnGPUs(t *testing.T) {
	in := newInstall(t, _t0)
	// The simulated side: two GPUs on a server with the install's token,
	// and a supply the test moves as a replay does.
	in.side.register("node-a", "GPU-S0", "GPU-S1")
	sim := &fakeSupply{sup: site.Supply{AvailableNowMW: 1_000_000}}
	sideSet := &testRealSite{in: in}
	sideSet.set("controller.raise_cooldown", "0s")
	side := New(sim, in.store(), Config{
		StaleAfter: 15 * time.Second, Now: in.clock.Now, Logger: log.New(io.Discard, "", 0),
		DecisionOptions: decision.Options{MinRaiseMW: 5_000},
	})
	// The real site has a server of the same cluster and node name.
	x := in.realSite("rack", "site.connection_limit", "1000")
	x.register("node-a", "GPU-X0", "GPU-X1")
	sites := []*testRealSite{in.side, x}
	loops := []*Server{side, x.loop(Config{})}
	for range 4 {
		in.tickAll(sites, loops)
	}
	xBefore := x.report(600_000)
	if len(xBefore) != 2 {
		t.Fatalf("the real site's agents are told %q, want a limit for each GPU", limitsText(xBefore))
	}
	xDecisions := len(x.decisions())

	// A replay's day on the simulated side: the supply falls and rises.
	var seen []string
	for _, mw := range []int64{800_000, 600_000, 500_000, 700_000, 1_400_000} {
		sim.sup = site.Supply{AvailableNowMW: mw}
		in.tickAll(sites, loops)
		in.tickAll(sites, loops)
		seen = append(seen, limitsText(in.side.report(600_000)))
	}
	if len(slices.Compact(slices.Clone(seen))) < 4 {
		t.Errorf("the simulated side's limits did not follow its supply: %q", seen)
	}
	for _, d := range in.side.decisions() {
		if !strings.HasPrefix(d.GetGpuUuid(), "GPU-S") {
			t.Errorf("the simulated side has a decision for %s, a GPU of the real site", d.GetGpuUuid())
		}
	}
	for _, d := range x.decisions() {
		if !strings.HasPrefix(d.GetGpuUuid(), "GPU-X") {
			t.Errorf("the real site has a decision for %s, a GPU of the simulated side", d.GetGpuUuid())
		}
	}
	if got := x.report(600_000); limitsText(got) != limitsText(xBefore) || len(x.decisions()) != xDecisions {
		t.Errorf("the real site's limits changed while the simulated side's supply moved: %q with %d decisions, were %q with %d",
			limitsText(got), len(x.decisions()), limitsText(xBefore), xDecisions)
	}

	// And the other way: the real site's limit changes, the simulated
	// side's limits do not.
	sideBefore := limitsText(in.side.report(600_000))
	x.set("site.connection_limit", "700")
	for range 3 {
		in.tickAll(sites, loops)
	}
	if got := limitsText(x.report(600_000)); got == limitsText(xBefore) {
		t.Errorf("the real site's limits did not follow its new connection limit: %q", got)
	}
	if got := limitsText(in.side.report(600_000)); got != sideBefore {
		t.Errorf("the simulated side's limits changed with the real site's: %q, were %q", got, sideBefore)
	}
}

// A server moves in while its GPUs enforce a lowered limit and have no
// wanted limit. The test shows what the site's loop does with them in
// Set limits when the site has room for more.
func TestAServerThatMovesInWithLoweredLimits(t *testing.T) {
	in := newInstall(t, _t0)
	// The server is the simulated side's first, and its GPUs enforce
	// 200 W there.
	in.side.register("node-a", "GPU-M0", "GPU-M1")
	in.side.report(200_000)
	// Room for more: 2,000 W on the connection, and the server needs
	// 1,400 W at its fullest.
	x := in.realSite("rack", "site.connection_limit", "2000", "agent.limit_mode", "autonomous")
	loop := x.loop(Config{})
	// The simulated side has not heard from the server for longer than
	// inventory.node_stale_after: it registers with the real site.
	in.clock.Advance(6 * time.Second)
	x.servers = map[string][]string{}
	req := &inventoryv1.RegisterNodeRequest{Node: &inventoryv1.NodeInfo{
		Cluster: "c1", Name: "node-a", BasePowerMw: 200_000, LimitMode: inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS,
	}}
	for i, u := range []string{"GPU-M0", "GPU-M1"} {
		req.Gpus = append(req.Gpus, &inventoryv1.GpuInfo{
			Uuid: u, Index: int32(i), Model: "Test GPU 600W",
			MinLimitMw: 150_000, MaxLimitMw: 600_000, DefaultLimitMw: 600_000, SafeLimitMw: 150_000,
		})
	}
	if _, err := x.agent.RegisterNode(context.Background(), req); err != nil {
		t.Fatalf("the server registers with the real site: %v", err)
	}
	x.servers["node-a"] = []string{"GPU-M0", "GPU-M1"}
	if limits := x.report(200_000); len(limits) != 0 {
		t.Fatalf("the server arrives with wanted limits: %q", limitsText(limits))
	}

	var told []string
	for range 4 {
		in.clock.Advance(3 * time.Second)
		x.report(200_000)
		step(t, loop)
		told = append(told, "["+limitsText(x.report(200_000))+"]")
	}
	var why []string
	for _, d := range x.decisions() {
		why = append(why, fmt.Sprintf("%s %d W to %d W (%s)", d.GetGpuUuid(), d.GetOldLimitMw()/1000, d.GetNewLimitMw()/1000, d.GetReason()))
	}
	slices.Sort(why)
	t.Logf("what the agents are told after each of four ticks: %s", strings.Join(told, " "))
	t.Logf("the loop's decisions: %s", strings.Join(why, "; "))
	final := x.report(200_000)
	for _, u := range []string{"GPU-M0", "GPU-M1"} {
		if final[u] != 600_000 {
			t.Errorf("%s is told %d W: with room for more the loop raises a GPU that enforces a lowered limit to its highest, 600 W", u, final[u]/1000)
		}
	}
}
