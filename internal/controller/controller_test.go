package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/mock"
	"github.com/baazhq/wattplane/internal/site"
)

type fakeSupply struct {
	sup site.Supply
	err error
}

func (f *fakeSupply) ReadAll(context.Context) (site.Supply, error) {
	return f.sup, f.err
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestControllerStaleSupplyFallbackAndRecovery(t *testing.T) {
	now := time.Unix(1000, 0)
	sup := &fakeSupply{err: errors.New("inverter offline")}
	inv := inventory.NewDefaultMock()

	srv := New(sup, inv, Config{
		StaleAfter:      15 * time.Second,
		DecisionOptions: decision.Options{MinRaiseMW: 5_000, RaiseCooldown: 2 * time.Second},
		Logger:          log.New(io.Discard, "", 0),
		Now:             func() time.Time { return now },
	})

	// 1. Inverter offline on first tick -> drops all GPUs to SafeLimitMW (150W on node-a, 300W on node-b).
	if err := srv.Step(context.Background()); err != nil {
		t.Fatalf("Step 1: %v", err)
	}
	snap, _ := inv.Snapshot(context.Background())
	for _, g := range snap.Nodes[0].GPUs {
		if g.EnforcedLimitMW != 150_000 {
			t.Fatalf("stale node-a gpu %s = %d, want 150000", g.UUID, g.EnforcedLimitMW)
		}
	}
	for _, g := range snap.Nodes[1].GPUs {
		if g.EnforcedLimitMW != 300_000 {
			t.Fatalf("stale node-b gpu %s = %d, want 300000", g.UUID, g.EnforcedLimitMW)
		}
	}

	// 2. Inverter comes back with 10 kW after cooldown -> ramps all GPUs back to 600W max.
	sup.err = nil
	sup.sup = site.Supply{AvailableNowMW: 10_000_000}
	now = now.Add(3 * time.Second)
	if err := srv.Step(context.Background()); err != nil {
		t.Fatalf("Step 2: %v", err)
	}
	snap, _ = inv.Snapshot(context.Background())
	for _, n := range snap.Nodes {
		for _, g := range n.GPUs {
			if g.EnforcedLimitMW != 600_000 {
				t.Fatalf("recovered %s/%s = %d, want 600000", n.Name, g.UUID, g.EnforcedLimitMW)
			}
		}
	}

	// 3. Check /healthz and /status endpoints.
	h := srv.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/status = %d, want 200", rec.Code)
	}
	var status map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if status["has_supply"] != true || status["stale"] != false {
		t.Fatalf("unexpected /status: %+v", status)
	}
}

func TestControllerClosedLoopWithTwoMockInverters(t *testing.T) {
	data, err := mock.Load("../../testdata/wattplane-sunspec-mock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	inv1, err := mock.NewServer(data, "midday_surplus", data.HowToServe.UnitID)
	if err != nil {
		t.Fatal(err)
	}
	addr1 := freeAddr(t)
	if err := inv1.Start(addr1); err != nil {
		t.Fatal(err)
	}
	defer inv1.Stop()

	inv2, err := mock.NewServer(data, "at_reserve", data.HowToServe.UnitID)
	if err != nil {
		t.Fatal(err)
	}
	addr2 := freeAddr(t)
	if err := inv2.Start(addr2); err != nil {
		t.Fatal(err)
	}
	defer inv2.Stop()

	c1, err := sunspec.Dial(addr1, data.HowToServe.UnitID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	c2, err := sunspec.Dial(addr2, data.HowToServe.UnitID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	mr, err := site.NewMultiReader(sunspec.NewSiteReader(c1), sunspec.NewSiteReader(c2))
	if err != nil {
		t.Fatal(err)
	}

	invStore := inventory.NewDefaultMock()
	now := time.Unix(2000, 0)
	srv := New(mr, invStore, Config{
		Logger: log.New(io.Discard, "", 0),
		Now:    func() time.Time { return now },
	})

	// inv1 = 10kW + inv2 = 0W -> 10kW total -> all GPUs at 600W max.
	if err := srv.Step(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Switch inv1 to at_reserve -> 0W total -> all GPUs drop to MinLimitMW (150W on node-a, 300W on node-b).
	if err := inv1.SetScenario("at_reserve"); err != nil {
		t.Fatal(err)
	}
	if err := srv.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap, _ := invStore.Snapshot(context.Background())
	for _, g := range snap.Nodes[0].GPUs {
		if g.EnforcedLimitMW != 150_000 {
			t.Fatalf("at_reserve node-a %s = %d, want 150000", g.UUID, g.EnforcedLimitMW)
		}
	}
	for _, g := range snap.Nodes[1].GPUs {
		if g.EnforcedLimitMW != 300_000 {
			t.Fatalf("at_reserve node-b %s = %d, want 300000", g.UUID, g.EnforcedLimitMW)
		}
	}
}
