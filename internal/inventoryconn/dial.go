// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package inventoryconn is how the long-running parts of WattPlane
// connect to the inventory manager: the site controller, the node agent,
// the console and the simulator.
package inventoryconn

import (
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
)

const (
	// MaxRedialWait is the longest a connection made by Dial waits
	// between two tries to reach the inventory manager.
	MaxRedialWait = 3 * time.Second
	// _redialJitter is the share by which a wait is made longer or
	// shorter at random, so that the parts of an install do not all try
	// at the same moment.
	_redialJitter = 0.2
	// _connectTimeout is how long one try may take to connect.
	_connectTimeout = 5 * time.Second
)

// ConnectParams is how a long-running part of WattPlane connects to the
// inventory manager, and connects again after it lost it.
//
// gRPC's own defaults wait longer after each failed try, up to two
// minutes. A part that lost the inventory manager for some minutes then
// came back up to two minutes after the inventory manager did, and its
// site waited at its safe limit for that long. Here the wait starts at
// one second, grows as it does by default and stops growing at
// MaxRedialWait, however long the inventory manager is away.
func ConnectParams() grpc.ConnectParams {
	return grpc.ConnectParams{
		Backoff: backoff.Config{
			BaseDelay:  time.Second,
			Multiplier: 1.6,
			Jitter:     _redialJitter,
			// The jitter is applied to the longest wait too.
			MaxDelay: time.Duration(float64(MaxRedialWait) / (1 + _redialJitter)),
		},
		MinConnectTimeout: _connectTimeout,
	}
}

// Dial returns a connection to the inventory manager at addr for a
// long-running part: one that connects again as ConnectParams says. The
// connection is unencrypted. opts are added to it.
func Dial(addr string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	all := append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(ConnectParams()),
	}, opts...)
	return grpc.NewClient(addr, all...)
}
