// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command wattplane-controller runs the Site Controller's multi-inverter Supply Reader
// and per-GPU Decision Loop. Every tick it records the supply in the inventory
// manager, reads the cluster from it and records its decisions in it.
//
// It runs one such loop for the simulated side and one for each real site,
// in one process. A real site's loop starts within ten seconds of the site
// being made and stops when the site is deleted, with no restart.
//
// The timing and margin flags are what the controller starts with. A value
// stored in the inventory manager's settings takes its place, with no restart.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // the time zone database, for site.time_zone: the image has none

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/controller"
	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/driver/evcc"
	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

const _shutdownTimeout = 5 * time.Second

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "wattplane-controller:", err)
		os.Exit(1)
	}
}

func run() (err error) {
	cfg, err := loadConfig(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}

	// The inverter request timeout in force: the flag, or the stored
	// setting while there is one.
	var inverterTimeout atomic.Int64
	inverterTimeout.Store(int64(cfg.Inverters.Timeout))

	var readers []site.Reader
	var closers []*reconnectingReader
	var inverterAddrs []string
	for _, addr := range cfg.Inverters.Addresses {
		rr := &reconnectingReader{
			addr:    addr,
			unit:    uint8(cfg.Inverters.Unit),
			timeout: &inverterTimeout,
		}
		readers = append(readers, rr)
		closers = append(closers, rr)
		inverterAddrs = append(inverterAddrs, addr)
	}
	defer func() {
		for _, c := range closers {
			err = errors.Join(err, c.Close())
		}
	}()

	supplyReader, err := site.NewMultiReader(readers...)
	if err != nil {
		return err
	}

	// Unencrypted: docs/install.md says so under "What it does not do".
	conn, err := grpc.NewClient(cfg.Inventory, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", cfg.Inventory, err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	invStore := inventory.NewClient(inventoryv1.NewControlServiceClient(conn), inverterAddrs)

	// What every loop starts with. A value stored in a site's settings
	// takes its place for that site's loop.
	loopConfig := func() controller.Config {
		return controller.Config{
			PollInterval:      cfg.PollInterval,
			StaleAfter:        cfg.SupplyStaleAfter,
			SiteZone:          cfg.Site.location,
			ReserveMarginPct:  cfg.ReserveMarginPct,
			NightAllowancePct: cfg.NightAllowancePct,
			IdleRelease:       cfg.IdleRelease,
			IdleBelowPct:      cfg.IdleBelowPct,
			IdleAfter:         cfg.IdleAfter,

			OutsideBudgetRequired: cfg.OutsideBudgetRequired,
			DecisionOptions: decision.Options{
				MarginMW:      int64(math.Round(cfg.MarginWatts * 1000)),
				MinRaiseMW:    int64(math.Round(cfg.MinRaiseWatts * 1000)),
				RaiseCooldown: cfg.RaiseCooldown,
			},
		}
	}

	// The loop of the simulated side reads the devices of the config
	// file, and asks the config file's evcc for what New site shows.
	sideConfig := loopConfig()
	sideConfig.Evcc = &evcc.Client{URL: cfg.Evcc.URL, Timeout: cfg.Evcc.Timeout}
	sideConfig.InverterTimeout = cfg.Inverters.Timeout
	sideConfig.OnInverterTimeout = func(stored time.Duration) {
		if stored <= 0 {
			stored = cfg.Inverters.Timeout
		}
		inverterTimeout.Store(int64(stored))
	}
	side := controller.New(supplyReader, invStore, sideConfig)

	// The loop of a real site reads none of those devices. Its evcc is
	// the address stored with the site, asked with the config file's
	// timeout.
	srv := controller.NewSupervisor(side, invStore, func(siteID int64) *controller.Server {
		siteConfig := loopConfig()
		siteConfig.Evcc = &evcc.Client{Timeout: cfg.Evcc.Timeout}
		siteConfig.Logger = log.New(log.Writer(), fmt.Sprintf("site %d: ", siteID), log.Flags()|log.Lmsgprefix)
		return controller.New(noDevices{}, invStore.ForSite(siteID), siteConfig)
	}, 0, nil)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		srv.Run(ctx)
	}()

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	httpErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		log.Printf("wattplane-controller listening on %s (inverters=%s unit=%d inventory=%s site time zone=%s)", cfg.Listen, strings.Join(cfg.Inverters.Addresses, ","), cfg.Inverters.Unit, cfg.Inventory, cfg.Site.location)
		if err := httpSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			httpErr <- err
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
		log.Println("wattplane-controller shutting down")
	case err := <-httpErr:
		runErr = fmt.Errorf("HTTP server on %s: %w", cfg.Listen, err)
	}
	stop()

	shutCtx, cancel := context.WithTimeout(context.Background(), _shutdownTimeout)
	defer cancel()
	runErr = errors.Join(runErr, httpSrv.Shutdown(shutCtx))
	wg.Wait()
	return runErr
}

// noDevices is the supply reader of a real site's loop: a real site reads
// none of the devices of the config file.
type noDevices struct{}

func (noDevices) ReadAll(context.Context) (site.Supply, error) {
	return site.Supply{}, fmt.Errorf("%s: the site is not a real site with a known type, and the loop of a real site reads no device of the config file", controller.ErrWordSiteTypeUnknown)
}

// reconnectingReader wraps sunspec.Dial so the controller recovers automatically
// when an inverter or wattplane-sim restarts and drops the TCP connection.
type reconnectingReader struct {
	addr string
	unit uint8
	// timeout is the request timeout in nanoseconds. It can change while
	// the controller runs; a change takes effect on the next read.
	timeout *atomic.Int64

	mu     sync.Mutex
	client *sunspec.Client
	// dialed is the timeout the client was connected with.
	dialed time.Duration
}

func (r *reconnectingReader) dial() error {
	timeout := time.Duration(r.timeout.Load())
	c, err := sunspec.Dial(r.addr, r.unit, timeout)
	if err != nil {
		return err
	}
	r.client, r.dialed = c, timeout
	return nil
}

func (r *reconnectingReader) Read(ctx context.Context) (site.Reading, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.client != nil && r.dialed != time.Duration(r.timeout.Load()) {
		_ = r.client.Close()
		r.client = nil
	}
	if r.client == nil {
		if err := r.dial(); err != nil {
			return site.Reading{}, err
		}
	}

	reading, err := sunspec.NewSiteReader(r.client).Read(ctx)
	if err == nil {
		return reading, nil
	}

	_ = r.client.Close()
	r.client = nil

	if dialErr := r.dial(); dialErr != nil {
		return site.Reading{}, err
	}

	reading, retryErr := sunspec.NewSiteReader(r.client).Read(ctx)
	if retryErr != nil {
		_ = r.client.Close()
		r.client = nil
		return site.Reading{}, retryErr
	}
	return reading, nil
}

func (r *reconnectingReader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client == nil {
		return nil
	}
	err := r.client.Close()
	r.client = nil
	return err
}
