// Package controller runs the Site Controller's Supply Reader and Decision Loop.
// Every tick it records the supply in the inventory, reads the cluster from
// it, and records the per-GPU limit decisions in it.
package controller

import (
	"context"
	"encoding/json"
	"fmt"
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

// Config configures the Site Controller loop. PollInterval, StaleAfter and
// DecisionOptions are what the controller starts with: a value stored in the
// inventory's settings takes their place while it is stored.
type Config struct {
	PollInterval    time.Duration
	StaleAfter      time.Duration
	DecisionOptions decision.Options
	// OnInverterTimeout, if set, is told the inverter request timeout
	// stored in the settings whenever it changes. Zero means none is
	// stored.
	OnInverterTimeout func(time.Duration)
	Logger            *log.Logger
	Now               func() time.Time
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
		def := decision.DefaultOptions()
		out.DecisionOptions.MinRaiseMW, out.DecisionOptions.RaiseCooldown = def.MinRaiseMW, def.RaiseCooldown
	}
	if out.Logger == nil {
		out.Logger = log.Default()
	}
	if out.Now == nil {
		out.Now = time.Now
	}
	return out
}

// _minCallTimeout is the least time one tick's calls to the inventory get.
const _minCallTimeout = 2 * time.Second

// Server orchestrates inverter supply polling, cluster inventory reads, and per-GPU decisions.
type Server struct {
	supply SupplyReader
	inv    inventory.Store
	// base is the configuration the controller was started with.
	base Config

	lastRaised map[string]time.Time
	// inverterTimeout is the timeout last handed to OnInverterTimeout.
	inverterTimeout time.Duration
	// failing is true while ticks fail, so that an outage of the inventory
	// is logged when it starts and ends, not on every tick.
	failing bool

	mu sync.RWMutex
	// cfg is base with the stored settings applied.
	cfg             Config
	hasSupply       bool
	lastSupply      site.Supply
	lastReadAt      time.Time
	lastReadErr     error
	lastCluster     inventory.ClusterSnapshot
	recentDecisions []inventory.Decision
}

// New creates a Site Controller Server.
func New(supply SupplyReader, inv inventory.Store, cfg Config) *Server {
	cfg = cfg.withDefaults()
	return &Server{
		supply:     supply,
		inv:        inv,
		base:       cfg,
		cfg:        cfg,
		lastRaised: make(map[string]time.Time),
	}
}

// config returns the configuration in force.
func (s *Server) config() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// applySettings puts the settings stored in the inventory over the
// configuration the controller was started with. A setting that is no
// longer stored falls back to the start-up value.
func (s *Server) applySettings(set inventory.Settings) {
	cfg := s.base
	if set.PollInterval > 0 {
		cfg.PollInterval = set.PollInterval
	}
	if set.SupplyStaleAfter > 0 {
		cfg.StaleAfter = set.SupplyStaleAfter
	}
	if set.RaiseCooldown != nil {
		cfg.DecisionOptions.RaiseCooldown = *set.RaiseCooldown
	}
	if set.MarginMW != nil {
		cfg.DecisionOptions.MarginMW = *set.MarginMW
	}
	if set.MinRaiseMW != nil {
		cfg.DecisionOptions.MinRaiseMW = *set.MinRaiseMW
	}
	cfg.DecisionOptions.SafeLimitMW = set.SafeLimitMW

	s.mu.Lock()
	old := s.cfg
	s.cfg = cfg
	s.mu.Unlock()

	if old.PollInterval != cfg.PollInterval || old.StaleAfter != cfg.StaleAfter || old.DecisionOptions != cfg.DecisionOptions {
		o := cfg.DecisionOptions
		cfg.Logger.Printf("settings: poll every %s, supply stale after %s, margin %d W, min raise %d W, raise cooldown %s, site safe limit %d W",
			cfg.PollInterval, cfg.StaleAfter, o.MarginMW/1000, o.MinRaiseMW/1000, o.RaiseCooldown, o.SafeLimitMW/1000)
	}
	if set.InverterTimeout != s.inverterTimeout {
		s.inverterTimeout = set.InverterTimeout
		if cfg.OnInverterTimeout != nil {
			cfg.OnInverterTimeout(set.InverterTimeout)
		}
	}
}

