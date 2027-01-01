// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"text/tabwriter"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// siteKey is the key of the real site a command is for, in its context.
type siteKey struct{}

// withSite returns ctx for the real site id, the one -site names. Zero
// is the simulated side.
func withSite(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, siteKey{}, id)
}

// dialOptions are the options of every connection to the inventory
// manager, before a command's own.
func dialOptions() []grpc.DialOption {
	return []grpc.DialOption{
		// Unencrypted: docs/install.md says so under "What it does not do".
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(nameSite),
	}
}

// nameSite names the context's real site in every call that asks which
// site it is about. A call with no such question is sent as it is: the
// cap's calls take their site from the cap token.
func nameSite(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	id, _ := ctx.Value(siteKey{}).(int64)
	if msg, ok := req.(proto.Message); ok && id != 0 {
		m := msg.ProtoReflect()
		if fd := m.Descriptor().Fields().ByName("site_id"); fd != nil && fd.Kind() == protoreflect.Int64Kind && !fd.IsList() {
			m.Set(fd, protoreflect.ValueOfInt64(id))
		}
	}
	return invoker(ctx, method, req, reply, cc, opts...)
}

// sites lists every site with its id, the number -site takes.
func sites(ctx context.Context, out io.Writer, addr string, args []string) error {
	if len(args) != 0 {
		return errors.New("sites takes no argument")
	}
	conn, err := grpc.NewClient(addr, dialOptions()...)
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", addr, err)
	}
	resp, err := inventoryv1.NewSiteServiceClient(conn).ListSites(ctx, &inventoryv1.ListSitesRequest{})
	if err != nil {
		return errors.Join(rpcError(err), conn.Close())
	}
	return errors.Join(printSites(out, resp.GetSites()), conn.Close())
}

func printSites(out io.Writer, all []*inventoryv1.Site) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "ID\tNAME\tTYPE\tKIND\t-SITE")
	for _, s := range all {
		name, place := s.GetSettings()["site.name"], s.GetSettings()["site.place"]
		if name == "" {
			name = "-"
		}
		if place == "" {
			place = "-"
		}
		// Every simulated site shares the simulated side, which a
		// command with no -site means.
		kind, flag := "simulated", "none"
		if s.GetReal() {
			kind, flag = "real", fmt.Sprintf("-site %d", s.GetId())
		}
		_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", s.GetId(), name, place, kind, flag)
	}
	return w.Flush()
}
