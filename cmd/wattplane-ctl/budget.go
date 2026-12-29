// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// _budgetTokenEnv is the token the inventory manager asks of every call
// that sets or reads the budget from outside.
const _budgetTokenEnv = "WATTPLANE_BUDGET_TOKEN" //nolint:gosec // the name of a variable, not a token

const _budgetUsage = `budget set WATTS (--for DURATION | --until TIME) [--source TEXT]
       budget clear
       budget status [--json]`

// budget sets, clears or shows the budget from outside.
func budget(ctx context.Context, out io.Writer, inventoryAddr string, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: " + _budgetUsage)
	}
	// Unencrypted, the token too: docs/install.md says so under "What it does not do".
	opts := []grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}
	// With no token the call is made without one, and the inventory
	// manager refuses it: it says what is missing.
	token := strings.TrimSpace(os.Getenv(_budgetTokenEnv))
	if token != "" {
		opts = append(opts, grpc.WithPerRPCCredentials(sitetoken.Credentials(token)))
	}
	conn, err := grpc.NewClient(inventoryAddr, opts...)
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", inventoryAddr, err)
	}
	client := inventoryv1.NewBudgetServiceClient(conn)

	switch args[0] {
	case "set":
		err = budgetSet(ctx, out, client, args[1:])
	case "clear":
		err = budgetClear(ctx, out, client, args[1:])
	case "status":
		err = budgetStatus(ctx, out, client, args[1:])
	default:
		err = fmt.Errorf("unknown budget command %q; usage: %s", args[0], _budgetUsage)
	}
	if err != nil && token == "" {
		err = fmt.Errorf("%w (set $%s to the inventory manager's budget token)", err, _budgetTokenEnv)
	}
	return errors.Join(err, conn.Close())
}

// parseWatts reads a power such as "2000W", "2000" or "2.5kW" as
// milliwatts.
func parseWatts(s string) (int64, error) {
	num, scale := s, 1000.0
	switch lower := strings.ToLower(s); {
	case strings.HasSuffix(lower, "kw"):
		num, scale = s[:len(s)-2], 1e6
	case strings.HasSuffix(lower, "w"):
		num = s[:len(s)-1]
	}
	w, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
	if err != nil || math.IsNaN(w) || math.IsInf(w, 0) || math.Abs(w*scale) > math.MaxInt64/2 {
		return 0, fmt.Errorf("%q is not a power such as 2000W or 2.5kW", s)
	}
	return int64(math.Round(w * scale)), nil
}

func budgetSet(ctx context.Context, out io.Writer, client inventoryv1.BudgetServiceClient, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("budget set needs the watts first, such as: budget set 2000W --for 10m")
	}
	mw, err := parseWatts(args[0])
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("wattplane-ctl budget set", flag.ContinueOnError)
	var (
		validFor = fs.Duration("for", 0, "how long the budget lasts from now, such as 10m; 24h at most")
		until    = fs.String("until", "", "when the budget ends, as RFC 3339, such as 2026-05-01T14:30:00Z")
		source   = fs.String("source", "", "who sends the budget, as short free text")
	)
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	req := &inventoryv1.SetBudgetRequest{BudgetMw: &mw, Source: *source}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("budget set: unexpected argument %q", fs.Arg(0))
	case (*validFor != 0) == (*until != ""):
		return errors.New("budget set needs exactly one of --for and --until: a budget always ends")
	case *until != "":
		at, err := time.Parse(time.RFC3339, *until)
		if err != nil {
			return fmt.Errorf("--until %q: want a time such as 2026-05-01T14:30:00Z", *until)
		}
		req.End = &inventoryv1.SetBudgetRequest_ValidUntil{ValidUntil: timestamppb.New(at)}
	default:
		req.End = &inventoryv1.SetBudgetRequest_ValidFor{ValidFor: durationpb.New(*validFor)}
	}
	resp, err := client.SetBudget(ctx, req)
	if err != nil {
		return rpcError(err)
	}
	b := resp.GetBudget()
	_, err = fmt.Fprintf(out, "budget %d: compute may use %s until %s%s\n", b.GetId(), watts(b.GetBudgetMw()),
		b.GetValidUntil().AsTime().Format(time.RFC3339), sourceOf(b))
	return err
}

