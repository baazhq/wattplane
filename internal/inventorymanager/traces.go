// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// The limits of a saved trace: its name in characters, its content in
// bytes. A day at the shortest step a trace takes, 4 seconds, is about
// 300 KB.
const (
	_maxTraceName    = 120
	_maxTraceContent = 3 << 20
)

// SaveTrace implements RunService.
func (s *Server) SaveTrace(ctx context.Context, req *inventoryv1.SaveTraceRequest) (*inventoryv1.SaveTraceResponse, error) {
	t := req.GetTrace()
	name, content := t.GetName(), t.GetContent()
	switch {
	case t == nil:
		return nil, invalid("trace: required")
	case strings.TrimSpace(name) == "":
		return nil, invalid("trace.name: required")
	case !utf8.ValidString(name) || utf8.RuneCountInString(name) > _maxTraceName || strings.IndexFunc(name, unicode.IsControl) >= 0:
		return nil, invalid("trace.name: at most %d characters on one line", _maxTraceName)
	case content == "":
		return nil, invalid("trace.content: required")
	case len(content) > _maxTraceContent:
		return nil, invalid("trace.content: %d bytes, the most is %d", len(content), _maxTraceContent)
	case !utf8.ValidString(content) || !strings.Contains(content, "t_seconds,pv_fraction"):
		return nil, invalid("trace.content: not a trace file, which has a \"t_seconds,pv_fraction\" line")
	}
	stored, err := s.store.SaveTrace(ctx, s.cfg.Now(), t)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.SaveTraceResponse{Trace: stored}, nil
}

// ListTraces implements RunService.
func (s *Server) ListTraces(ctx context.Context, _ *inventoryv1.ListTracesRequest) (*inventoryv1.ListTracesResponse, error) {
	traces, err := s.store.ListTraces(ctx)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.ListTracesResponse{Traces: traces}, nil
}

// GetTrace implements RunService.
func (s *Server) GetTrace(ctx context.Context, req *inventoryv1.GetTraceRequest) (*inventoryv1.GetTraceResponse, error) {
	if req.GetId() <= 0 {
		return nil, invalid("id: required")
	}
	t, err := s.store.GetTrace(ctx, req.GetId())
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.GetTraceResponse{Trace: t}, nil
}
