// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/simonvetter/modbus"
)

var _ modbus.RequestHandler = (*Server)(nil)

// Server serves one scenario at a time as read-only holding registers.
type Server struct {
	data *Data
	unit uint8

	mu      sync.RWMutex
	current int

	mb *modbus.ModbusServer
}

// NewServer prepares a server for the given scenario and unit ID.
func NewServer(data *Data, scenario string, unit uint8) (*Server, error) {
	s := &Server{data: data, unit: unit}
	if err := s.SetScenario(scenario); err != nil {
		return nil, err
	}
	return s, nil
}

// Start listens for Modbus TCP on addr (host:port, e.g. ":5020").
func (s *Server) Start(addr string) error {
	mb, err := listen(addr, s)
	if err != nil {
		return err
	}
	s.mb = mb
	return nil
}

// listen starts a Modbus TCP server on addr that hands its requests to h.
func listen(addr string, h modbus.RequestHandler) (*modbus.ModbusServer, error) {
	mb, err := modbus.NewServer(&modbus.ServerConfiguration{
		URL:        "tcp://" + addr,
		Timeout:    5 * time.Minute,
		MaxClients: 16,
		Logger:     log.New(io.Discard, "", 0),
	}, h)
	if err != nil {
		return nil, err
	}
	if err := mb.Start(); err != nil {
		return nil, err
	}
	return mb, nil
}

// Stop stops the Modbus server.
func (s *Server) Stop() error {
	if s.mb == nil {
		return nil
	}
	return s.mb.Stop()
}

// SetScenario switches the scenario being served.
func (s *Server) SetScenario(id string) error {
	for i, sc := range s.data.Scenarios {
		if sc.ID == id {
			s.mu.Lock()
			s.current = i
			s.mu.Unlock()
			return nil
		}
	}
	return fmt.Errorf("unknown scenario %q", id)
}

// Current returns the scenario being served.
func (s *Server) Current() *Scenario {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return &s.data.Scenarios[s.current]
}

// Cycle steps through the scenarios in order every interval until ctx is
// done. onChange, if not nil, is called after each switch.
func (s *Server) Cycle(ctx context.Context, every time.Duration, onChange func(*Scenario)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.mu.Lock()
			s.current = (s.current + 1) % len(s.data.Scenarios)
			sc := &s.data.Scenarios[s.current]
			s.mu.Unlock()
			if onChange != nil {
				onChange(sc)
			}
		}
	}
}

// HandleHoldingRegisters serves reads (function code 3) from the current
// scenario. Writes are refused: the mock, like the agent, never changes the
// inverter.
func (s *Server) HandleHoldingRegisters(req *modbus.HoldingRegistersRequest) ([]uint16, error) {
	r := s.Current().Registers
	return readRegisters(req, s.unit, r.Start, r.Words)
}

// readRegisters answers a read of holding registers from the block words,
// which starts at wire address start. Anything else is refused, the way
// the mock's documentation says.
func readRegisters(req *modbus.HoldingRegistersRequest, unit uint8, start uint16, words []uint16) ([]uint16, error) {
	if req.UnitId != unit {
		return nil, modbus.ErrGWTargetFailedToRespond
	}
	if req.IsWrite {
		return nil, modbus.ErrIllegalFunction
	}
	first, end := int(req.Addr), int(req.Addr)+int(req.Quantity)
	if req.Quantity == 0 || first < int(start) || end > int(start)+len(words) {
		return nil, modbus.ErrIllegalDataAddress
	}
	out := make([]uint16, req.Quantity)
	copy(out, words[first-int(start):end-int(start)])
	return out, nil
}

// HandleCoils refuses: the mock serves holding registers only.
func (s *Server) HandleCoils(*modbus.CoilsRequest) ([]bool, error) {
	return nil, modbus.ErrIllegalFunction
}

// HandleDiscreteInputs refuses: the mock serves holding registers only.
func (s *Server) HandleDiscreteInputs(*modbus.DiscreteInputsRequest) ([]bool, error) {
	return nil, modbus.ErrIllegalFunction
}

// HandleInputRegisters refuses: the mock serves holding registers only.
func (s *Server) HandleInputRegisters(*modbus.InputRegistersRequest) ([]uint16, error) {
	return nil, modbus.ErrIllegalFunction
}

type scenarioInfo struct {
	ID       string             `json:"id"`
	Note     string             `json:"note"`
	Site     map[string]float64 `json:"site"`
	Expected Expected           `json:"expected"`
	Current  bool               `json:"current,omitempty"`
}

func info(sc *Scenario) scenarioInfo {
	return scenarioInfo{ID: sc.ID, Note: sc.Note, Site: sc.Site, Expected: sc.Expected}
}

// HTTPHandler is the demo control endpoint:
//
//	GET  /scenario       the scenario being served
//	GET  /scenarios      every scenario, the current one marked
//	POST /scenario/{id}  switch to another scenario
func (s *Server) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /scenario", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, info(s.Current()))
	})
	mux.HandleFunc("GET /scenarios", func(w http.ResponseWriter, r *http.Request) {
		cur := s.Current().ID
		out := make([]scenarioInfo, 0, len(s.data.Scenarios))
		for i := range s.data.Scenarios {
			in := info(&s.data.Scenarios[i])
			in.Current = in.ID == cur
			out = append(out, in)
		}
		writeJSON(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /scenario/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if err := s.SetScenario(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, info(s.Current()))
	})
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	// The status line is already sent; a failed write means the client left.
	_ = enc.Encode(v)
}
