// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/baazhq/wattplane/internal/driver/evcc"
)

// SiteLister says which real sites exist.
type SiteLister interface {
	// RealSites returns the ids of the real sites, the one made first
	// first.
	RealSites(ctx context.Context) ([]int64, error)
}

// DefaultSitesInterval is how often the Supervisor asks which real sites
// exist. A loop so starts within ten seconds of its site being made.
const DefaultSitesInterval = 5 * time.Second

// Supervisor runs the site controller's loops in one process: the loop of
// the simulated side, and one loop for each real site. It asks the
// inventory which real sites exist, starts the loop of a site that was
// made and stops the loop of one that was deleted, with no restart.
//
// Every loop runs on its own: it has its own Server, reads its own site's
// power with its own site's settings and makes its own calls. A loop that
// fails, hangs or is slow delays no other.
type Supervisor struct {
	side    *Server
	sites   SiteLister
	newLoop func(siteID int64) *Server
	every   time.Duration
	logger  *log.Logger

	// failing is true while the real sites cannot be listed, so that it
	// is logged when it starts and ends. Only Run touches it.
	failing bool

	mu    sync.RWMutex
	loops map[int64]*siteLoop
}

// siteLoop is the running loop of one real site.
type siteLoop struct {
	srv    *Server
	cancel context.CancelFunc
	done   chan struct{}
}

// NewSupervisor returns a Supervisor. side is the loop of the simulated
// side. newLoop makes the loop of a real site; it is called once for each
// site, when the site is first seen. every is how often the real sites
// are listed: zero means DefaultSitesInterval. A nil logger means the
// default one.
func NewSupervisor(side *Server, sites SiteLister, newLoop func(siteID int64) *Server, every time.Duration, logger *log.Logger) *Supervisor {
	if every <= 0 {
		every = DefaultSitesInterval
	}
	if logger == nil {
		logger = log.Default()
	}
	return &Supervisor{side: side, sites: sites, newLoop: newLoop, every: every, logger: logger, loops: map[int64]*siteLoop{}}
}

// Run runs the loops until ctx is canceled, and returns once every loop
// has stopped.
func (v *Supervisor) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		v.side.Run(ctx)
	}()

	v.Sync(ctx)
	ticker := time.NewTicker(v.every)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-ticker.C:
			v.Sync(ctx)
		}
	}

	v.mu.Lock()
	loops := v.loops
	v.loops = map[int64]*siteLoop{}
	v.mu.Unlock()
	for _, l := range loops {
		l.cancel()
		<-l.done
	}
	wg.Wait()
}

// Sync asks which real sites exist, starts the loop of each that has
// none and stops the loop of each that is gone. When the sites cannot be
// listed the loops stay as they are. Run calls it; a test may too.
func (v *Supervisor) Sync(ctx context.Context) {
	callCtx, cancel := context.WithTimeout(ctx, v.every)
	ids, err := v.sites.RealSites(callCtx)
	cancel()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		if !v.failing {
			v.failing = true
			v.logger.Printf("sites: %v; trying again every %s. The loops that run go on, and no loop starts or stops until then", err, v.every)
		}
		return
	}
	if v.failing {
		v.failing = false
		v.logger.Printf("sites: the real sites are listed again")
	}

	var gone []*siteLoop
	v.mu.Lock()
	for id, l := range v.loops {
		if !slices.Contains(ids, id) {
			gone = append(gone, l)
			delete(v.loops, id)
			v.logger.Printf("sites: site %d is deleted: its loop stops", id)
		}
	}
	for _, id := range ids {
		if _, running := v.loops[id]; running {
			continue
		}
		loopCtx, stop := context.WithCancel(ctx)
		l := &siteLoop{srv: v.newLoop(id), cancel: stop, done: make(chan struct{})}
		v.loops[id] = l
		v.logger.Printf("sites: site %d is a real site: its loop starts", id)
		go func() {
			defer close(l.done)
			l.srv.Run(loopCtx)
		}()
	}
	v.mu.Unlock()
	// Outside the lock: a loop in the middle of a slow read ends when the
	// read does, and /status goes on answering meanwhile.
	for _, l := range gone {
		l.cancel()
		<-l.done
	}
}

// Sites returns the ids of the real sites whose loop runs, lowest first.
func (v *Supervisor) Sites() []int64 {
	v.mu.RLock()
	defer v.mu.RUnlock()
	ids := make([]int64, 0, len(v.loops))
	for id := range v.loops {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// loop returns the Server of a real site's loop, nil when none runs.
func (v *Supervisor) loop(id int64) *Server {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if l := v.loops[id]; l != nil {
		return l.srv
	}
	return nil
}

// Handler returns the HTTP handler exposing /healthz, /status and
// /evcc/check.
//
// GET /status is the simulated side's loop, as it always was, with one
// more key: "sites", a line for the loop of each real site. GET
// /status?site=ID is the whole status of that site's loop, in the same
// shape, and 404 when no loop runs for the site.
//
// POST /evcc/check reads the evcc at an address once, before a site
// stores the address: see handleEvccCheck.
func (v *Supervisor) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", v.side.handleHealthz)
	mux.HandleFunc("GET /status", v.handleStatus)
	mux.HandleFunc("POST /evcc/check", v.handleEvccCheck)
	return mux
}

// _maxCheckBody is the most of a POST /evcc/check that is read.
const _maxCheckBody = 4 << 10

// handleEvccCheck serves POST /evcc/check. The body is {"url": ADDRESS},
// an http or https address of an evcc. The controller reads that evcc's
// GET /api/state once, with the timeout of its config file, and checks
// the answer as a loop checks its site's. It answers
//
//	{"evcc": {...}, "supply_stale_after": "10s"}
//
// where "evcc" has the shape of the "evcc" of GET /status. An address
// that is not one is a 400. Nothing is stored, and no loop is touched.
func (v *Supervisor) handleEvccCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var in struct {
		URL string `json:"url"`
	}
	refuse := func(why string) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": why})
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, _maxCheckBody)).Decode(&in); err != nil {
		refuse("the body is not {\"url\": ADDRESS}")
		return
	}
	addr := strings.TrimSpace(in.URL)
	if err := evcc.CheckURL(addr); err != nil {
		refuse(err.Error())
		return
	}
	cfg := v.side.config()
	client := evcc.Client{URL: addr}
	if cfg.Evcc != nil {
		client = *cfg.Evcc
		client.URL = addr
	}
	now := cfg.Now()
	state, err := client.Read(r.Context())
	if err == nil {
		state.At = now
		err = state.Check(cfg.StaleAfter)
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"evcc":               evccStatus(addr, true, state, err, now),
		"supply_stale_after": cfg.StaleAfter.String(),
	})
}

func (v *Supervisor) handleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if raw := r.URL.Query().Get("site"); raw != "" && raw != "0" {
		id, err := strconv.ParseInt(raw, 10, 64)
		var srv *Server
		if err == nil {
			srv = v.loop(id)
		}
		if srv == nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "no loop runs for site " + raw})
			return
		}
		out := srv.Status()
		out["site_id"] = id
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(out)
		return
	}

	out := v.side.Status()
	lines := []LoopStatus{}
	for _, id := range v.Sites() {
		if srv := v.loop(id); srv != nil {
			lines = append(lines, srv.Loop(id))
		}
	}
	out["sites"] = lines
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(out)
}
