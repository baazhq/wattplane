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
	// SiteZone is the time zone the site keeps its clock in: a time of day
	// in a setting is a time on that clock. Nil means UTC.
	SiteZone *time.Location
	// ReserveMarginPct is how many points of charge above the reserve the
	// plan leaves in the batteries when it paces them. Also the
	// controller.reserve_margin setting.
	ReserveMarginPct float64
	// NightAllowancePct is extra energy counted for the night, in percent,
	// when a time to be ready by is stored. Also the
	// controller.night_allowance setting.
	NightAllowancePct float64
	// IdleRelease says whether idle GPUs give up their power: a GPU
	// whose use has been below IdleBelowPct for IdleAfter, or that no pod
	// uses, gets its lowest limit, and the power it held is shared among
	// the others. Also the controller.idle_release, controller.idle_below
	// and controller.idle_after settings. The zero values mean what they
	// say: off, no GPU is idle, and released at once.
	IdleRelease  bool
	IdleBelowPct float64
	IdleAfter    time.Duration
	Logger       *log.Logger
	Now          func() time.Time

	// batteryUntil is the controller.battery_until setting, nil when none
	// is stored. It has no start-up value.
	batteryUntil *TimeOfDay
	// readyBy is the controller.ready_by setting, nil when none is
	// stored. It has no start-up value.
	readyBy *TimeOfDay
	// holdLimitMW is the controller.hold_limit setting, nil when none is
	// stored. It has no start-up value.
	holdLimitMW *int64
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
	if out.SiteZone == nil {
		out.SiteZone = time.UTC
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
	// idle is which GPUs are idle and which have given up their power.
	idle *idleTracker
	// inverterTimeout is the timeout last handed to OnInverterTimeout.
	inverterTimeout time.Duration
	// failing is true while ticks fail, so that an outage of the inventory
	// is logged when it starts and ends, not on every tick.
	failing bool

	mu sync.RWMutex
	// cfg is base with the stored settings applied.
	cfg         Config
	hasSupply   bool
	lastSupply  site.Supply
	lastReadAt  time.Time
	lastReadErr error
	// lastBudget is the budget worked out from lastSupply, nil when the
	// battery is not paced.
	lastBudget *inventory.Budget
	// lastHeldMW is the limit held when lastSupply was read, nil when none
	// was.
	lastHeldMW      *int64
	lastCluster     inventory.ClusterSnapshot
	recentDecisions []inventory.Decision
	// idleGPUs and wakingGPUs are the idle tracker's GPUs after the last
	// tick, for /status.
	idleGPUs   []IdleGPU
	wakingGPUs []WakingGPU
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
		idle:       newIdleTracker(),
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
	if set.ReserveMarginPct != nil {
		cfg.ReserveMarginPct = *set.ReserveMarginPct
	}
	if set.NightAllowancePct != nil {
		cfg.NightAllowancePct = *set.NightAllowancePct
	}
	if set.IdleRelease != nil {
		cfg.IdleRelease = *set.IdleRelease
	}
	if set.IdleBelowPct != nil {
		cfg.IdleBelowPct = *set.IdleBelowPct
	}
	if set.IdleAfter != nil {
		cfg.IdleAfter = *set.IdleAfter
	}
	if set.ReadyBy != "" {
		if ready, err := ParseTimeOfDay(set.ReadyBy); err == nil {
			cfg.readyBy = &ready
		}
	}
	if set.BatteryUntil != "" {
		// A value this controller cannot read, such as one stored by a
		// later version, is treated as not stored.
		if until, err := ParseTimeOfDay(set.BatteryUntil); err == nil {
			cfg.batteryUntil = &until
		}
	}

	cfg.holdLimitMW = set.HoldLimitMW

	s.mu.Lock()
	old := s.cfg
	s.cfg = cfg
	s.mu.Unlock()

	switch {
	case cfg.holdLimitMW != nil && (old.holdLimitMW == nil || *old.holdLimitMW != *cfg.holdLimitMW):
		cfg.Logger.Printf("settings: every GPU is held at %d W, whatever the supply is", *cfg.holdLimitMW/1000)
	case cfg.holdLimitMW == nil && old.holdLimitMW != nil:
		cfg.Logger.Printf("settings: no limit is held any more; limits follow the supply")
	}
	switch {
	case cfg.batteryUntil != nil && (old.batteryUntil == nil || *old.batteryUntil != *cfg.batteryUntil):
		cfg.Logger.Printf("settings: the battery is paced to last until %s at the site (%s)", cfg.batteryUntil, cfg.SiteZone)
	case cfg.batteryUntil == nil && old.batteryUntil != nil:
		cfg.Logger.Printf("settings: the battery is no longer paced")
	}
	switch {
	case cfg.readyBy != nil && (old.readyBy == nil || *old.readyBy != *cfg.readyBy || old.NightAllowancePct != cfg.NightAllowancePct):
		cfg.Logger.Printf("settings: the batteries are to be ready for the night by %s at the site, with a night allowance of %g%%",
			cfg.readyBy, cfg.NightAllowancePct)
	case cfg.readyBy == nil && old.readyBy != nil:
		cfg.Logger.Printf("settings: no time to be ready for the night by any more; the day has no rule")
	}

	switch {
	case cfg.IdleRelease && (!old.IdleRelease || old.IdleBelowPct != cfg.IdleBelowPct || old.IdleAfter != cfg.IdleAfter):
		cfg.Logger.Printf("settings: idle GPUs give up their power: a GPU whose use stays below %g%% for %s, or that no pod uses, goes to its lowest limit",
			cfg.IdleBelowPct, cfg.IdleAfter)
	case !cfg.IdleRelease && old.IdleRelease:
		cfg.Logger.Printf("settings: idle GPUs keep their power again; it is shared by class only")
	}

	if old.PollInterval != cfg.PollInterval || old.StaleAfter != cfg.StaleAfter || old.DecisionOptions != cfg.DecisionOptions ||
		old.ReserveMarginPct != cfg.ReserveMarginPct {
		o := cfg.DecisionOptions
		cfg.Logger.Printf("settings: poll every %s, supply stale after %s, margin %d W, min raise %d W, raise cooldown %s, site safe limit %d W, reserve margin %g points of charge",
			cfg.PollInterval, cfg.StaleAfter, o.MarginMW/1000, o.MinRaiseMW/1000, o.RaiseCooldown, o.SafeLimitMW/1000, cfg.ReserveMarginPct)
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

	// The budget of a good reading is stored with it, so it is worked out
	// before the settings are read again: a change of battery_until takes
	// effect one tick later.
	var (
		budget *inventory.Budget
		heldMW *int64
	)
	switch {
	case readErr != nil:
	case cfg.holdLimitMW != nil:
		// A held limit hands nothing out: there is no budget, only the
		// rule's name on the reading.
		budget = &inventory.Budget{Rule: inventory.RuleHeld}
		heldMW = cfg.holdLimitMW
	case cfg.batteryUntil != nil:
		at := sup.SiteTime
		if at.IsZero() {
			at = now
		}
		// The fleet is the one the last tick read: this tick's snapshot
		// is read after the reading is stored.
		s.mu.RLock()
		lowestMW := LowestDrawMW(s.lastCluster)
		s.mu.RUnlock()
		b := PaceDayAndNight(sup, Pacing{
			Until: *cfg.batteryUntil, ReadyBy: cfg.readyBy, MarginPct: cfg.ReserveMarginPct,
			AllowancePct: cfg.NightAllowancePct, LowestDrawMW: lowestMW,
		}, at.In(cfg.SiteZone))
		budget = &b
	}

	s.mu.Lock()
	if readErr != nil {
		s.lastReadErr = readErr
	} else {
		s.hasSupply = true
		s.lastSupply = sup
		s.lastBudget = budget
		s.lastHeldMW = heldMW
		s.lastReadAt = now
		s.lastReadErr = nil
	}
	staleSupply := !s.hasSupply || now.Sub(s.lastReadAt) > cfg.StaleAfter
	activeSupply := s.lastSupply
	// After a failed read the plan goes on with the last good reading and
	// the budget worked out from it.
	activeBudget := s.lastBudget
	activeHeldMW := s.lastHeldMW
	s.mu.Unlock()

	if readErr != nil && ctx.Err() == nil {
		cfg.Logger.Printf("inverter read failed (stale=%v): %v", staleSupply, readErr)
	}

	callCtx, cancel := context.WithTimeout(ctx, max(2*cfg.PollInterval, _minCallTimeout))
	defer cancel()

	readingID, err := s.inv.RecordSupply(callCtx, now, sup, budget, readErr)
	if err != nil {
		return fmt.Errorf("record supply reading: %w", err)
	}

	cluster, err := s.inv.Snapshot(callCtx)
	if err != nil {
		return fmt.Errorf("read cluster snapshot: %w", err)
	}
	s.applySettings(cluster.Settings)
	cfg = s.config()

	// The limit is held on the ticks whose reading says so: like the
	// budget, a change of hold_limit takes effect one tick after the tick
	// that reads it.
	var held *int64
	if activeBudget != nil && activeBudget.Rule == inventory.RuleHeld {
		held = activeHeldMW
	}

	// With a budget, the plan hands out the budget where it would hand out
	// what the inverters can supply now. The margin still comes off it.
	planSupply := activeSupply
	if activeBudget != nil && activeBudget.Rule != inventory.RuleHeld {
		planSupply.AvailableNowMW = activeBudget.BudgetMW
	}
	holding := held != nil && !staleSupply
	// A held limit is one limit on every GPU: idle GPUs keep it.
	idle, released, woke := s.idle.observe(cluster, cfg, now, !holding)
	for _, c := range released {
		if c.gpu.Pod == "" {
			cfg.Logger.Printf("idle node=%s/%s gpu=%s: no pod uses it; it gives up its power", c.cluster, c.node, c.gpu.UUID)
			continue
		}
		cfg.Logger.Printf("idle node=%s/%s gpu=%s pod=%s/%s: no work for %s; it gives up its power",
			c.cluster, c.node, c.gpu.UUID, c.gpu.Namespace, c.gpu.Pod, c.idleFor.Round(time.Second))
	}
	for _, c := range woke {
		cfg.Logger.Printf("idle node=%s/%s gpu=%s: working again at %g%%; it rejoins the sharing", c.cluster, c.node, c.gpu.UUID, c.gpu.UtilizationPct)
	}

	var decisions []inventory.Decision
	if holding {
		// One limit on every GPU. A supply that cannot be seen still sends
		// every GPU to its safe limit, through the plan below.
		available := max(planSupply.AvailableNowMW-max(cfg.DecisionOptions.MarginMW, 0), 0)
		decisions = decision.Hold(cluster, *held, available, now)
	} else {
		decisions, err = decision.PlanIdle(planSupply, staleSupply, cluster, cfg.DecisionOptions, now, s.lastRaised, idle)
		if err != nil {
			return err
		}
	}
	if activeBudget != nil && (activeBudget.Rule == inventory.RuleBatteryPaced || activeBudget.Rule == inventory.RuleNightSaving) {
		for i := range decisions {
			// A decision made because a GPU is idle, or woke, keeps
			// saying so.
			if r := decisions[i].Reason; r == decision.ReasonIdleRelease || r == decision.ReasonIdleWake {
				continue
			}
			if !decisions[i].Stale {
				decisions[i].Reason = activeBudget.Rule
			}
		}
	}

	if len(decisions) > 0 {
		if err := s.inv.RecordDecisions(callCtx, readingID, decisions); err != nil {
			return fmt.Errorf("record decisions: %w", err)
		}
		for _, d := range decisions {
			if d.NewLimitMW > d.OldLimitMW {
				s.lastRaised[d.GPUUUID] = now
			}
			if d.Reason == decision.ReasonIdleWake {
				s.idle.raised(d.GPUUUID)
			}
			cfg.Logger.Printf("decision node=%s/%s gpu=%s %dW -> %dW (reason=%s avail=%dW stale=%v reading=%d)",
				d.Cluster, d.Node, d.GPUUUID, d.OldLimitMW/1000, d.NewLimitMW/1000, d.Reason, d.AvailableSiteMW/1000, d.Stale, readingID)
		}
	}

	idleGPUs, wakingGPUs := s.idle.status()
	s.mu.Lock()
	s.lastCluster = cluster
	s.idleGPUs, s.wakingGPUs = idleGPUs, wakingGPUs
	if len(decisions) > 0 {
		s.recentDecisions = append(s.recentDecisions, decisions...)
		if len(s.recentDecisions) > 50 {
			s.recentDecisions = s.recentDecisions[len(s.recentDecisions)-50:]
		}
	}
	s.mu.Unlock()

	return nil
}

// ClassTotal is the GPUs of one workload class, added up.
type ClassTotal struct {
	GPUs int `json:"gpus"`
	// LimitMW is the limits the controller last decided, and DrawMW what
	// the GPUs drew at their latest samples.
	LimitMW int64 `json:"limit_mw"`
	DrawMW  int64 `json:"draw_mw"`
}

// classTotals adds up the GPUs of each class. Both classes are always there.
// A GPU with no class reported counts as flexible, as it does in the plan.
func classTotals(cluster inventory.ClusterSnapshot) map[inventory.Class]ClassTotal {
	out := map[inventory.Class]ClassTotal{inventory.ClassFirm: {}, inventory.ClassFlexible: {}}
	for _, n := range cluster.Nodes {
		for _, g := range n.GPUs {
			class := inventory.ClassFlexible
			if g.Class == inventory.ClassFirm {
				class = inventory.ClassFirm
			}
			t := out[class]
			t.GPUs++
			t.LimitMW += g.CurrentLimitMW()
			t.DrawMW += g.PowerDrawMW
			out[class] = t
		}
	}
	return out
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
	budget := s.lastBudget
	lastReadAt := s.lastReadAt
	stale := !hasSupply || now.Sub(lastReadAt) > cfg.StaleAfter
	var lastErr string
	if s.lastReadErr != nil {
		lastErr = s.lastReadErr.Error()
	}
	cluster := s.lastCluster
	recent := append([]inventory.Decision(nil), s.recentDecisions...)
	idleGPUs, wakingGPUs := s.idleGPUs, s.wakingGPUs
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	settings := map[string]any{
		"poll_interval":      cfg.PollInterval.String(),
		"supply_stale_after": cfg.StaleAfter.String(),
		"margin_mw":          cfg.DecisionOptions.MarginMW,
		"min_raise_mw":       cfg.DecisionOptions.MinRaiseMW,
		"raise_cooldown":     cfg.DecisionOptions.RaiseCooldown.String(),
		"safe_limit_mw":      cfg.DecisionOptions.SafeLimitMW,
		"reserve_margin_pct": cfg.ReserveMarginPct,
		"site_time_zone":     cfg.SiteZone.String(),
		"idle_release":       cfg.IdleRelease,
		"idle_below_pct":     cfg.IdleBelowPct,
		"idle_after":         cfg.IdleAfter.String(),
	}
	if cfg.batteryUntil != nil {
		settings["battery_until"] = cfg.batteryUntil.String()
	}
	if cfg.readyBy != nil {
		settings["ready_by"] = cfg.readyBy.String()
		settings["night_allowance_pct"] = cfg.NightAllowancePct
	}
	if cfg.holdLimitMW != nil {
		settings["hold_limit_mw"] = *cfg.holdLimitMW
	}
	out := map[string]any{
		"has_supply":       hasSupply,
		"stale":            stale,
		"last_read_error":  lastErr,
		"supply":           sup,
		"cluster":          cluster,
		"classes":          classTotals(cluster),
		"recent_decisions": recent,
		"settings":         settings,
		// The GPUs whose use is below idle_below_pct, each with when it
		// last did work and whether it has given up its power, and the
		// GPUs that woke and wait for room to be raised.
		"idle_gpus":   idleGPUs,
		"waking_gpus": wakingGPUs,
	}
	// Only while the battery is paced: the budget worked out from the
	// supply above.
	if budget != nil {
		out["budget"] = budget
	}
	_ = json.NewEncoder(w).Encode(out)
}