// Step runs one control tick: read the supply and record it in the
// inventory, read the cluster from the inventory, plan, and record the
// per-GPU decisions. Recording the supply is also the controller's
// heartbeat: it keeps the limits handed to agents in force, so a tick that
// cannot reach the inventory renews nothing.
func (s *Server) Step(ctx context.Context) error {
	cfg := s.config()
	now := cfg.Now()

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
	staleSupply := !s.hasSupply || now.Sub(s.lastReadAt) > cfg.StaleAfter
	activeSupply := s.lastSupply
	s.mu.Unlock()

	if readErr != nil && ctx.Err() == nil {
		cfg.Logger.Printf("inverter read failed (stale=%v): %v", staleSupply, readErr)
	}

	callCtx, cancel := context.WithTimeout(ctx, max(2*cfg.PollInterval, _minCallTimeout))
	defer cancel()

	readingID, err := s.inv.RecordSupply(callCtx, now, sup, readErr)
	if err != nil {
		return fmt.Errorf("record supply reading: %w", err)
	}

	cluster, err := s.inv.Snapshot(callCtx)
	if err != nil {
		return fmt.Errorf("read cluster snapshot: %w", err)
	}
	s.applySettings(cluster.Settings)
	cfg = s.config()

	decisions, err := decision.Plan(activeSupply, staleSupply, cluster, cfg.DecisionOptions, now, s.lastRaised)
	if err != nil {
		return err
	}

	if len(decisions) > 0 {
		if err := s.inv.RecordDecisions(callCtx, readingID, decisions); err != nil {
			return fmt.Errorf("record decisions: %w", err)
		}
		for _, d := range decisions {
			if d.NewLimitMW > d.OldLimitMW {
				s.lastRaised[d.GPUUUID] = now
			}
			cfg.Logger.Printf("decision node=%s/%s gpu=%s %dW -> %dW (reason=%s avail=%dW stale=%v reading=%d)",
				d.Cluster, d.Node, d.GPUUUID, d.OldLimitMW/1000, d.NewLimitMW/1000, d.Reason, d.AvailableSiteMW/1000, d.Stale, readingID)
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

// step runs Step and logs when ticks start and stop failing.
func (s *Server) step(ctx context.Context) {
	err := s.Step(ctx)
	switch {
	case ctx.Err() != nil:
	case err != nil && !s.failing:
		s.failing = true
		s.base.Logger.Printf("tick failed: %v; trying again every tick. While ticks fail, limits are not renewed and GPUs fall to their safe limit", err)
	case err == nil && s.failing:
		s.failing = false
		s.base.Logger.Printf("ticks work again")
	}
}

// Run executes Step at the poll interval until ctx is canceled. A poll
// interval changed in the settings takes effect on the next tick.
func (s *Server) Run(ctx context.Context) {
	s.step(ctx)
	interval := s.config().PollInterval
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.step(ctx)
			if next := s.config().PollInterval; next != interval {
				interval = next
				ticker.Reset(interval)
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
	cfg := s.config()
	now := cfg.Now()

	s.mu.RLock()
	hasSupply := s.hasSupply
	sup := s.lastSupply
	lastReadAt := s.lastReadAt
	stale := !hasSupply || now.Sub(lastReadAt) > cfg.StaleAfter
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
		"settings": map[string]any{
			"poll_interval":      cfg.PollInterval.String(),
			"supply_stale_after": cfg.StaleAfter.String(),
			"margin_mw":          cfg.DecisionOptions.MarginMW,
			"min_raise_mw":       cfg.DecisionOptions.MinRaiseMW,
			"raise_cooldown":     cfg.DecisionOptions.RaiseCooldown.String(),
			"safe_limit_mw":      cfg.DecisionOptions.SafeLimitMW,
		},
	})
}
