// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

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
	"strings"
	"sync"
	"time"

	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/driver/evcc"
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
	// InverterTimeout is how long one inverter request may take when no
	// timeout is stored in the settings. The controller only reports it,
	// as the controller.inverter_timeout it is running with; zero means
	// it is not known and not reported.
	InverterTimeout time.Duration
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
	// OutsideBudgetRequired says what happens with no budget from outside
	// in force: false, limits follow the site's own supply; true, every
	// GPU goes to its safe limit until a budget arrives. Also the
	// controller.outside_budget_required setting. A budget in force caps
	// what the plan hands out either way.
	OutsideBudgetRequired bool
	// Evcc is the evcc of the config file: its evcc.url and evcc.timeout.
	// Nil, or one with no URL, means none is set. The loop of the
	// simulated side asks it on every tick and keeps the last answer for
	// /status: it is what New site offers first. No real site is read
	// through it: a real site's loop asks the address stored with the
	// site, site.evcc_url, with this one's timeout and transport.
	Evcc   *evcc.Client
	Logger *log.Logger
	Now    func() time.Time

	// batteryUntil is the controller.battery_until setting, nil when none
	// is stored. It has no start-up value.
	batteryUntil *TimeOfDay
	// readyBy is the controller.ready_by setting, nil when none is
	// stored. It has no start-up value.
	readyBy *TimeOfDay
	// holdLimitMW is the controller.hold_limit setting, nil when none is
	// stored. It has no start-up value.
	holdLimitMW *int64
	// siteSource and sitePlace are the stored site.source and, on a live
	// site, site.place. Empty when none is stored. They have no start-up
	// value: before the first settings arrive the site is a simulation.
	siteSource, sitePlace string
	// What a person typed about a real site, laid over what evcc gives:
	// site.rated_ac, site.battery_reserve, site.battery_capacity and
	// site.battery_max_discharge. Nil when none is stored.
	siteRatedACMW      *int64
	siteReservePct     *float64
	siteCapacityWh     *float64
	siteMaxDischargeMW *int64
	// siteEvcc is the evcc of a real site: the stored site.evcc_url. Nil
	// when none is stored, and on the simulated side.
	siteEvcc *evcc.Client
	// settled is set once the first stored settings have arrived. Until
	// then the controller does not know whether the open site is a real
	// one, so it reads no supply.
	settled bool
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
	// reported is the settings last reported to the inventory as the ones
	// the controller is running with, nil before the first report.
	// reportFailing is true while reports fail, so that it is logged once.
	reported      map[string]string
	reportFailing bool
	// failing is true while ticks fail, so that an outage of the inventory
	// is logged when it starts and ends, not on every tick.
	failing bool
	// lastTickAt is when the last tick started and lastTickErr why it
	// failed, nil when it worked. mu guards them.
	lastTickAt  time.Time
	lastTickErr error

	mu sync.RWMutex
	// cfg is base with the stored settings applied.
	cfg         Config
	hasSupply   bool
	lastSupply  site.Supply
	lastReadAt  time.Time
	lastReadErr error
	// evccAsked is true once evcc has been asked. evccState is its last
	// answer, evccErr why that answer is no reading, nil when it is one,
	// and evccAt when it was asked.
	evccAsked bool
	evccState evcc.State
	evccErr   error
	evccAt    time.Time
	// lastBudget is the budget worked out from lastSupply, nil when the
	// battery is not paced.
	lastBudget *inventory.Budget
	// lastHeldMW is the limit held when lastSupply was read, nil when none
	// was.
	lastHeldMW *int64
	// lastOutside is the budget from outside that came with the last
	// snapshot, nil when none was in force. outsideMissing is true while
	// one is required and none is in force.
	lastOutside    *inventory.OutsideBudget
	outsideMissing bool
	// connectionLimitMW is the ceiling of the grid connection that came
	// with the last snapshot, zero when none is stored. limitMissing is
	// true while the supply is a meter's and no ceiling is stored, and
	// limitMissingLogged once that was logged. Only Step touches the
	// last.
	connectionLimitMW  int64
	limitMissing       bool
	limitMissingLogged bool
	// outsideLog is what has been logged about the budget from outside, so
	// that a change of state is logged once and not on every tick. Only
	// Step touches it.
	outsideLog      outsideLog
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
	if set.OutsideBudgetRequired != nil {
		cfg.OutsideBudgetRequired = *set.OutsideBudgetRequired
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
	cfg.siteSource, cfg.sitePlace = set.SiteSource, set.SitePlace
	cfg.siteRatedACMW, cfg.siteReservePct = set.SiteRatedACMW, set.SiteBatteryReservePct
	cfg.siteCapacityWh, cfg.siteMaxDischargeMW = set.SiteBatteryCapacityWh, set.SiteBatteryMaxDischargeMW
	cfg.settled = true

	s.mu.Lock()
	old := s.cfg
	if cfg.siteSource == SourceLive {
		// A real site is read at its own address and keeps its own clock.
		if u := strings.TrimSpace(set.SiteEvccURL); u != "" {
			cfg.siteEvcc = old.siteEvcc
			if cfg.siteEvcc == nil || cfg.siteEvcc.URL != u {
				c := evcc.Client{}
				if s.base.Evcc != nil {
					c = *s.base.Evcc
				}
				c.URL = u
				cfg.siteEvcc = &c
			}
		}
		if set.SiteTimeZone != "" {
			// A name this controller cannot read is treated as not stored.
			if zone, err := time.LoadLocation(set.SiteTimeZone); err == nil {
				cfg.SiteZone = zone
			}
		}
	}
	s.cfg = cfg
	changed := old.source() != cfg.source() || (cfg.siteSource == SourceLive && old.sitePlace != cfg.sitePlace)
	if old.evccURL() != cfg.evccURL() {
		// The last answer is of another address.
		s.evccAsked, s.evccState, s.evccErr, s.evccAt = false, evcc.State{}, nil, time.Time{}
	}
	if changed {
		// The last good reading is of another source: a real site does
		// not go on with the simulator's, nor a simulated one with a real
		// site's. Until the new source gives one, there is none.
		s.hasSupply, s.lastSupply, s.lastReadAt, s.lastReadErr = false, site.Supply{}, time.Time{}, nil
		s.lastBudget, s.lastHeldMW = nil, nil
	}
	s.mu.Unlock()

	if changed {
		switch cfg.source() {
		case SourceFixed:
			cfg.Logger.Printf("settings: the site is a real site with a fixed limit (%s): nothing is read, the limit is the stored site.connection_limit", cfg.sitePlace)
		case SourceEvcc:
			cfg.Logger.Printf("settings: the site is a real site read through evcc (%s)", cfg.sitePlace)
		case SourceNone:
			cfg.Logger.Printf("settings: the site is a real site of no known type (site.place %q): nothing can be read", cfg.sitePlace)
		default:
			cfg.Logger.Printf("settings: the site is a simulation: the simulator is read")
		}
	}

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

	switch {
	case cfg.OutsideBudgetRequired && !old.OutsideBudgetRequired:
		cfg.Logger.Printf("settings: a budget from outside is required: with none in force every GPU goes to its safe limit")
	case !cfg.OutsideBudgetRequired && old.OutsideBudgetRequired:
		cfg.Logger.Printf("settings: a budget from outside is not required any more: with none in force limits follow the site's own supply")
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

// What GET /status names as the source of the supply.
const (
	// SourceSimulator: the SunSpec devices of the config file, which on a
	// simulation are the simulator's.
	SourceSimulator = "simulator"
	// SourceFixed: a real site with a fixed limit. Nothing is read.
	SourceFixed = "fixed"
	// SourceEvcc: a real site whose power is read through evcc.
	SourceEvcc = "evcc"
	// SourceNone: a real site of no known type. Nothing can be read.
	SourceNone = "none"
)

// SourceLive is the site.source of a real site.
const SourceLive = "live"

// The words a failed read of a real site starts with, before a colon.
const (
	// ErrWordEvccNotSet: the site is read through evcc and none is set.
	ErrWordEvccNotSet = evcc.WordNotSet
	// ErrWordNumberMissing: neither evcc nor a setting gives a number
	// the reading needs. The error names the setting.
	ErrWordNumberMissing = "number_missing"
	// ErrWordSiteTypeUnknown: the site's site.place is none the
	// controller knows.
	ErrWordSiteTypeUnknown = "site_type_unknown"
)

// The site.place values of a real site.
const (
	_placeRack         = "rack"
	_placeRoom         = "room"
	_placeVenue        = "venue"
	_placeSolarBattery = "solar_battery"
)

// source is what the supply is read from under c.
// sourceChanges reports whether the stored settings name another source
// than the one the controller reads now.
func (c Config) sourceChanges(set inventory.Settings) bool {
	next := c
	next.siteSource, next.sitePlace = set.SiteSource, set.SitePlace
	return c.source() != next.source() || (next.siteSource == SourceLive && c.sitePlace != next.sitePlace)
}

func (c Config) source() string {
	if !c.settled {
		// Not known yet: nothing is read.
		return SourceNone
	}
	if c.siteSource != SourceLive {
		return SourceSimulator
	}
	switch c.sitePlace {
	case _placeRack, _placeRoom, _placeVenue:
		return SourceFixed
	case _placeSolarBattery:
		return SourceEvcc
	}
	// An EV charging site is not a real site: evcc cannot say when a
	// charger stops answering.
	return SourceNone
}

// readSupply is one tick's reading. A simulation reads the devices of
// the config file. A real site reads none of them. A rack, a room and a
// venue have a fixed limit, so nothing is read and the reading is a
// meter's with no other load, whose ceiling is the stored connection
// limit. A solar and battery site is read through evcc: the tick's answer
// with the stored settings laid over it. The other real sites fail. A
// failed read's error starts with one stable word and a colon.
func (s *Server) readSupply(ctx context.Context, cfg Config) (site.Supply, error) {
	switch cfg.source() {
	case SourceFixed:
		return site.Supply{Meter: true}, nil
	case SourceEvcc:
		return s.readEvcc(cfg)
	case SourceNone:
		return site.Supply{}, fmt.Errorf("%s: a real site with site.place %q: no site type that can be a real site", ErrWordSiteTypeUnknown, cfg.sitePlace)
	}
	return s.supply.ReadAll(ctx)
}

// evccClient is the evcc the loop asks under c: the stored address of a
// real site, and the config file's on the simulated side. Nil when none
// is set.
func (c Config) evccClient() *evcc.Client {
	if c.siteSource == SourceLive {
		return c.siteEvcc
	}
	if c.Evcc == nil || strings.TrimSpace(c.Evcc.URL) == "" {
		return nil
	}
	return c.Evcc
}

// evccURL is the address of evccClient, empty when none is set.
func (c Config) evccURL() string {
	if e := c.evccClient(); e != nil {
		return e.URL
	}
	return ""
}

// evccSet says whether an evcc is set under c.
func (c Config) evccSet() bool {
	return c.evccClient() != nil
}

// askEvcc asks evcc for its state, once a tick, and keeps the answer.
// With none set it does nothing.
func (s *Server) askEvcc(ctx context.Context, cfg Config) {
	if !cfg.evccSet() {
		return
	}
	state, err := cfg.evccClient().Read(ctx)
	if err == nil {
		// Stamped by the controller's clock, as every reading is.
		state.At = cfg.Now()
		err = state.Check(cfg.StaleAfter)
	}
	s.mu.Lock()
	changed := !s.evccAsked || evcc.WordOf(err) != evcc.WordOf(s.evccErr)
	s.evccAsked, s.evccState, s.evccErr, s.evccAt = true, state, err, cfg.Now()
	s.mu.Unlock()
	// Said when it changes, not on every tick: on a site that is not read
	// through evcc a failing evcc changes nothing.
	if changed && ctx.Err() == nil {
		if err != nil {
			cfg.Logger.Printf("evcc: %v", err)
		} else {
			cfg.Logger.Printf("evcc: answers, with solar and a battery, every %s", state.Interval)
		}
	}
}

// readEvcc is the reading of a real site that is read through evcc: what
// the tick's answer gave, with the numbers a person typed laid over it.
// For the battery's size evcc's number is used when evcc gives one, and
// the setting only when it gives none.
func (s *Server) readEvcc(cfg Config) (site.Supply, error) {
	if !cfg.evccSet() {
		return site.Supply{}, fmt.Errorf("%s: a real site with site.place %q is read through evcc, and no address of its evcc is stored (site.evcc_url)", ErrWordEvccNotSet, cfg.sitePlace)
	}
	if cfg.sitePlace != _placeSolarBattery {
		// An EV charging site is not read yet.
		return site.Supply{}, fmt.Errorf("%s: a real site with site.place %q is not read yet", ErrWordSiteTypeUnknown, cfg.sitePlace)
	}
	s.mu.RLock()
	state, err := s.evccState, s.evccErr
	s.mu.RUnlock()
	if err != nil {
		return site.Supply{}, err
	}
	r := state.Reading()
	missing := func(key string) (site.Supply, error) {
		return site.Supply{}, fmt.Errorf("%s: %s", ErrWordNumberMissing, key)
	}
	switch {
	case cfg.siteRatedACMW == nil || *cfg.siteRatedACMW <= 0:
		return missing("site.rated_ac")
	case cfg.siteMaxDischargeMW == nil || *cfg.siteMaxDischargeMW <= 0:
		return missing("site.battery_max_discharge")
	case cfg.siteReservePct == nil:
		return missing("site.battery_reserve")
	case r.CapacityWh <= 0 && (cfg.siteCapacityWh == nil || *cfg.siteCapacityWh <= 0):
		return missing("site.battery_capacity")
	}
	r.RatedACW = float64(*cfg.siteRatedACMW) / 1000
	r.MaxDischargeW = float64(*cfg.siteMaxDischargeMW) / 1000
	r.ReservePct = *cfg.siteReservePct
	if r.CapacityWh <= 0 {
		r.CapacityWh = *cfg.siteCapacityWh
	}
	return site.AggregateReadings([]site.Reading{r})
}

// Step runs one control tick: read the supply, read the cluster from the
// inventory, record the supply in it, plan, and record the per-GPU
// decisions. Recording the supply is also the controller's heartbeat: it
// keeps the limits handed to agents in force, so a tick that cannot reach
// the inventory renews nothing. A tick whose snapshot fails still records
// its reading.
func (s *Server) Step(ctx context.Context) error {
	cfg := s.config()
	now := cfg.Now()

	// evcc is asked on every tick, also while no real site exists: New
	// site shows what it has.
	s.askEvcc(ctx, cfg)

	if !cfg.settled {
		// The first stored settings have not arrived: the open site may
		// be a real one, which never follows the simulator. So this tick
		// reads no supply, stores no reading and plans nothing. It only
		// fetches the settings.
		callCtx, cancel := context.WithTimeout(ctx, max(2*cfg.PollInterval, _minCallTimeout))
		defer cancel()
		cluster, err := s.inv.Snapshot(callCtx)
		if err != nil {
			return fmt.Errorf("read the stored settings before the first reading: %w", err)
		}
		s.applySettings(cluster.Settings)
		return nil
	}

	sup, readErr := s.readSupply(ctx, cfg)

	// The budget of a good reading is stored with it, so it is worked out
	// before the settings are read again: a change of battery_until takes
	// effect one tick later.
	var (
		budget *inventory.Budget
		heldMW *int64
	)
	switch {
	case readErr != nil:
	case sup.Meter:
		// A grid connection has no battery to pace and no night: the
		// reading's own figure is the budget.
	case cfg.batteryUntil != nil:
		// Worked out under a held limit too: it is the site's own budget
		// on the ticks where the hold gives way to a budget from outside.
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
	if readErr == nil {
		heldMW = cfg.holdLimitMW
	}

	callCtx, cancel := context.WithTimeout(ctx, max(2*cfg.PollInterval, _minCallTimeout))
	defer cancel()

	// The cluster is read before the reading is stored, because the
	// budget from outside comes with it and the reading says which one
	// was in force. A budget so takes effect on the first tick after the
	// inventory manager received it. The settings that come with the
	// snapshot are still applied after the reading is stored.
	cluster, snapErr := s.inv.Snapshot(callCtx)
	if snapErr == nil && cfg.sourceChanges(cluster.Settings) {
		// The open site is another one than this tick read for: a real
		// site in place of a simulated one, or the other way round. What
		// was read is not the site's, so it is not stored and nothing is
		// planned from it. The next tick reads the site's own source.
		s.applySettings(cluster.Settings)
		return nil
	}

	s.mu.Lock()
	if snapErr == nil {
		s.lastOutside = cluster.OutsideBudget
		// With no snapshot, the last ceiling known stays.
		s.connectionLimitMW = 0
		if l := cluster.Settings.ConnectionLimitMW; l != nil {
			s.connectionLimitMW = *l
		}
	}
	// With no snapshot, the last budget known stays in force until its
	// end. A budget always ends: by this controller's clock too.
	if s.lastOutside != nil && !s.lastOutside.ValidUntil.After(now) {
		s.lastOutside = nil
	}
	outside := s.lastOutside
	// Required and not there: every GPU goes to its safe limit.
	missing := cfg.OutsideBudgetRequired && outside == nil
	s.outsideMissing = missing
	// A meter knows the other load, not the ceiling: that is a setting, and
	// what is available is worked out from the two here.
	sup = sup.WithConnectionLimit(s.connectionLimitMW)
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
	// The last good reading under the ceiling of now.
	activeSupply := s.lastSupply.WithConnectionLimit(s.connectionLimitMW)
	// A meter and no ceiling: what the connection can carry is not known.
	noLimit := s.hasSupply && activeSupply.Meter && activeSupply.ConnectionLimitMW <= 0
	s.limitMissing = noLimit
	// After a failed read the plan goes on with the last good reading and
	// the budget worked out from it.
	activeBudget := s.lastBudget
	held := s.lastHeldMW
	// The fleet the held total is added up over: this tick's, or the last
	// one read when this tick's snapshot failed.
	fleet := cluster
	if snapErr != nil {
		fleet = s.lastCluster
	}
	s.mu.Unlock()

	// A held limit gives way to a budget from outside it does not fit
	// under: the hold is set aside for the tick, and the normal plan runs
	// under the budget. It comes back when the budget ends or the held
	// total fits again.
	var heldTotalMW int64
	gaveWay := false
	if held != nil && outside != nil && !missing && !noLimit {
		heldTotalMW = HeldDrawMW(fleet, *held)
		if heldTotalMW > outside.BudgetMW-max(cfg.DecisionOptions.MarginMW, 0) {
			gaveWay = true
			held = nil
		}
	}

	if readErr != nil && ctx.Err() == nil {
		what := "inverter"
		if cfg.siteSource == SourceLive {
			what = "supply"
		}
		cfg.Logger.Printf("%s read failed (stale=%v): %v", what, staleSupply, readErr)
	}

	// What the reading says of the budget. Highest first: a meter with no
	// connection limit stored; a required
	// budget from outside that is missing; a budget from outside that is
	// lower than the site's own figure, or that a held limit gave way to;
	// a held limit, which hands nothing out and so has no figure; the
	// site's own. The reading always says which budget from outside was in
	// force.
	recorded := budget
	switch {
	case readErr != nil:
	case noLimit:
		recorded = &inventory.Budget{Rule: inventory.RuleConnectionLimitMissing}
	case missing:
		recorded = &inventory.Budget{Rule: inventory.RuleOutsideMissing}
	case gaveWay:
		ownMW := sup.AvailableNowMW
		if budget != nil {
			ownMW = budget.BudgetMW
		}
		recorded = underOutside(budget, min(ownMW, outside.BudgetMW))
	case held != nil:
		recorded = &inventory.Budget{Rule: inventory.RuleHeld}
	case budget != nil:
		recorded = capWithOutside(budget, budget.BudgetMW, outside)
	default:
		recorded = capWithOutside(nil, sup.AvailableNowMW, outside)
		if recorded == nil && sup.Meter {
			// A meter's reading always says its budget: the ceiling less
			// the other load.
			recorded = &inventory.Budget{BudgetMW: sup.AvailableNowMW, Rule: inventory.RuleSupply}
		}
	}

	readingID, err := s.inv.RecordSupply(callCtx, now, sup, recorded, outside, readErr)
	if err != nil {
		return fmt.Errorf("record supply reading: %w", err)
	}
	if snapErr != nil {
		return fmt.Errorf("read cluster snapshot: %w", snapErr)
	}
	s.applySettings(cluster.Settings)
	cfg = s.config()
	s.reportRunning(callCtx, cfg)
	s.logOutside(cfg, outside, missing, cluster, now)
	switch {
	case noLimit && !s.limitMissingLogged:
		cfg.Logger.Printf("connection limit missing: the device read is a meter, and no connection limit is stored (site.connection_limit); what the connection can carry is not known, so every GPU goes to its safe limit until one is stored")
		s.limitMissingLogged = true
	case !noLimit && s.limitMissingLogged:
		if activeSupply.Meter {
			cfg.Logger.Printf("connection limit stored: %d W; limits follow what it leaves after the other load", activeSupply.ConnectionLimitMW/1000)
		}
		s.limitMissingLogged = false
	}
	switch l := &s.outsideLog; {
	case gaveWay && !l.holdAside:
		cfg.Logger.Printf("outside budget %d: the held limit would come to %d W with base power, over the budget of %d W less the margin; the hold is set aside and limits follow the budget until it ends or the held total fits",
			outside.ID, heldTotalMW/1000, outside.BudgetMW/1000)
		l.holdAside = true
	case !gaveWay && l.holdAside:
		if held != nil && !missing {
			cfg.Logger.Printf("the held limit is back: every GPU is held at %d W again", *held/1000)
		}
		l.holdAside = false
	}

	// With a budget of the site's own, the plan hands out the budget where
	// it would hand out what the inverters can supply now. The margin
	// still comes off it. A held limit follows no supply.
	planSupply := activeSupply
	if activeBudget != nil && held == nil {
		planSupply.AvailableNowMW = activeBudget.BudgetMW
	}
	// The lowest number wins: a budget from outside caps what the plan
	// hands out, on every path, and never raises it.
	outsideLower := outside != nil && outside.BudgetMW < planSupply.AvailableNowMW
	if outsideLower {
		planSupply.AvailableNowMW = outside.BudgetMW
	}
	// A supply that cannot be seen sends every GPU to its safe limit
	// through the plan below, whatever else is in force.
	safe := (missing || noLimit) && !staleSupply
	holding := held != nil && !staleSupply && !safe
	// A held limit is one limit on every GPU: idle GPUs keep it. So is
	// the safe limit of a missing budget or a missing connection limit.
	idle, released, woke := s.idle.observe(cluster, cfg, now, !holding && !safe)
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
	if safe {
		available := max(planSupply.AvailableNowMW-max(cfg.DecisionOptions.MarginMW, 0), 0)
		reason := decision.ReasonOutsideMissing
		if noLimit {
			reason = decision.ReasonConnectionLimitMissing
		}
		decisions = decision.Safe(cluster, cfg.DecisionOptions.SafeLimitMW, available, reason, now)
	} else if holding {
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
	// The reason of a decision says which figure it was made on: the
	// budget from outside when that was the lower one, otherwise the
	// site's own rule when the battery is paced.
	why := ""
	switch {
	case safe || holding:
	case outsideLower || gaveWay:
		why = decision.ReasonOutsideBudget
	case activeBudget != nil && (activeBudget.Rule == inventory.RuleBatteryPaced || activeBudget.Rule == inventory.RuleNightSaving):
		why = activeBudget.Rule
	}
	if why != "" {
		for i := range decisions {
			// A decision made because a GPU is idle, or woke, keeps
			// saying so.
			if r := decisions[i].Reason; r == decision.ReasonIdleRelease || r == decision.ReasonIdleWake {
				continue
			}
			if !decisions[i].Stale {
				decisions[i].Reason = why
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

// outsideLog is what Step has logged about the budget from outside.
type outsideLog struct {
	// id is the budget last logged as received, zero when none is in
	// force. met and below say whether it was logged as met, and as below
	// the lowest compute can go.
	id         int64
	met, below bool
	// missing is true once a required budget was logged as missing.
	missing bool
	// holdAside is true once a held limit was logged as set aside for
	// the budget.
	holdAside bool
}

// logOutside logs a change of state of the budget from outside, once:
// received, met, ended, missing. cluster is this tick's snapshot: a budget
// is met when base power plus the limits the GPUs enforce is at or under
// it.
func (s *Server) logOutside(cfg Config, outside *inventory.OutsideBudget, missing bool, cluster inventory.ClusterSnapshot, now time.Time) {
	l := &s.outsideLog
	switch {
	case outside != nil && outside.ID != l.id:
		from := ""
		if outside.Source != "" {
			from = fmt.Sprintf(" from %q", outside.Source)
		}
		cfg.Logger.Printf("outside budget %d received%s: compute may use %d W until %s; the lowest number wins, so it only ever lowers the limits",
			outside.ID, from, outside.BudgetMW/1000, outside.ValidUntil.UTC().Format(time.RFC3339))
		*l = outsideLog{id: outside.ID}
	case outside == nil && l.id != 0:
		after := "limits follow the site's own supply again"
		if missing {
			after = "one is required, so every GPU goes to its safe limit"
		}
		cfg.Logger.Printf("outside budget %d ended: %s", l.id, after)
		*l = outsideLog{missing: missing}
	case missing && !l.missing:
		cfg.Logger.Printf("outside budget missing: one is required (controller.outside_budget_required) and none is in force; every GPU goes to its safe limit until one arrives")
		l.missing = true
	case !missing:
		l.missing = false
	}
	if outside == nil || l.met {
		return
	}
	limitMW := EnforcedLimitMW(cluster)
	switch lowestMW := LowestDrawMW(cluster); {
	case limitMW <= outside.BudgetMW:
		cfg.Logger.Printf("outside budget %d met: base power plus the limits the GPUs enforce is %d W, %s after it was received",
			outside.ID, limitMW/1000, max(now.Sub(outside.ReceivedAt), 0).Round(100*time.Millisecond))
		l.met = true
	case outside.BudgetMW < lowestMW && !l.below:
		cfg.Logger.Printf("outside budget %d is below the lowest compute can go, %d W: every GPU goes to its lowest limit, and nothing is switched off",
			outside.ID, lowestMW/1000)
		l.below = true
	}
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
	started := s.base.Now()
	err := s.Step(ctx)
	s.mu.Lock()
	s.lastTickAt, s.lastTickErr = started, err
	s.mu.Unlock()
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
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(s.Status())
}

// LoopStatus is one loop in the "sites" of GET /status.
type LoopStatus struct {
	// SiteID is the real site the loop is for.
	SiteID int64 `json:"site_id"`
	// Source is what the site's supply is read from.
	Source string `json:"source"`
	// HasSupply is true once a read worked, and Stale while the last good
	// one is older than controller.supply_stale_after.
	HasSupply bool `json:"has_supply"`
	Stale     bool `json:"stale"`
	// LastReadAt is when the last good reading was taken.
	LastReadAt *time.Time `json:"last_read_at,omitempty"`
	// LastReadError is why the last read failed, empty when it worked,
	// and Word the word it starts with.
	LastReadError string `json:"last_read_error"`
	Word          string `json:"word,omitempty"`
	// LastTickAt is when the loop's last tick started, and LastTickError
	// why it failed, empty when it worked.
	LastTickAt    *time.Time `json:"last_tick_at,omitempty"`
	LastTickError string     `json:"last_tick_error,omitempty"`
}

// Loop is the loop's line in the "sites" of GET /status.
func (s *Server) Loop(siteID int64) LoopStatus {
	cfg := s.config()
	now := cfg.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := LoopStatus{
		SiteID: siteID, Source: cfg.source(), HasSupply: s.hasSupply,
		Stale: !s.hasSupply || now.Sub(s.lastReadAt) > cfg.StaleAfter,
	}
	if s.hasSupply {
		at := s.lastReadAt.UTC()
		out.LastReadAt = &at
	}
	if s.lastReadErr != nil {
		out.LastReadError = s.lastReadErr.Error()
		out.Word, _, _ = strings.Cut(out.LastReadError, ":")
	}
	if !s.lastTickAt.IsZero() {
		at := s.lastTickAt.UTC()
		out.LastTickAt = &at
	}
	if s.lastTickErr != nil {
		out.LastTickError = s.lastTickErr.Error()
	}
	return out
}

// Status is the loop's GET /status.
func (s *Server) Status() map[string]any {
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
	outside, outsideMissing := s.lastOutside, s.outsideMissing
	limitMissing := s.limitMissing
	evccAsked, evccState, evccErr, evccAt := s.evccAsked, s.evccState, s.evccErr, s.evccAt
	lastTickAt := s.lastTickAt
	s.mu.RUnlock()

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

		"outside_budget_required": cfg.OutsideBudgetRequired,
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
		// What the supply is read from: the simulator, a fixed limit that
		// needs no reading, evcc, or nothing.
		"source":           cfg.source(),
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
	// When the last good reading was taken.
	if hasSupply {
		out["last_read_at"] = lastReadAt.UTC().Format(time.RFC3339Nano)
	}
	// When the loop's last tick started.
	if !lastTickAt.IsZero() {
		out["last_tick_at"] = lastTickAt.UTC().Format(time.RFC3339Nano)
	}
	out["evcc"] = evccStatus(cfg.evccURL(), evccAsked, evccState, evccErr, evccAt)
	// Only while the battery is paced: the budget worked out from the
	// supply above. It is the site's own: a budget from outside is a cap
	// on top of it.
	if budget != nil {
		out["budget"] = budget
	}
	// Only while one is in force: the budget from outside.
	if outside != nil && outside.ValidUntil.After(now) {
		out["outside_budget"] = outside
	}
	if outsideMissing {
		out["outside_budget_missing"] = true
	}
	// Only while the supply is a meter's and no connection limit is
	// stored: every GPU is at its safe limit.
	if limitMissing {
		out["connection_limit_missing"] = true
	}
	return out
}

// evccStatus is the "evcc" of GET /status: whether an address of evcc is
// set and which, whether the last read worked and its word if not, when
// it was taken, evcc's interval, and the numbers evcc gave. The load is
// not among them: it is worked out. The address is the config file's
// evcc.url on the simulated side, and the stored site.evcc_url of a real
// site.
func evccStatus(url string, asked bool, state evcc.State, err error, at time.Time) map[string]any {
	set := url != ""
	out := map[string]any{"url_set": set}
	if set {
		out["url"] = url
	}
	if !set || !asked {
		return out
	}
	out["ok"] = err == nil
	out["read_at"] = at.UTC().Format(time.RFC3339Nano)
	if err != nil {
		out["word"] = evcc.WordOf(err)
		out["error"] = err.Error()
	}
	if state.Interval > 0 {
		out["interval_seconds"] = state.Interval.Seconds()
	}
	// Whether evcc has each, where it answered at all.
	if state.Interval > 0 || state.DeviceFailed {
		out["device_failed"] = state.DeviceFailed
		out["has_solar"] = state.HasSolar
		out["has_battery"] = state.HasBattery
	}
	if state.HasSolar {
		out["pv_w"] = state.PVW
	}
	if state.HasBattery {
		out["battery_w"] = state.BatteryW
		out["soc_pct"] = state.SoCPct
		// Only when evcc gives a size for every battery.
		if state.CapacityWh > 0 {
			out["capacity_wh"] = state.CapacityWh
		}
	}
	return out
}
