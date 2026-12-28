// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command livecalls makes one call the console never makes on a real
// site, straight to the inventory manager, and expects it refused. It is
// what hack/demo/check-live.sh proves the inventory manager's own rules
// with.
//
//	go run ./hack/demo/livecalls -inventory 127.0.0.1:19090 open SITE_ID
//	go run ./hack/demo/livecalls -inventory 127.0.0.1:19090 create
//	go run ./hack/demo/livecalls -inventory 127.0.0.1:19090 run
//	go run ./hack/demo/livecalls -inventory 127.0.0.1:19090 delete
//
// open opens another site, create makes a simulated site, run stores a
// replay run on the open site, and delete deletes the open site. It
// prints the inventory manager's words and ends with 0 when the call was
// refused as a failed precondition. A call that was taken, or failed any
// other way, ends with 1.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "livecalls:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("livecalls", flag.ContinueOnError)
	addr := fs.String("inventory", "localhost:9090", "address of the inventory manager's gRPC API")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// Unencrypted, as every program's connection to the inventory
	// manager is for now.
	conn, err := grpc.NewClient(*addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", *addr, err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sites := inventoryv1.NewSiteServiceClient(conn)

	switch cmd := fs.Arg(0); cmd {
	case "open":
		id, perr := strconv.ParseInt(fs.Arg(1), 10, 64)
		if perr != nil {
			return fmt.Errorf("open: want a site's id, got %q", fs.Arg(1))
		}
		_, err = sites.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: id})
	case "create":
		_, err = sites.CreateSite(ctx, &inventoryv1.CreateSiteRequest{Source: "simulation"})
	case "delete":
		_, err = sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{})
	case "run":
		_, err = inventoryv1.NewRunServiceClient(conn).CreateRun(ctx, &inventoryv1.CreateRunRequest{Run: &inventoryv1.Run{
			Trace: "check-live", Speed: 1, Days: 1, Site: &inventoryv1.RunSite{Kind: "grid"},
		}})
	default:
		return fmt.Errorf("unknown call %q: want open SITE_ID, create, run or delete", cmd)
	}
	switch {
	case err == nil:
		return fmt.Errorf("%s was taken, want it refused", fs.Arg(0))
	case status.Code(err) != codes.FailedPrecondition:
		return fmt.Errorf("%s: %w", fs.Arg(0), err)
	}
	fmt.Println(status.Convert(err).Message())
	return nil
}
