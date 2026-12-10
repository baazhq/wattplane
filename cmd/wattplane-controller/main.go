// Command wattplane-controller runs the Site Controller's multi-inverter Supply Reader
// and per-GPU Decision Loop against a cluster inventory.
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
	"syscall"
	"time"

	"github.com/baazhq/wattplane/internal/controller"
	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

func main() {
	var (
		addrs         = flag.String("addrs", "localhost:5020", "comma-separated Modbus TCP addresses of SunSpec inverters")
		unit          = flag.Uint("unit", 1, "Modbus unit ID")
		timeout       = flag.Duration("timeout", 3*time.Second, "Modbus request timeout")
		clusterFile   = flag.String("cluster", "", "optional mock cluster inventory YAML file (default: built-in 2-node cluster)")
		listen        = flag.String("listen", ":8080", "HTTP listen address for /healthz and /status")
		pollInterval  = flag.Duration("poll-interval", 2*time.Second, "supply poll and decision loop interval")
		staleAfter    = flag.Duration("stale-after", 15*time.Second, "mark supply stale after this duration without fresh readings")
		marginW       = flag.Float64("margin-w", 0, "safety margin in watts subtracted from available site power")
		minRaiseW     = flag.Float64("min-raise-w", 5, "minimum watt increase before raising a GPU limit")
		raiseCooldown = flag.Duration("raise-cooldown", 2*time.Second, "minimum time between upward GPU limit changes")
	)
	flag.Parse()

	if *unit > 247 {
		log.Fatalf("wattplane-controller: unit ID must be 0-247")
	}

	var readers []site.Reader
	var closers []*reconnectingReader
	for _, raw := range strings.Split(*addrs, ",") {
		addr := strings.TrimSpace(raw)
		if addr == "" {
			continue
		}
		rr := &reconnectingReader{
			addr:    addr,
			unit:    uint8(*unit),
			timeout: *timeout,
		}
		readers = append(readers, rr)
		closers = append(closers, rr)
	}
	defer func() {
		for _, c := range closers {
			_ = c.Close()
		}
	}()

	supplyReader, err := site.NewMultiReader(readers...)
	if err != nil {
		log.Fatalf("wattplane-controller: %v", err)
	}

	var invStore inventory.Store
	if *clusterFile != "" {
		invStore, err = inventory.LoadMockYAML(*clusterFile)
		if err != nil {
			log.Fatalf("wattplane-controller: %v", err)
		}
	} else {
		invStore = inventory.NewDefaultMock()
	}

	srv := controller.New(supplyReader, invStore, controller.Config{
		PollInterval: *pollInterval,
		StaleAfter:   *staleAfter,
		DecisionOptions: decision.Options{
			MarginMW:      int64(math.Round(*marginW * 1000)),
			MinRaiseMW:    int64(math.Round(*minRaiseW * 1000)),
			RaiseCooldown: *raiseCooldown,
		},
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go srv.Run(ctx)

	httpSrv := &http.Server{
		Addr:              *listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("wattplane-controller listening on %s (inverters=%s unit=%d)", *listen, *addrs, *unit)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			fmt.Fprintln(os.Stderr, "wattplane-controller:", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		log.Println("wattplane-controller shutting down")
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}
}

// reconnectingReader wraps sunspec.Dial so the controller recovers automatically
// when an inverter or wattplane-sim restarts and drops the TCP connection.
type reconnectingReader struct {
	addr    string
	unit    uint8
	timeout time.Duration

	mu     sync.Mutex
	client *sunspec.Client
}

func (r *reconnectingReader) Read(ctx context.Context) (site.Reading, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.client == nil {
		c, err := sunspec.Dial(r.addr, r.unit, r.timeout)
		if err != nil {
			return site.Reading{}, err
		}
		r.client = c
	}

	reading, err := sunspec.NewSiteReader(r.client).Read(ctx)
	if err == nil {
		return reading, nil
	}

	_ = r.client.Close()
	r.client = nil

	c, dialErr := sunspec.Dial(r.addr, r.unit, r.timeout)
	if dialErr != nil {
		return site.Reading{}, err
	}
	r.client = c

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
