// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package sitetoken is the token that ties a node agent to a site: how the
// console makes it, how the agent sends it and how the inventory manager
// checks it.
//
// The console makes a site's token from a key of its own and a nonce: it
// can show the token again on every page, and the inventory manager keeps
// only the nonce and the token's SHA-256. A token is random enough that a
// plain hash, with no salt or stretching, is all it needs.
//
// The agent sends the token on every call as the gRPC metadata
// "authorization: Bearer <token>".
package sitetoken

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
)

const (
	// Prefix starts every token the console makes.
	Prefix = "wp_"
	// MinKeyLen is the shortest key the console takes.
	MinKeyLen = 32
	// MetadataKey is the gRPC metadata the token travels in.
	MetadataKey = "authorization"

	_bearer = "Bearer "
	// _length is how many letters and digits follow the prefix: 20 of 62
	// kinds, about 119 bits.
	_length = 20
	// _label sets the console's tokens apart from anything else made with
	// the same key.
	_label    = "wattplane site token\x00"
	_alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

// HashLen is the length of a token's hash in bytes.
const HashLen = sha256.Size

// NewNonce returns a nonce for a new token: 16 random bytes, in hex.
func NewNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Make returns the token made from key and nonce. The same two always give
// the same token.
func Make(key []byte, nonce string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(_label + nonce))
	n := new(big.Int).SetBytes(mac.Sum(nil))
	base := big.NewInt(int64(len(_alphabet)))
	var b strings.Builder
	b.WriteString(Prefix)
	digit := new(big.Int)
	for range _length {
		n.DivMod(n, base, digit)
		b.WriteByte(_alphabet[digit.Int64()])
	}
	return b.String()
}

// Hash returns what the inventory manager keeps of a token.
func Hash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Credentials returns what a gRPC client sends the token with. The
// connection to the inventory manager is not encrypted yet, so the token
// is sent over plain connections too.
func Credentials(token string) credentials.PerRPCCredentials {
	return bearer(token)
}

type bearer string

func (t bearer) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{MetadataKey: _bearer + string(t)}, nil
}

func (bearer) RequireTransportSecurity() bool { return false }

// ErrMissing says that a call carries no token.
var ErrMissing = errors.New("no site token")

// FromContext returns the token an incoming call carries.
func FromContext(ctx context.Context) (string, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return "", ErrMissing
	}
	for _, v := range md.Get(MetadataKey) {
		if token, ok := strings.CutPrefix(v, _bearer); ok && strings.TrimSpace(token) != "" {
			return strings.TrimSpace(token), nil
		}
	}
	return "", ErrMissing
}
