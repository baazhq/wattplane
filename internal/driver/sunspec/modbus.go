// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package sunspec

import (
	"io"
	"log"
	"strings"
	"time"

	"github.com/simonvetter/modbus"
)

var _ Reader = (*Client)(nil)

// Client reads a SunSpec device over Modbus TCP. It only reads.
type Client struct {
	mc *modbus.ModbusClient
}

// Dial connects to a Modbus TCP device. addr is host:port, with or without a
// tcp:// prefix.
func Dial(addr string, unit uint8, timeout time.Duration) (*Client, error) {
	if !strings.Contains(addr, "://") {
		addr = "tcp://" + addr
	}
	mc, err := modbus.NewClient(&modbus.ClientConfiguration{
		URL:     addr,
		Timeout: timeout,
		Logger:  log.New(io.Discard, "", 0),
	})
	if err != nil {
		return nil, err
	}
	if err := mc.SetUnitId(unit); err != nil {
		return nil, err
	}
	if err := mc.Open(); err != nil {
		return nil, err
	}
	return &Client{mc: mc}, nil
}

// ReadHoldingRegisters implements Reader with function code 3.
func (c *Client) ReadHoldingRegisters(addr, quantity uint16) ([]uint16, error) {
	return c.mc.ReadRegisters(addr, quantity, modbus.HOLDING_REGISTER)
}

// Close closes the connection.
func (c *Client) Close() error { return c.mc.Close() }
