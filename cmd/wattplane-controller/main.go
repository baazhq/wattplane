// Command wattplane-controller runs the Site Controller's multi-inverter Supply Reader
// and per-GPU Decision Loop. Every tick it records the supply in the inventory
// manager, reads the cluster from it and records its decisions in it.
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

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/controller"
	"github.com/baazhq/wattplane/internal/decision"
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
	var (
		addrs         = flag.String("addrs", "localhost:5020", "comma-separated Modbus TCP addresses of SunSpec inverters")
		unit          = flag.Uint("unit", 1, "Modbus unit ID")
		timeout       = flag.Duration("timeout", 3*time.Second, "Modbus request timeout")
		inventoryAddr = flag.String("inventory", "localhost:9090", "address of the inventory manager's gRPC API")
		listen        = flag.String("listen", ":8080", "HTTP listen address for /healthz and /status")
		pollInterval  = flag.Duration("poll-interval", 2*time.Second, "supply poll and decision loop interval")
		staleAfter    = flag.Duration("stale-after", 15*time.Second, "mark supply stale after this duration without fresh readings")
		marginW       = flag.Float64("margin-w", 0, "safety margin in watts subtracted from available site power")
		minRaiseW     = flag.Float64("min-raise-w", 5, "minimum watt increase before raising a GPU limit")
		raiseCooldown = flag.Duration("raise-cooldown", 2*time.Second, "minimum time between upward GPU limit changes")
	)
	flag.Parse()

	if *unit > 247 {
		return fmt.Errorf("unit ID %d: must be 0-247", *unit)
	}

	for name, d := range map[string]time.Duration{"timeout": *timeout, "poll-interval": *pollInterval, "stale-after": *staleAfter} {
		if d <= 0 {
			return fmt.Errorf("-%s %s: must be positive", name, d)
		}
	}

	// The inverter request timeout in force: the flag, or the stored
	// setting while there is one.
	var inverterTimeout atomic.Int64
	inverterTimeout.Store(int64(*timeout))

	var readers []site.Reader
	var closers []*reconnectingReader
	var inverterAddrs []string
	for _, raw := range strings.Split(*addrs, ",") {
		addr := strings.TrimSpace(raw)
		if addr == "" {
			continue
		}
		rr := &reconnectingReader{
			addr:    addr,
			unit:    uint8(*unit),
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

	// Unencrypted for now; mutual TLS comes before any real site.
	conn, err := grpc.NewClient(*inventoryAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", *inventoryAddr, err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	invStore := inventory.NewClient(inventoryv1.NewControlServiceClient(conn), inverterAddrs)

	srv := controller.New(supplyReader, invStore, controller.Config{
		PollInterval: *pollInterval,
		StaleAfter:   *staleAfter,
		OnInverterTimeout: func(stored time.Duration) {
			if stored <= 0 {
				stored = *timeout
			}
			inverterTimeout.Store(int64(stored))
		},
		DecisionOptions: decision.Options{
			MarginMW:      int64(math.Round(*marginW * 1000)),
			MinRaiseMW:    int64(math.Round(*minRaiseW * 1000)),
			RaiseCooldown: *raiseCooldown,
		},
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		srv.Run(ctx)
	}()

	httpSrv := &http.Server{
		Addr:              *listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	httpErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		log.Printf("wattplane-controller listening on %s (inverters=%s unit=%d inventory=%s)", *listen, *addrs, *unit, *inventoryAddr)
		if err := httpSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			httpErr <- err
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
		log.Println("wattplane-controller shutting down")
	case err := <-httpErr:
		runErr = fmt.Errorf("HTTP server on %s: %w", *listen, err)
	}
	stop()

	shutCtx, cancel := context.WithTimeout(context.Background(), _shutdownTimeout)
	defer cancel()
	runErr = errors.Join(runErr, httpSrv.Shutdown(shutCtx))
	wg.Wait()
	return runErr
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
