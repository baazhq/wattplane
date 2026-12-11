// Command wattplane-sim is a mock hybrid inverter. It serves the SunSpec
// registers of one scenario from the data file over Modbus TCP.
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
	var (
		dataPath = flag.String("data", "testdata/wattplane-sunspec-mock.yaml", "mock data file")
		scenario = flag.String("scenario", "night_discharge", "scenario to serve first")
		addr     = flag.String("addr", ":5020", "Modbus TCP listen address")
		unit     = flag.Uint("unit", 1, "Modbus unit ID to answer")
		cycle    = flag.Duration("cycle", 0, "step through the scenarios in order at this interval (0: stay on one)")
		httpAddr = flag.String("http", ":8020", "HTTP control listen address (empty: off)")
	)
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	if *unit > 247 {
		return fmt.Errorf("unit ID %d: must be 0-247", *unit)
	}
	data, err := mock.Load(*dataPath)
	if err != nil {
		return fmt.Errorf("load data file: %w", err)
	}
	srv, err := mock.NewServer(data, *scenario, uint8(*unit))
	if err != nil {
		ids := make([]string, len(data.Scenarios))
		for i, s := range data.Scenarios {
			ids[i] = s.ID
		}
		return fmt.Errorf("%w (scenarios: %s)", err, strings.Join(ids, ", "))
	}
	if err := srv.Start(*addr); err != nil {
		return fmt.Errorf("start Modbus server on %s: %w", *addr, err)
	}
	sc := srv.Current()
	log.Info("serving", "modbus", *addr, "unit", *unit, "scenario", sc.ID, "note", sc.Note)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	if *cycle > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv.Cycle(ctx, *cycle, func(sc *mock.Scenario) {
				log.Info("scenario", "id", sc.ID, "note", sc.Note)
			})
		}()
	}

	httpErr := make(chan error, 1)
	var hs *http.Server
	if *httpAddr != "" {
		hs = &http.Server{
			Addr:              *httpAddr,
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
		log.Info("control", "http", *httpAddr, "routes", "GET /scenario, GET /scenarios, POST /scenario/{id}")
	}

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-httpErr:
		runErr = fmt.Errorf("HTTP control on %s: %w", *httpAddr, err)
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
