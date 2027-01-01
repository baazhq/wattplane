// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"context"
	"maps"
	"strconv"
	"time"

	"github.com/baazhq/wattplane/internal/inventory"
)

// The keys of the controller's settings, as the inventory manager names
// them.
const (
	_keyPollInterval          = "controller.poll_interval"
	_keySupplyStaleAfter      = "controller.supply_stale_after"
	_keyInverterTimeout       = "controller.inverter_timeout"
	_keyRaiseCooldown         = "controller.raise_cooldown"
	_keyMargin                = "controller.margin"
	_keyMinRaise              = "controller.min_raise"
	_keyBatteryUntil          = "controller.battery_until"
	_keyHoldLimit             = "controller.hold_limit"
	_keyReserveMargin         = "controller.reserve_margin"
	_keyReadyBy               = "controller.ready_by"
	_keyNightAllowance        = "controller.night_allowance"
	_keyIdleRelease           = "controller.idle_release"
	_keyIdleBelow             = "controller.idle_below"
	_keyIdleAfter             = "controller.idle_after"
	_keyOutsideBudgetRequired = "controller.outside_budget_required"
)

// runningSettings returns the value of every controller setting as cfg has
// it, by key, written the way the settings are stored. The connection
// limit of a site on a grid connection (site.connection_limit) is not
// among them: the controller has no value of its own for it, so the one it
// runs with is always the one stored. A setting with no
// value in force, such as a limit to hold when none is held, is left out.
// inverterTimeout is the timeout stored in the settings, zero if none is.
func runningSettings(cfg Config, inverterTimeout time.Duration) map[string]string {
	onOff := func(on bool) string {
		if on {
			return "on"
		}
		return "off"
	}
	number := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	watts := func(mw int64) string { return number(float64(mw) / 1000) }

	out := map[string]string{
		_keyPollInterval:          cfg.PollInterval.String(),
		_keySupplyStaleAfter:      cfg.StaleAfter.String(),
		_keyRaiseCooldown:         cfg.DecisionOptions.RaiseCooldown.String(),
		_keyMargin:                watts(cfg.DecisionOptions.MarginMW),
		_keyMinRaise:              watts(cfg.DecisionOptions.MinRaiseMW),
		_keyReserveMargin:         number(cfg.ReserveMarginPct),
		_keyNightAllowance:        number(cfg.NightAllowancePct),
		_keyIdleRelease:           onOff(cfg.IdleRelease),
		_keyIdleBelow:             number(cfg.IdleBelowPct),
		_keyIdleAfter:             cfg.IdleAfter.String(),
		_keyOutsideBudgetRequired: onOff(cfg.OutsideBudgetRequired),
	}
	if inverterTimeout <= 0 {
		inverterTimeout = cfg.InverterTimeout
	}
	if inverterTimeout > 0 {
		out[_keyInverterTimeout] = inverterTimeout.String()
	}
	if cfg.batteryUntil != nil {
		out[_keyBatteryUntil] = cfg.batteryUntil.String()
	}
	if cfg.readyBy != nil {
		out[_keyReadyBy] = cfg.readyBy.String()
	}
	if cfg.holdLimitMW != nil {
		out[_keyHoldLimit] = watts(*cfg.holdLimitMW)
	}
	return out
}

// reportRunning tells the inventory the settings the controller is running
// with, if they are not the ones it last told it: on the first tick that
// reaches the inventory, and after every change. A report that fails is
// made again on the next tick. Only Step calls it.
func (s *Server) reportRunning(ctx context.Context, cfg Config) {
	reporter, ok := s.inv.(inventory.RunningSettingsReporter)
	if !ok {
		return
	}
	values := runningSettings(cfg, s.inverterTimeout)
	if s.reported != nil && maps.Equal(values, s.reported) {
		return
	}
	if err := reporter.ReportRunningSettings(ctx, values); err != nil {
		if !s.reportFailing {
			s.reportFailing = true
			cfg.Logger.Printf("settings: the inventory did not take the values the controller is running with: %v; trying again every tick. The console shows the last ones it has", err)
		}
		return
	}
	s.reportFailing = false
	s.reported = values
}
