// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command wattplane-sim is a mock hybrid inverter. It serves the SunSpec
// registers of one scenario from the data file over Modbus TCP, or plays
// one day of a solar trace forward in place of the scenarios: from its
// start with a trace in the replay block of its config file, or when it is
// told to with POST /replay. With -best-hold it prints the highest limit
// the replayed site can hold every GPU at, and exits.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/mock"
)

const (
	_shutdownTimeout = 2 * time.Second
	// _restScenario is the scenario served again when a replay is stopped
	// over HTTP: strong sun, more than the fleet can use.
	_restScenario = "midday_surplus"
	_routes       = "GET /scenario, GET /scenarios, POST /scenario/{id}, GET /state, GET /traces, GET /traces/{name}/series, GET /site, POST /replay, POST /replay/stop, POST /hold"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "wattplane-sim:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if cfg.BestHold != nil {
		return bestHold(cfg, os.Stdout)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	data, err := mock.Load(cfg.Data)
	if err != nil {
		return fmt.Errorf("load data file: %w", err)
	}
	srv, err := mock.NewServer(data, cfg.Scenario, uint8(cfg.Unit))
	if err != nil {
		ids := make([]string, len(data.Scenarios))
		for i, s := range data.Scenarios {
			ids[i] = s.ID
		}
		return fmt.Errorf("%w (scenarios: %s)", err, strings.Join(ids, ", "))
	}
	simCfg := mock.SimConfig{
		Scenarios:    srv,
		RestScenario: _restScenario,
		TraceDir:     cfg.TraceDir,
		Unit:         uint8(cfg.Unit),
		Logf:         func(format string, args ...any) { log.Info(fmt.Sprintf(format, args...)) },
	}
	rc := cfg.Replay
	if rc != nil {
		simCfg.Site, simCfg.Speed, simCfg.Start = &rc.Site, rc.Speed, rc.start
	}
	sim, err := mock.NewSim(simCfg)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var wg sync.WaitGroup

	// The load of a replay is what the fleet really draws. It is read
	// before a replay's first step, so a replay does not start with a
	// fleet that draws nothing.
	if rc != nil && rc.Inventory != "" {
		conn, err := grpc.NewClient(rc.Inventory, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return fmt.Errorf("inventory manager at %s: %w", rc.Inventory, err)
		}
		defer func() { _ = conn.Close() }()
		follow := &loadFollower{query: inventoryv1.NewQueryServiceClient(conn), sim: sim, log: log}
		follow.read(ctx)
		wg.Add(1)
		go func() {
			defer wg.Done()
			follow.run(ctx)
		}()
	}

	// A replay named in the config file starts before anything can ask.
	if rc != nil && rc.Trace != "" {
		replayCfg, err := replayOf(cfg)
		if err != nil {
			return err
		}
		if err := sim.StartReplay(replayCfg); err != nil {
			return err
		}
	}
	if err := sim.Start(cfg.Listen); err != nil {
		return fmt.Errorf("start Modbus server on %s: %w", cfg.Listen, err)
	}
	if sim.Replay() == nil {
		sc := srv.Current()
		log.Info("serving", "modbus", cfg.Listen, "unit", cfg.Unit, "scenario", sc.ID, "note", sc.Note)
	} else {
		log.Info("replaying", "modbus", cfg.Listen, "unit", cfg.Unit, "trace", rc.Trace, "start", rc.Start,
			"speed", rc.Speed, "loop", rc.Loop, "day_scale_pct", rc.DayScalePct)
	}

	if cfg.Cycle > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv.Cycle(ctx, cfg.Cycle, func(sc *mock.Scenario) {
				log.Info("scenario", "id", sc.ID, "note", sc.Note)
			})
		}()
	}

	httpErr := make(chan error, 1)
	var hs *http.Server
	if cfg.HTTPListen != "" {
		hs = &http.Server{
			Addr:              cfg.HTTPListen,
			Handler:           logSwitches(log, srv, sim.HTTPHandler()),
			ReadHeaderTimeout: 5 * time.Second,
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				httpErr <- err
			}
		}()
		log.Info("control", "http", cfg.HTTPListen, "routes", _routes)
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
	runErr = errors.Join(runErr, sim.Stop())
	wg.Wait()
	log.Info("stopped")
	return runErr
}

// logSwitches logs a scenario that a request changed.
func logSwitches(log *slog.Logger, srv *mock.Server, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		before := srv.Current().ID
		h.ServeHTTP(w, r)
		if after := srv.Current(); after.ID != before {
			log.Info("scenario", "id", after.ID, "note", after.Note, "by", "http")
		}
	})
}
