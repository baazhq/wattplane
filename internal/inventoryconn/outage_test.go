// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventoryconn_test

import (
	"context"
	"io"
	"log"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/controller"
	"github.com/baazhq/wattplane/internal/gpu"
	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/inventoryconn"
	"github.com/baazhq/wattplane/internal/inventorymanager"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres/postgrestest"
	"github.com/baazhq/wattplane/internal/kube"
	"github.com/baazhq/wattplane/internal/nodeagent"
	"github.com/baazhq/wattplane/internal/site"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

const (
	_agentToken = "the-agents-token"
	// _outage is how long the inventory manager is away. gRPC's default
	// wait between tries is over 34 s by then, whatever its jitter: a
	// part that connects with the defaults cannot be back in _backWithin
	// when the inventory manager returns just after a try.
	_outage = 2 * time.Minute
	// _backWithin is how soon after the inventory manager's return a part
	// has to be back.
	_backWithin = 10 * time.Second
)

// way is the way from one part to the inventory manager: a listener the
// part connects to. While the inventory manager is away, a connection is
// taken and closed at once, as a host does that has nothing listening.
type way struct {
	t      *testing.T
	lis    net.Listener
	target string

	mu    sync.Mutex
	away  bool
	tries int
	tried chan struct{}
	open  map[net.Conn]struct{}
}

func newWay(t *testing.T, target string) *way {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	w := &way{t: t, lis: lis, target: target, tried: make(chan struct{}, 1), open: map[net.Conn]struct{}{}}
	go w.serve()
	t.Cleanup(func() {
		_ = lis.Close()
		w.goAway()
	})
	return w
}

func (w *way) addr() string { return w.lis.Addr().String() }

func (w *way) serve() {
	for {
		conn, err := w.lis.Accept()
		if err != nil {
			return
		}
		w.mu.Lock()
		if w.away {
			w.tries++
			w.mu.Unlock()
			_ = conn.Close()
			select {
			case w.tried <- struct{}{}:
			default:
			}
			continue
		}
		w.open[conn] = struct{}{}
		w.mu.Unlock()
		go w.pipe(conn)
	}
}

func (w *way) pipe(conn net.Conn) {
	defer w.drop(conn)
	up, err := net.Dial("tcp", w.target)
	if err != nil {
		return
	}
	w.mu.Lock()
	w.open[up] = struct{}{}
	w.mu.Unlock()
	defer w.drop(up)
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, conn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, up); done <- struct{}{} }()
	<-done
}

func (w *way) drop(conn net.Conn) {
	_ = conn.Close()
	w.mu.Lock()
	delete(w.open, conn)
	w.mu.Unlock()
}

// goAway takes the inventory manager away: every connection is cut and no
// new one is taken.
func (w *way) goAway() {
	w.mu.Lock()
	w.away = true
	for conn := range w.open {
		_ = conn.Close()
	}
	w.mu.Unlock()
}

// returnAfterATry waits for the part's next try, lets it fail, and brings
// the inventory manager back right after it: the worst moment for a part
// that waits long between tries. It returns the moment of the return.
func (w *way) returnAfterATry() time.Time {
	select {
	case <-w.tried:
	default:
	}
	<-w.tried
	w.mu.Lock()
	defer w.mu.Unlock()
	w.away = false
	return time.Now()
}

func (w *way) triesSoFar() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tries
}

type fixedSupply struct{}

func (fixedSupply) ReadAll(context.Context) (site.Supply, error) {
	return site.Supply{AvailableNowMW: 3_000_000}, nil
}

type oneNode struct{}

func (oneNode) Node(context.Context, string) (kube.Node, error) {
	return kube.Node{Labels: map[string]string{}, KernelVersion: "6.8"}, nil
}

type oneGPU struct{}

func (oneGPU) Discover(context.Context) ([]gpu.Info, error) {
	return []gpu.Info{{
		UUID: "GPU-OUTAGE-0", Model: "Test GPU 600W",
		MinLimitMW: 150_000, MaxLimitMW: 600_000, DefaultLimitMW: 600_000, SafeLimitMW: 150_000,
	}}, nil
}

func (oneGPU) Sample(context.Context) ([]gpu.Sample, error) {
	return []gpu.Sample{{UUID: "GPU-OUTAGE-0", PowerDrawMW: 400_000, EnforcedLimitMW: 600_000}}, nil
}

