// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package nodeagent

import (
	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// applySettings puts the settings the inventory manager sent over the
// configuration the agent was started with. A setting that is not sent, or
// no longer sent, has the start-up value. It returns true if the limit mode
// changed, in which case the agent must register again: the inventory
// manager keeps recommendations for a node by the mode it registered with.
//
// An inventory manager that sends no settings changes nothing.
func (a *Agent) applySettings(set *inventoryv1.AgentSettings) (modeChanged bool) {
	if set == nil {
		return false
	}

	if d := set.GetReportInterval().AsDuration(); d > 0 && d != a.reportInterval {
		a.cfg.Logf("settings: reporting every %s, was %s", d, a.reportInterval)
		a.reportInterval = d
	}

	rediscover := a.base.RediscoverInterval
	if d := set.GetRediscoverInterval().AsDuration(); d > 0 {
		rediscover = d
	}
	if rediscover != a.cfg.RediscoverInterval {
		a.cfg.Logf("settings: looking for changes every %s, was %s", rediscover, a.cfg.RediscoverInterval)
		a.cfg.RediscoverInterval = rediscover
	}

	timeout := a.base.CallTimeout
	if d := set.GetCallTimeout().AsDuration(); d > 0 {
		timeout = d
	}
	if timeout != a.cfg.CallTimeout {
		a.cfg.Logf("settings: call timeout %s, was %s", timeout, a.cfg.CallTimeout)
		a.cfg.CallTimeout = timeout
	}

	if a.power != nil {
		poll := a.base.NodePowerInterval
		if d := set.GetBasePowerPollInterval().AsDuration(); d > 0 {
			poll = d
		}
		if poll != a.cfg.NodePowerInterval {
			a.cfg.Logf("settings: reading the BMC every %s, was %s", poll, a.cfg.NodePowerInterval)
			a.cfg.NodePowerInterval = poll
			a.power.setInterval(poll)
		}
	}

	if safe := set.GetSafeLimitMw(); safe != a.siteSafeMW {
		if safe > 0 {
			a.cfg.Logf("settings: the site's safe limit is %s", watts(safe))
		} else {
			a.cfg.Logf("settings: no site safe limit; each GPU has its own")
		}
		a.siteSafeMW = safe
	}

	mode := a.base.LimitMode
	switch set.GetLimitMode() {
	case inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS:
		mode = ModeAutonomous
	case inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND:
		mode = ModeRecommend
	case inventoryv1.LimitMode_LIMIT_MODE_RESTORE:
		mode = ModeRestore
	case inventoryv1.LimitMode_LIMIT_MODE_UNSPECIFIED:
	}
	if mode != ModeRecommend && a.setter == nil {
		if !a.modeRefused {
			a.modeRefused = true
			a.cfg.Logf("settings: asked for %s mode, but this agent has no way to set limits (it was started without -nvml); staying in %s mode",
				mode, ModeRecommend)
		}
		mode = ModeRecommend
	} else {
		a.modeRefused = false
	}
	if mode == a.cfg.LimitMode {
		return false
	}
	a.cfg.Logf("settings: limit mode %s, was %s", mode, a.cfg.LimitMode)
	a.cfg.LimitMode = mode
	// What was logged about limits was logged for the other mode, and a
	// set that failed there is no longer being tried. Every GPU is put
	// back anew each time the agent enters restore mode.
	clear(a.noted)
	clear(a.limitErr)
	clear(a.restored)
	return true
}
