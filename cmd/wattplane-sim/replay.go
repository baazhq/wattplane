package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/mock"
)

const (
	// _loadEvery is how often the fleet's draw is read from the inventory.
	_loadEvery = time.Second
	// _loadTimeout is how long one read of it may take.
	_loadTimeout = 2 * time.Second
)

// runReplay plays the trace of cfg.Replay until the process is told to
// stop. The load on the simulated site is what the fleet really draws, read
// from the inventory manager.
func runReplay(cfg config, log *slog.Logger) error {
	rc := cfg.Replay
	trace, err := mock.LoadTrace(rc.Trace)
	if err != nil {
		return fmt.Errorf("load trace: %w", err)
	}
	replay, err := mock.NewReplay(mock.ReplayConfig{
		Trace:       trace,
		Speed:       rc.Speed,
		Start:       rc.start,
		Loop:        rc.Loop,
		DayScalePct: rc.DayScalePct,
		Site:        rc.Site,
		Unit:        uint8(cfg.Unit),
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var wg sync.WaitGroup

	// The load is read before the first step, so a replay does not start
	// with a fleet that draws nothing.
	if rc.Inventory != "" {
		conn, err := grpc.NewClient(rc.Inventory, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return fmt.Errorf("inventory manager at %s: %w", rc.Inventory, err)
		}
		defer func() { _ = conn.Close() }()
		follow := &loadFollower{query: inventoryv1.NewQueryServiceClient(conn), replay: replay, log: log}
		follow.read(ctx)
		wg.Add(1)
		go func() {
			defer wg.Done()
			follow.run(ctx)
		}()
	}

	// The first step is made before anything can ask: a replay answers
	// nothing before it.
	replay.Step()
	if err := replay.Start(cfg.Listen); err != nil {
		return fmt.Errorf("start Modbus server on %s: %w", cfg.Listen, err)
	}
	log.Info("replaying", "modbus", cfg.Listen, "unit", cfg.Unit, "trace", rc.Trace, "source", trace.Source,
		"date", trace.Date, "clock", trace.Clock, "start", rc.Start, "speed", rc.Speed, "loop", rc.Loop, "day_scale_pct", rc.DayScalePct)
	wg.Add(1)
	go func() {
		defer wg.Done()
		replay.Run(ctx)
	}()

	httpErr := make(chan error, 1)
	var hs *http.Server
	if cfg.HTTPListen != "" {
		hs = &http.Server{
			Addr:              cfg.HTTPListen,
			Handler:           replay.HTTPHandler(),
			ReadHeaderTimeout: 5 * time.Second,
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				httpErr <- err
			}
		}()
		log.Info("control", "http", cfg.HTTPListen, "routes", "GET /state")
	}

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-httpErr:
		runErr = fmt.Errorf("HTTP control on %s: %w", cfg.HTTPListen, err)
	}
	stop()

	if hs != nil {
		sctx, cancel := context.WithTimeout(context.Background(), _shutdownTimeout)
		defer cancel()
		runErr = errors.Join(runErr, hs.Shutdown(sctx))
	}
	runErr = errors.Join(runErr, replay.Stop())
	wg.Wait()
	log.Info("stopped")
	return runErr
}

// bestHold prints the highest limit, in whole watts, that every GPU of
// cfg.BestHold can be held at through 24 site hours of the replay of
// cfg.Replay. It reads the trace and nothing else: no clock, no network.
func bestHold(cfg config, out io.Writer) error {
	rc := cfg.Replay
	trace, err := mock.LoadTrace(rc.Trace)
	if err != nil {
		return fmt.Errorf("load trace: %w", err)
	}
	limit, err := mock.BestHold(mock.ReplayConfig{
		Trace:       trace,
		Speed:       rc.Speed,
		Start:       rc.start,
		Loop:        rc.Loop,
		DayScalePct: rc.DayScalePct,
		Site:        rc.Site,
		Unit:        uint8(cfg.Unit),
	}, *cfg.BestHold, cfg.BestHoldMarginPct, cfg.BestHoldDays)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%.0f\n", limit)
	return err
}

// loadFollower keeps a replay's load equal to what the fleet draws.
type loadFollower struct {
	query  inventoryv1.QueryServiceClient
	replay *mock.Replay
	log    *slog.Logger
	// failing is true after a read that failed, so a failure is logged
	// once, not every second.
	failing bool
}

// run reads the load once a second until ctx is done.
func (f *loadFollower) run(ctx context.Context) {
	t := time.NewTicker(_loadEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.read(ctx)
		}
	}
}

// read sets the replay's load from the inventory. A read that fails leaves
// the load as it was.
func (f *loadFollower) read(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, _loadTimeout)
	defer cancel()
	resp, err := f.query.ListNodes(ctx, &inventoryv1.ListNodesRequest{})
	if err != nil {
		if !f.failing && ctx.Err() == nil {
			f.log.Warn("cannot read the load from the inventory manager; keeping the last one", "err", err)
		}
		f.failing = true
		return
	}
	if f.failing {
		f.log.Info("reading the load from the inventory manager again")
		f.failing = false
	}
	f.replay.SetLoad(fleetWatts(resp.GetNodes()))
}

// fleetWatts is what the fleet draws: the base power and the GPU draw of
// every live node.
func fleetWatts(nodes []*inventoryv1.Node) float64 {
	var mw int64
	for _, n := range nodes {
		if n.GetStatus() != inventoryv1.NodeStatus_NODE_STATUS_LIVE {
			continue
		}
		mw += n.GetInfo().GetBasePowerMw()
		for _, g := range n.GetGpus() {
			mw += g.GetSample().GetPowerDrawMw()
		}
	}
	return float64(mw) / 1000
}
