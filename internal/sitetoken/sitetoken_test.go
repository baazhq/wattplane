// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package sitetoken_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/metadata"

	"github.com/baazhq/wattplane/internal/sitetoken"
)

var _key = []byte("a key of at least thirty-two bytes, for tests")

func TestMakeIsStableAndDependsOnKeyAndNonce(t *testing.T) {
	a := sitetoken.Make(_key, "n1")
	if a != sitetoken.Make(_key, "n1") {
		t.Fatal("the same key and nonce gave two tokens")
	}
	if !strings.HasPrefix(a, sitetoken.Prefix) || len(a) != len(sitetoken.Prefix)+20 {
		t.Fatalf("token %q: want %q and 20 letters or digits", a, sitetoken.Prefix)
	}
	for _, r := range strings.TrimPrefix(a, sitetoken.Prefix) {
		if !strings.ContainsRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", r) {
			t.Fatalf("token %q has %q", a, r)
		}
	}
	if a == sitetoken.Make(_key, "n2") {
		t.Error("two nonces gave the same token")
	}
	if a == sitetoken.Make([]byte("another key of at least thirty-two bytes"), "n1") {
		t.Error("two keys gave the same token")
	}
}

func TestNewNonceDiffers(t *testing.T) {
	a, err := sitetoken.NewNonce()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := sitetoken.NewNonce()
	if a == b || len(a) != 32 {
		t.Fatalf("nonces %q and %q: want two different 32-letter ones", a, b)
	}
}

func TestHash(t *testing.T) {
	h := sitetoken.Hash("wp_x")
	if len(h) != sitetoken.HashLen || bytes.Equal(h, sitetoken.Hash("wp_y")) {
		t.Fatalf("hash %x", h)
	}
}

func TestCredentialsReachTheServer(t *testing.T) {
	md, err := sitetoken.Credentials("wp_abc").GetRequestMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sitetoken.Credentials("wp_abc").RequireTransportSecurity() {
		t.Error("the token must go over the unencrypted connection of today")
	}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.New(md))
	got, err := sitetoken.FromContext(ctx)
	if err != nil || got != "wp_abc" {
		t.Fatalf("FromContext = %q, %v; want wp_abc", got, err)
	}
}

func TestFromContextWithoutToken(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"no metadata": context.Background(),
		"other":       metadata.NewIncomingContext(context.Background(), metadata.Pairs("x", "y")),
		"not bearer":  metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Basic abc")),
		"empty":       metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer  ")),
	} {
		if _, err := sitetoken.FromContext(ctx); !errors.Is(err, sitetoken.ErrMissing) {
			t.Errorf("%s: err = %v, want ErrMissing", name, err)
		}
	}
}
