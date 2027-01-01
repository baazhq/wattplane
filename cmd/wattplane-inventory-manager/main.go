// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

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
	c, err := loadConfig(os.Args[1:], os.LookupEnv)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}

	cfg := inventorymanager.Config{
		ReportInterval: c.ReportInterval,
		StaleAfter:     c.NodeStaleAfter,
		LimitsValidFor: c.LimitsValidFor,
		AgentToken:     c.agentToken,
		BudgetToken:    c.budgetToken,
	}
	if err := cfg.Check(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startCtx, cancelStart := context.WithTimeout(ctx, _startTimeout)
	defer cancelStart()

	store, err := postgres.Open(startCtx, c.Database.url)
	if err != nil {
		return err
	}
	defer store.Close()

	if c.Database.Migrate {
		if err := store.Migrate(startCtx); err != nil {
			return fmt.Errorf("migrate database: %w", err)
		}
	}

	lis, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", c.Listen, err)
	}

	inv := inventorymanager.New(store, cfg)
	srv := grpc.NewServer(grpc.UnaryInterceptor(inv.Interceptor()))
	inv.Register(srv)
	if c.agentToken != "" {
		log.Printf("agents may also use the token of $%s", _agentTokenEnv)
	}
	if c.budgetToken != "" {
		log.Printf("a budget from outside is taken from calls that carry the token of $%s", _budgetTokenEnv)
	} else {
		log.Printf("no $%s: no budget from outside is taken", _budgetTokenEnv)
	}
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
