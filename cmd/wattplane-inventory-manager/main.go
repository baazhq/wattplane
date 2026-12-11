// Command wattplane-inventory-manager runs the inventory manager: the gRPC service
// that node agents, the site controller and query tools call, and the only
// program that connects to the inventory database.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/baazhq/wattplane/internal/inventorymanager"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
)

const (
	_databaseURLEnv  = "WATTPLANE_DATABASE_URL"
	_startTimeout    = 30 * time.Second
	_shutdownTimeout = 5 * time.Second
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "wattplane-inventory-manager:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		listen         = flag.String("listen", ":9090", "gRPC listen address")
		databaseURL    = flag.String("database-url", "", "Postgres connection URL (default: $"+_databaseURLEnv+")")
		migrate        = flag.Bool("migrate", true, "apply pending schema migrations at start")
		reportInterval = flag.Duration("report-interval", inventorymanager.DefaultReportInterval, "how often agents are told to report samples; the default of the agent.report_interval setting")
		staleAfter     = flag.Duration("stale-after", inventorymanager.DefaultStaleAfter, "mark a node stale after this long without a report; the default of the inventory.node_stale_after setting")
		limitsValidFor = flag.Duration("limits-valid-for", inventorymanager.DefaultLimitsValidFor, "how long limits stay valid after the controller's last supply reading; the default of the inventory.limits_valid_for setting")
	)
	flag.Parse()

	url := *databaseURL
	if url == "" {
		url = os.Getenv(_databaseURLEnv)
	}
	if url == "" {
		return errors.New("no database: set -database-url or $" + _databaseURLEnv)
	}
	for name, d := range map[string]time.Duration{
		"report-interval":  *reportInterval,
		"stale-after":      *staleAfter,
		"limits-valid-for": *limitsValidFor,
	} {
		if d <= 0 {
			return fmt.Errorf("-%s %s: must be positive", name, d)
		}
	}

	cfg := inventorymanager.Config{
		ReportInterval: *reportInterval,
		StaleAfter:     *staleAfter,
		LimitsValidFor: *limitsValidFor,
	}
	if err := cfg.Check(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startCtx, cancelStart := context.WithTimeout(ctx, _startTimeout)
	defer cancelStart()

	store, err := postgres.Open(startCtx, url)
	if err != nil {
		return err
	}
	defer store.Close()

	if *migrate {
		if err := store.Migrate(startCtx); err != nil {
			return fmt.Errorf("migrate database: %w", err)
		}
	}

	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *listen, err)
	}

	srv := grpc.NewServer()
	inventorymanager.New(store, cfg).Register(srv)
	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(lis) }()
	log.Printf("inventory manager listening on %s", lis.Addr())

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	log.Print("shutting down")
	healthSrv.Shutdown()
	stopped := make(chan struct{})
	go func() {
		srv.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(_shutdownTimeout):
		// Calls still running are cut off; GracefulStop then returns.
		srv.Stop()
		<-stopped
	}
	return <-serveErr
}
