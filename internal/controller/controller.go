// Package controller runs the Site Controller's Supply Reader and Decision Loop,
// reading cluster state from inventory.Store and recording per-GPU limit decisions.
package controller

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

// SupplyReader reads aggregated supply across 1..n inverters.
type SupplyReader interface {
	ReadAll(ctx context.Context) (site.Supply, error)
}

// Config configures the Site Controller loop.
type Config struct {
	PollInterval    time.Duration
	StaleAfter      time.Duration
	DecisionOptions decision.Options
	Logger          *log.Logger
	Now             func() time.Time
}

func (c *Config) withDefaults() Config {
	out := *c
	if out.PollInterval <= 0 {
		out.PollInterval = 2 * time.Second
	}
	if out.StaleAfter <= 0 {
		out.StaleAfter = 15 * time.Second
	}
	if out.DecisionOptions.MinRaiseMW == 0 && out.DecisionOptions.RaiseCooldown == 0 {
		out.DecisionOptions = decision.DefaultOptions()
	}
	if out.Logger == nil {
		out.Logger = log.Default()
	}
	if out.Now == nil {
		out.Now = time.Now
	}
	return out
}

// Server orchestrates inverter supply polling, cluster inventory reads, and per-GPU decisions.
type Server struct {
	supply SupplyReader
	inv    inventory.Store
	cfg    Config

	lastRaised map[string]time.Time

	mu              sync.RWMutex
	hasSupply       bool
	lastSupply      site.Supply
	lastReadAt      time.Time
	lastReadErr     error
	lastCluster     inventory.ClusterSnapshot
	recentDecisions []inventory.Decision
}

// New creates a Site Controller Server.
func New(supply SupplyReader, inv inventory.Store, cfg Config) *Server {
	return &Server{
		supply:     supply,
		inv:        inv,
		cfg:        cfg.withDefaults(),
		lastRaised: make(map[string]time.Time),
	}
}

// Step runs one control tick: read supply, read cluster inventory, plan and apply per-GPU decisions.
func (s *Server) Step(ctx context.Context) error {
	now := s.cfg.Now()

	sup, readErr := s.supply.ReadAll(ctx)

	s.mu.Lock()
	if readErr != nil {
		s.lastReadErr = readErr
	} else {
		s.hasSupply = true
		s.lastSupply = sup
		s.lastReadAt = now
		s.lastReadErr = nil
	}
	staleSupply := !s.hasSupply || now.Sub(s.lastReadAt) > s.cfg.StaleAfter
	activeSupply := s.lastSupply
	s.mu.Unlock()

	if readErr != nil && ctx.Err() == nil {
		s.cfg.Logger.Printf("inverter read failed (stale=%v): %v", staleSupply, readErr)
	}

	cluster, err := s.inv.Snapshot(ctx)
	if err != nil {
		return err
	}

	decisions, err := decision.Plan(activeSupply, staleSupply, cluster, s.cfg.DecisionOptions, now, s.lastRaised)
	if err != nil {
		return err
	}

	if len(decisions) > 0 {
		if err := s.inv.ApplyDecisions(ctx, decisions); err != nil {
			return err
		}
		for _, d := range decisions {
			if d.NewLimitMW > d.OldLimitMW {
				s.lastRaised[d.GPUUUID] = now
			}
			s.cfg.Logger.Printf("decision node=%s gpu=%s %dW -> %dW (reason=%s avail=%dW stale=%v)",
				d.Node, d.GPUUUID, d.OldLimitMW/1000, d.NewLimitMW/1000, d.Reason, d.AvailableSiteMW/1000, d.Stale)
		}
		// Refresh snapshot after applying decisions so /status reflects enforced limits.
		if updated, snapErr := s.inv.Snapshot(ctx); snapErr == nil {
			cluster = updated
		}
	}

	s.mu.Lock()
	s.lastCluster = cluster
	if len(decisions) > 0 {
		s.recentDecisions = append(s.recentDecisions, decisions...)
		if len(s.recentDecisions) > 50 {
			s.recentDecisions = s.recentDecisions[len(s.recentDecisions)-50:]
		}
	}
	s.mu.Unlock()

	return nil
}

// Run executes Step on cfg.PollInterval until ctx is canceled.
func (s *Server) Run(ctx context.Context) {
	if err := s.Step(ctx); err != nil && ctx.Err() == nil {
		s.cfg.Logger.Printf("decision step error: %v", err)
	}
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Step(ctx); err != nil && ctx.Err() == nil {
				s.cfg.Logger.Printf("decision step error: %v", err)
			}
		}
	}
}

// Handler returns the HTTP handler exposing /healthz and /status.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /status", s.handleStatus)
	return mux
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	now := s.cfg.Now()

	s.mu.RLock()
	hasSupply := s.hasSupply
	sup := s.lastSupply
	lastReadAt := s.lastReadAt
	stale := !hasSupply || now.Sub(lastReadAt) > s.cfg.StaleAfter
	var lastErr string
	if s.lastReadErr != nil {
		lastErr = s.lastReadErr.Error()
	}
	cluster := s.lastCluster
	recent := append([]inventory.Decision(nil), s.recentDecisions...)
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"has_supply":       hasSupply,
		"stale":            stale,
		"last_read_error":  lastErr,
		"supply":           sup,
		"cluster":          cluster,
		"recent_decisions": recent,
	})
}