func budgetClear(ctx context.Context, out io.Writer, client inventoryv1.BudgetServiceClient, args []string) error {
	if len(args) > 0 {
		return errors.New("budget clear takes no argument")
	}
	resp, err := client.ClearBudget(ctx, &inventoryv1.ClearBudgetRequest{})
	if err != nil {
		return rpcError(err)
	}
	b := resp.GetBudget()
	if b == nil {
		_, err = fmt.Fprintln(out, "no budget from outside was in force")
		return err
	}
	_, err = fmt.Fprintf(out, "budget %d of %s%s is ended\n", b.GetId(), watts(b.GetBudgetMw()), sourceOf(b))
	return err
}

// budgetStatus prints what GetBudgetStatus answers: for a person, or with
// --json as the answer itself, for a script.
func budgetStatus(ctx context.Context, out io.Writer, client inventoryv1.BudgetServiceClient, args []string) error {
	fs := flag.NewFlagSet("wattplane-ctl budget status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("budget status: unexpected argument %q", fs.Arg(0))
	}
	resp, err := client.GetBudgetStatus(ctx, &inventoryv1.GetBudgetStatusRequest{})
	if err != nil {
		return rpcError(err)
	}
	if *asJSON {
		body, err := protojson.MarshalOptions{Multiline: true, EmitUnpopulated: true, UseProtoNames: true}.Marshal(resp)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(body))
		return err
	}
	return printBudgetStatus(out, resp)
}

func printBudgetStatus(out io.Writer, resp *inventoryv1.GetBudgetStatusResponse) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	b := resp.GetBudget()
	if b == nil {
		_, _ = fmt.Fprintln(w, "budget\tnone in force")
	} else {
		left := b.GetValidUntil().AsTime().Sub(resp.GetCapturedAt().AsTime()).Round(time.Second)
		_, _ = fmt.Fprintf(w, "budget\t%s\tbudget %d%s, until %s (%s left)\n", watts(b.GetBudgetMw()), b.GetId(), sourceOf(b),
			b.GetValidUntil().AsTime().Format(time.RFC3339), left)
	}
	_, _ = fmt.Fprintf(w, "compute draws\t%s\tbase power plus what the GPUs draw\n", watts(resp.GetDrawMw()))
	_, _ = fmt.Fprintf(w, "compute is limited to\t%s\tbase power plus the limits the GPUs enforce\n", watts(resp.GetLimitMw()))
	_, _ = fmt.Fprintf(w, "lowest it can go\t%s\tbase power plus every GPU's lowest limit\n", watts(resp.GetLowestMw()))
	if b != nil {
		met := "no"
		if resp.GetMet() {
			met = "yes"
		}
		first := "not met yet"
		if resp.GetTimeToMeet() != nil {
			first = fmt.Sprintf("first met %s after it was received", resp.GetTimeToMeet().AsDuration().Round(100*time.Millisecond))
		}
		_, _ = fmt.Fprintf(w, "met\t%s\t%s\n", met, first)
		if resp.GetBelowLowest() {
			_, _ = fmt.Fprintln(w, "below the lowest\tyes\tthe budget cannot be met with limits alone: every GPU is put at its lowest limit, and nothing is switched off")
		}
	}
	// A failed write shows in Flush.
	return w.Flush()
}

// watts writes milliwatts as watts, such as "2,000 W".
func watts(mw int64) string {
	w := strconv.FormatFloat(float64(mw)/1000, 'f', -1, 64)
	whole, frac, _ := strings.Cut(w, ".")
	neg := strings.HasPrefix(whole, "-")
	whole = strings.TrimPrefix(whole, "-")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	s := b.String()
	if frac != "" {
		s += "." + frac
	}
	if neg {
		s = "-" + s
	}
	return s + " W"
}

func sourceOf(b *inventoryv1.OutsideBudget) string {
	if b.GetSource() == "" {
		return ""
	}
	return fmt.Sprintf(" (from %q)", b.GetSource())
}
