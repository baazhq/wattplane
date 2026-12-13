// Command wattplane-sim is a mock hybrid inverter. It serves the SunSpec
// registers of one scenario from the data file over Modbus TCP. With a
// replay block in its config file it plays one day of a solar trace forward
// in place of the scenarios: see replay.go. With -best-hold it prints the
// highest limit the replayed site can hold every GPU at, and exits.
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

	"github.com/baazhq/wattplane/internal/mock"
)

const _shutdownTimeout = 2 * time.Second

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
	if cfg.Replay != nil {
		return runReplay(cfg, log)
	}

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
	if err := srv.Start(cfg.Listen); err != nil {
		return fmt.Errorf("start Modbus server on %s: %w", cfg.Listen, err)
	}
	sc := srv.Current()
	log.Info("serving", "modbus", cfg.Listen, "unit", cfg.Unit, "scenario", sc.ID, "note", sc.Note)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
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
			Handler:           logSwitches(log, srv),
			ReadHeaderTimeout: 5 * time.Second,
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				httpErr <- err
			}
		}()
		log.Info("control", "http", cfg.HTTPListen, "routes", "GET /scenario, GET /scenarios, POST /scenario/{id}")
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
	runErr = errors.Join(runErr, srv.Stop())
	wg.Wait()
	log.Info("stopped")
	return runErr
}

func logSwitches(log *slog.Logger, srv *mock.Server) http.Handler {
	h := srv.HTTPHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		before := srv.Current().ID
		h.ServeHTTP(w, r)
		if after := srv.Current(); after.ID != before {
			log.Info("scenario", "id", after.ID, "note", after.Note, "by", "http")
		}
	})
}