// The inventory manager is away for two minutes. A site controller and a
// node agent, each connected as the programs connect, are back within ten
// seconds of its return: the controller stores a reading again and the
// agent's server is seen again.
func TestAControllerAndAnAgentAreBackSoonAfterALongOutage(t *testing.T) {
	if testing.Short() {
		t.Skip("the outage of this test lasts two minutes")
	}
	db := postgrestest.Open(t)
	inv := inventorymanager.New(db, inventorymanager.Config{AgentToken: _agentToken})
	srv := grpc.NewServer(grpc.UnaryInterceptor(inv.Interceptor()))
	inv.Register(srv)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	// The test's own look at the inventory manager never goes away.
	direct, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = direct.Close() })
	query := inventoryv1.NewQueryServiceClient(direct)

	ctx, cancel := context.WithCancel(context.Background())
	var parts sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		parts.Wait()
	})

	// The site controller: the loop of the simulated side.
	toController := newWay(t, lis.Addr().String())
	controllerConn, err := inventoryconn.Dial(toController.addr())
	if err != nil {
		t.Fatalf("dial for the controller: %v", err)
	}
	t.Cleanup(func() { _ = controllerConn.Close() })
	quiet := func(string, ...any) {}
	loop := controller.New(fixedSupply{}, inventory.NewClient(inventoryv1.NewControlServiceClient(controllerConn), nil), controller.Config{
		PollInterval: time.Second, Logger: log.New(io.Discard, "", 0),
	})
	parts.Add(1)
	go func() {
		defer parts.Done()
		loop.Run(ctx)
	}()

	// The node agent of one GPU server.
	toAgent := newWay(t, lis.Addr().String())
	agentConn, err := inventoryconn.Dial(toAgent.addr(), grpc.WithPerRPCCredentials(sitetoken.Credentials(_agentToken)))
	if err != nil {
		t.Fatalf("dial for the agent: %v", err)
	}
	t.Cleanup(func() { _ = agentConn.Close() })
	agent, err := nodeagent.New(inventoryv1.NewAgentServiceClient(agentConn), oneNode{}, oneGPU{}, nodeagent.Config{
		Cluster: "c1", NodeName: "node-a", BasePowerMW: 200_000, Logf: quiet,
	})
	if err != nil {
		t.Fatalf("the agent: %v", err)
	}
	parts.Add(1)
	go func() {
		defer parts.Done()
		_ = agent.Run(ctx)
	}()

	// When each part last got through to the inventory manager.
	lastReading := func() time.Time {
		resp, err := query.ListSupplyReadings(ctx, &inventoryv1.ListSupplyReadingsRequest{PageSize: 1000})
		if err != nil {
			t.Fatalf("list readings: %v", err)
		}
		var last time.Time
		for _, r := range resp.GetReadings() {
			if at := r.GetReadAt().AsTime(); at.After(last) {
				last = at
			}
		}
		return last
	}
	lastSeen := func() time.Time {
		resp, err := query.ListNodes(ctx, &inventoryv1.ListNodesRequest{})
		if err != nil {
			t.Fatalf("list nodes: %v", err)
		}
		var last time.Time
		for _, n := range resp.GetNodes() {
			if at := n.GetLastSeenAt().AsTime(); at.After(last) {
				last = at
			}
		}
		return last
	}
	waitUntil := func(what string, limit time.Duration, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(limit)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("%s", what)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	started := time.Now()
	waitUntil("the controller stores no reading and the agent's server is not seen before the outage", 20*time.Second, func() bool {
		return lastReading().After(started) && lastSeen().After(started)
	})

	toController.goAway()
	toAgent.goAway()
	away := time.Now()
	time.Sleep(_outage)
	if r, s := lastReading(), lastSeen(); r.After(away.Add(5*time.Second)) || s.After(away.Add(5*time.Second)) {
		t.Fatalf("during the outage a reading was stored at %s or the server seen at %s", r, s)
	}

	var back sync.WaitGroup
	check := func(name string, w *way, last func() time.Time) {
		defer back.Done()
		returned := w.returnAfterATry()
		deadline := returned.Add(_backWithin)
		for !last().After(returned) {
			if time.Now().After(deadline) {
				t.Errorf("%s: not back %s after the inventory manager returned from an outage of %s; it had tried %d times",
					name, _backWithin, returned.Sub(away).Round(time.Second), w.triesSoFar())
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Logf("%s: back %s after the inventory manager returned from an outage of %s, in which it tried %d times",
			name, time.Since(returned).Round(100*time.Millisecond), returned.Sub(away).Round(time.Second), w.triesSoFar())
	}
	back.Add(2)
	go check("the site controller", toController, lastReading)
	go check("the node agent", toAgent, lastSeen)
	back.Wait()
}

// No wait between two tries is longer than five seconds, the jitter
// counted in.
func TestNoWaitBetweenTriesIsOverFiveSeconds(t *testing.T) {
	p := inventoryconn.ConnectParams()
	longest := time.Duration(float64(p.Backoff.MaxDelay) * (1 + p.Backoff.Jitter))
	if longest > 5*time.Second || longest > inventoryconn.MaxRedialWait+time.Millisecond {
		t.Errorf("the longest wait between tries is %s, want at most %s", longest, inventoryconn.MaxRedialWait)
	}
	if p.Backoff.BaseDelay <= 0 || p.Backoff.BaseDelay > p.Backoff.MaxDelay {
		t.Errorf("the first wait is %s and the longest %s", p.Backoff.BaseDelay, p.Backoff.MaxDelay)
	}
}
