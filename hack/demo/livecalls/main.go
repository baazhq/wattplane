// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command livecalls makes one call the console never makes while a real
// site exists, straight to the inventory manager. It is what
// hack/demo/check-live.sh proves the inventory manager's own rules with.
//
//	go run ./hack/demo/livecalls -inventory 127.0.0.1:19090 delete
//	go run ./hack/demo/livecalls -inventory 127.0.0.1:19090 -taken open SITE_ID
//	go run ./hack/demo/livecalls -inventory 127.0.0.1:19090 -taken create
//	go run ./hack/demo/livecalls -inventory 127.0.0.1:19090 -taken run
//	go run ./hack/demo/livecalls -inventory 127.0.0.1:19090 -taken delete SITE_ID
//
// open opens a simulated site, create makes a simulated site and prints
// its id, run starts a replay run on the open simulated site and stops it
// again, and delete deletes a site: the one named, or the real site made
// first.
//
// Without -taken the call is expected to be refused: livecalls prints the
// inventory manager's words and ends with 0 when the call was refused as
// a failed precondition, and with 1 when it was taken or failed any other
// way. With -taken the call is expected to be taken: livecalls ends with
// 0 when it was, and with 1 when it failed.
package main

import (
	"context"
	"errors"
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
	taken := fs.Bool("taken", false, "expect the call to be taken, not refused")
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
	runs := inventoryv1.NewRunServiceClient(conn)

	// said is what a call that was taken prints.
	var said string
	switch cmd := fs.Arg(0); cmd {
	case "open":
		id, perr := strconv.ParseInt(fs.Arg(1), 10, 64)
		if perr != nil {
			return fmt.Errorf("open: want a site's id, got %q", fs.Arg(1))
		}
		_, err = sites.OpenSite(ctx, &inventoryv1.OpenSiteRequest{SiteId: id})
	case "create":
		var resp *inventoryv1.CreateSiteResponse
		resp, err = sites.CreateSite(ctx, &inventoryv1.CreateSiteRequest{Source: "simulation"})
		said = strconv.FormatInt(resp.GetSite().GetId(), 10)
	case "delete":
		var id int64
		if fs.Arg(1) != "" {
			if id, err = strconv.ParseInt(fs.Arg(1), 10, 64); err != nil {
				return fmt.Errorf("delete: want a site's id, got %q", fs.Arg(1))
			}
		} else if id, err = firstRealSite(ctx, sites); err != nil {
			return err
		}
		_, err = sites.DeleteSite(ctx, &inventoryv1.DeleteSiteRequest{SiteId: id})
	case "run":
		var resp *inventoryv1.CreateRunResponse
		resp, err = runs.CreateRun(ctx, &inventoryv1.CreateRunRequest{Run: &inventoryv1.Run{
			Trace: "check-live", Speed: 1, Days: 1, Site: &inventoryv1.RunSite{Kind: "grid"},
		}})
		if err == nil {
			// The run only has to start: it is stopped at once, so that
			// nothing follows it.
			if _, serr := runs.UpdateRun(ctx, &inventoryv1.UpdateRunRequest{
				Id: resp.GetRun().GetId(), Outcome: inventoryv1.RunOutcome_RUN_OUTCOME_STOPPED,
			}); serr != nil {
				return fmt.Errorf("stop run %d again: %w", resp.GetRun().GetId(), serr)
			}
			said = fmt.Sprintf("run %d on site %d", resp.GetRun().GetId(), resp.GetRun().GetSiteId())
		}
	default:
		return fmt.Errorf("unknown call %q: want open SITE_ID, create, run or delete [SITE_ID]", cmd)
	}
	if *taken {
		if err != nil {
			return fmt.Errorf("%s was not taken: %w", fs.Arg(0), err)
		}
		fmt.Println(said)
		return nil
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

// firstRealSite returns the id of the real site made first.
func firstRealSite(ctx context.Context, sites inventoryv1.SiteServiceClient) (int64, error) {
	resp, err := sites.ListSites(ctx, &inventoryv1.ListSitesRequest{})
	if err != nil {
		return 0, fmt.Errorf("list the sites: %w", err)
	}
	for _, st := range resp.GetSites() {
		if st.GetReal() {
			return st.GetId(), nil
		}
	}
	return 0, errors.New("there is no real site")
}
