// Command wattplane-sim is a mock hybrid inverter. It serves the SunSpec
// registers of one scenario from the data file over Modbus TCP.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/baazhq/wattplane/internal/mock"
)

func main() {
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
		log.Error("unit ID must be 0-247", "unit", *unit)
		os.Exit(2)
	}
	data, err := mock.Load(*dataPath)
	if err != nil {
		log.Error("loading data file", "err", err)
		os.Exit(1)
	}
	srv, err := mock.NewServer(data, *scenario, uint8(*unit))
	if err != nil {
		ids := make([]string, len(data.Scenarios))
		for i, s := range data.Scenarios {
			ids[i] = s.ID
		}
		log.Error(err.Error(), "scenarios", strings.Join(ids, ","))
		os.Exit(2)
	}
	if err := srv.Start(*addr); err != nil {
		log.Error("starting Modbus server", "addr", *addr, "err", err)
		os.Exit(1)
	}
	defer srv.Stop()
	sc := srv.Current()
	log.Info("serving", "modbus", *addr, "unit", *unit, "scenario", sc.ID, "note", sc.Note)

	if *cycle > 0 {
		go srv.Cycle(*cycle, func(sc *mock.Scenario) {
			log.Info("scenario", "id", sc.ID, "note", sc.Note)
		})
	}

	var hs *http.Server
	if *httpAddr != "" {
		hs = &http.Server{Addr: *httpAddr, Handler: logSwitches(log, srv), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("HTTP control", "err", err)
				os.Exit(1)
			}
		}()
		log.Info("control", "http", *httpAddr, "routes", "GET /scenario, GET /scenarios, POST /scenario/{id}")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	if hs != nil {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}
	log.Info("stopped")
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
