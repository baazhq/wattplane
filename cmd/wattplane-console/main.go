// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command wattplane-console serves WattPlane's web console: sign-in, the
// overview and the GPUs of the site. It reads the fleet from the inventory
// manager and asks the site controller and the simulator how they are. It
// keeps nothing of its own.
//
// "wattplane-console -hash-password" reads a password from standard input
// and prints the bcrypt hash that goes into the sign-in Secret.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/console"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

const _shutdownTimeout = 5 * time.Second

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "wattplane-console:", err)
		os.Exit(1)
	}
}

func run(args []string) (err error) {
	if len(args) == 1 && (args[0] == "-hash-password" || args[0] == "--hash-password") {
		return hashPassword(os.Stdin, os.Stdout)
	}
	cfg, err := loadConfig(args, os.LookupEnv)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	logger := log.New(os.Stderr, "", log.LstdFlags)

	key := cfg.sessionKey
	if key == nil {
		// Every start then signs everybody out, and two consoles would
		// not take each other's sessions.
		key = make([]byte, _minSessionKey)
		if _, err := rand.Read(key); err != nil {
			return fmt.Errorf("session key: %w", err)
		}
		logger.Printf("no $%s: sessions end when the console restarts", _sessionKeyEnv)
	}

	// Unencrypted: docs/install.md says so under "What it does not do".
	conn, err := grpc.NewClient(cfg.Inventory, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", cfg.Inventory, err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()

	// The budget service takes its own token, on a connection of its own:
	// no other call carries it.
	var budgets console.Budgets
	if cfg.budgetToken != "" {
		budgetConn, err := grpc.NewClient(cfg.Inventory, grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithPerRPCCredentials(sitetoken.Credentials(cfg.budgetToken)))
		if err != nil {
			return fmt.Errorf("inventory manager at %s: %w", cfg.Inventory, err)
		}
		defer func() { err = errors.Join(err, budgetConn.Close()) }()
		budgets = inventoryv1.NewBudgetServiceClient(budgetConn)
	} else {
		logger.Printf("no $%s: a replay cannot apply a budget from outside", _budgetTokenEnv)
	}

	srv, err := console.New(inventory{
		QueryServiceClient:    inventoryv1.NewQueryServiceClient(conn),
		SettingsServiceClient: inventoryv1.NewSettingsServiceClient(conn),
		RunServiceClient:      inventoryv1.NewRunServiceClient(conn),
		SiteServiceClient:     inventoryv1.NewSiteServiceClient(conn),
	}, console.Config{
		Email:            cfg.SignIn.Email,
		PasswordHash:     []byte(cfg.SignIn.PasswordHash),
		SessionKey:       key,
		SimulatorURL:     cfg.SimulatorURL,
		ControllerURL:    cfg.ControllerURL,
		DocsURL:          cfg.DocsURL,
		EvccLink:         cfg.EvccLink,
		SourceURL:        cfg.SourceURL,
		SeedDemoSites:    cfg.SeedDemoSites,
		DemoGarageLimitW: cfg.DemoGarageLimitW,
		DemoGaragePeakW:  cfg.DemoGaragePeakW,
		AgentChart:       cfg.AgentChart,
		AgentInventory:   cfg.AgentInventory,
		TokenKey:         cfg.tokenKey,
		Budgets:          budgets,
		Timeout:          cfg.Timeout,
		Logger:           logger,
	})
	if err != nil {
		return err
	}

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The console itself follows a replay it started, with or without a
	// browser open.
	go srv.Watch(ctx)

	failed := make(chan error, 1)
	go func() {
		logger.Printf("console on %s (inventory %s, simulator %s, controller %s)",
			cfg.Listen, cfg.Inventory, cfg.SimulatorURL, cfg.ControllerURL)
		failed <- httpSrv.ListenAndServe()
	}()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), _shutdownTimeout)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// inventory is the inventory manager's services the console calls.
type inventory struct {
	inventoryv1.QueryServiceClient
	inventoryv1.SettingsServiceClient
	inventoryv1.RunServiceClient
	inventoryv1.SiteServiceClient
}

// hashPassword reads one line, the password, and writes its bcrypt hash.
func hashPassword(in io.Reader, out io.Writer) error {
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	password := strings.TrimRight(line, "\r\n")
	if len(password) < 8 {
		return errors.New("the password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		// bcrypt takes no more than 72 bytes.
		return err
	}
	_, err = fmt.Fprintln(out, string(hash))
	return err
}
