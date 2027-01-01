// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/inventorymanager"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres/postgrestest"
	"github.com/baazhq/wattplane/internal/mock"
	"github.com/baazhq/wattplane/internal/report"
	"github.com/baazhq/wattplane/internal/site"
)

// The apartment garage's busiest recorded day, played in full on a
// connection of 5 kW with the garage's peak at 3.5 kW, as the console's
// seeded site has them. The fleet is the kind cluster's: two servers of
// 250 W with four GPUs of 100 W to 350 W each, at full use. The clocks are
// kind's too: the simulator steps every 250 ms at speed 144, the
// controller reads every 2 s, the agents report every 2 s, a second after
// it, and the simulator knows the fleet's draw as the inventory holds it.
// Each time the other load steps up past what the GPUs leave, the site is
// over its limit until the agents have the new limits: every such stretch
// must be back under within 10 s of the wall clock.
func TestGarageBusiestDayIsBackUnderItsLimitWithinTenSeconds(t *testing.T) {
	const path = "../../testdata/traces/load-apartment-garage-2019-10-08-busiest-day.csv"
	db := postgrestest.Open(t)
	clk := &clock{now: _t0}
	gs := grpc.NewServer()
	inventorymanager.New(db, inventorymanager.Config{Now: clk.Now}).Register(gs)
	lis := bufconn.Listen(1 << 20)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///inventory",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	s := &testSite{
		real:     new(atomic.Int64),
		clock:    clk,
		store:    inventory.NewClient(inventoryv1.NewControlServiceClient(conn), []string{"meter:502"}),
		agent:    inventoryv1.NewAgentServiceClient(conn),
		query:    inventoryv1.NewQueryServiceClient(conn),
		settings: inventoryv1.NewSettingsServiceClient(conn),
	}
	ctx := context.Background()
	nodes := []string{"n1", "n2"}
	limit := map[string]int64{}
	uuids := map[string][]string{}
	for _, n := range nodes {
		req := &inventoryv1.RegisterNodeRequest{Node: &inventoryv1.NodeInfo{Cluster: "c1", Name: n, BasePowerMw: 250_000, LimitMode: inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS}}
		for i := 0; i < 4; i++ {
			u := fmt.Sprintf("GPU-%s-%d", n, i)
			uuids[n] = append(uuids[n], u)
			limit[u] = 350_000
			req.Gpus = append(req.Gpus, &inventoryv1.GpuInfo{Uuid: u, Index: int32(i), Model: "Test GPU 350W", MinLimitMw: 100_000, MaxLimitMw: 350_000, DefaultLimitMw: 350_000, SafeLimitMw: 100_000})
		}
		if _, err := s.agent.RegisterNode(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	// reported is what the inventory holds of the fleet's draw.
	reported := 0.0
	agentReport := func() {
		var total int64 = 500_000
		for _, n := range nodes {
			req := &inventoryv1.ReportSamplesRequest{Cluster: "c1", NodeName: n}
			for i, u := range uuids[n] {
				cls := inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE
				if i%2 == 0 {
					cls = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM
				}
				req.Samples = append(req.Samples, &inventoryv1.GpuSample{Uuid: u, PowerDrawMw: limit[u], EnforcedLimitMw: limit[u], WorkloadClass: cls})
				total += limit[u]
			}
			resp, err := s.agent.ReportSamples(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range resp.GetLimits() {
				limit[l.GetUuid()] = l.GetLimitMw()
			}
		}
		reported = float64(total) / 1000
	}
	agentReport()
	s.set(t, "controller.raise_cooldown", "2s", "site.kind", "grid", "site.connection_limit", "5000")

	trace, err := mock.LoadTrace(path)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := mock.NewReplay(mock.ReplayConfig{Kind: mock.KindGrid, Trace: trace, Speed: 144, Start: 0, Loop: true,
		Grid: mock.Grid{ConnectionLimitW: 5000, OtherLoadPeakW: 3500}, Unit: 1})
	if err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	if err := replay.Start(addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replay.Stop() })
	c, err := sunspec.Dial(addr, 1, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mr, err := site.NewMultiReader(sunspec.NewSiteReader(c))
	if err != nil {
		t.Fatal(err)
	}
	srv := s.controller(mr, Config{})
	from := clk.Now()
	// 24 h at speed 144 is 600 s of wall clock: 2,400 steps of 250 ms. The
	// controller ticks every 2 s, the agents report every 2 s, one second
	// after it.
	for i := 0; i < 2400; i++ {
		clk.Advance(250 * time.Millisecond)
		replay.SetLoad(reported)
		replay.Step()
		if i%8 == 0 {
			step(t, srv)
		}
		if i%8 == 4 {
			agentReport()
		}
	}
	run, err := report.Fetch(ctx, s.query, from, clk.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	sum := report.Summarize(run)
	g := sum.Grid
	if g == nil || g.Readings < 290 {
		t.Fatalf("the day has no full set of meter readings: %+v", g)
	}
	if len(g.Spells) == 0 {
		t.Errorf("no stretch over the limit: the day does not test the limit")
	}
	for _, o := range g.Spells {
		t.Logf("over the limit at %s of the site's day for %s, by up to %d W, as the other load went from %d W to %d W",
			o.Start.Format("15:04"), o.Wall(), o.PeakOverMW/1000, o.OtherBeforeMW/1000, o.OtherMW/1000)
		if o.Wall() > 10*time.Second {
			t.Errorf("over the limit for %s from %s of the site's day, want 10 s at most", o.Wall(), o.Start.Format("15:04"))
		}
	}
	// The GPUs are not simply held low all day.
	if g.ComputeKWh < 60 {
		t.Errorf("compute used %.1f kWh over the day, want 60 kWh or more", g.ComputeKWh)
	}
}
