// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"fmt"
	"math"
	"time"

	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

const (
	// _minHoursLeft is the least time the battery's energy is spread
	// over. Close to the end of the night the hours left go to zero, and
	// the share would go to the battery's whole discharge power.
	_minHoursLeft = 0.5
	// _shareStepMW is what the battery share is rounded down to: 10 W.
	_shareStepMW = 10_000
)

// TimeOfDay is a time on a 24-hour clock, to the minute.
type TimeOfDay struct {
	Hour, Minute int
}

// ParseTimeOfDay reads a time of day written HH:MM.
func ParseTimeOfDay(s string) (TimeOfDay, error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return TimeOfDay{}, fmt.Errorf("%q is not a time of day such as \"07:30\"", s)
	}
	return TimeOfDay{Hour: t.Hour(), Minute: t.Minute()}, nil
}

func (t TimeOfDay) String() string {
	return fmt.Sprintf("%02d:%02d", t.Hour, t.Minute)
}

// HoursUntil returns the hours from at to the next time the clock of at's
// time zone shows t. At that very time, the next one is a day away.
func (t TimeOfDay) HoursUntil(at time.Time) float64 {
	y, m, d := at.Date()
	next := time.Date(y, m, d, t.Hour, t.Minute, 0, 0, at.Location())
	if !next.After(at) {
		next = time.Date(y, m, d+1, t.Hour, t.Minute, 0, 0, at.Location())
	}
	return next.Sub(at).Hours()
}

// UsableWh is the energy the plan may spend: what the batteries hold above
// their reserve and marginPct points of charge more, summed over the
// inverters. A battery below that floor counts as zero, not as a debt.
func UsableWh(supply site.Supply, marginPct float64) float64 {
	var usableWh float64
	for _, r := range supply.Inverters {
		usableWh += r.CapacityWh * max(r.SoCPct-r.ReservePct-marginPct, 0) / 100
	}
	return usableWh
}

// PaceBattery works out what the site can hand out when the energy the
// batteries hold above their reserve and the margin has to last until the
// clock at the site shows until. at is the time at the site, in the site's
// time zone. marginPct is how many points of charge above the reserve the
// plan leaves in the batteries.
//
// The battery's share is its usable energy spread over the hours left,
// never over less than half an hour, and at most the inverters' discharge
// power. The budget is the PV plus that share, and at most the inverters'
// AC rating. Nothing is corrected for what the inverters and the batteries
// lose: the plan is made again on every reading, and the margin is what
// keeps it clear of the reserve.
func PaceBattery(supply site.Supply, until TimeOfDay, marginPct float64, at time.Time) inventory.Budget {
	usableWh := UsableWh(supply, marginPct)
	hours := math.Max(until.HoursUntil(at), _minHoursLeft)

	b := inventory.Budget{UsableWh: usableWh, Rule: inventory.RuleSupply}
	maxDischargeMW := max(supply.MaxDischargeMW, 0)
	shareMW := usableWh / hours * 1000
	if shareMW < float64(maxDischargeMW) {
		b.Rule = inventory.RuleBatteryPaced
		b.BatteryShareMW = int64(shareMW) / _shareStepMW * _shareStepMW
	} else {
		b.BatteryShareMW = maxDischargeMW / _shareStepMW * _shareStepMW
	}
	b.BudgetMW = max(min(supply.RatedACMW, supply.PVMW+b.BatteryShareMW), 0)
	return b
}

const (
	// _minHoursToReady is the least time the day's surplus, or the day's
	// shortfall, is spread over. Close to the time to be ready by, the
	// hours left go to zero.
	_minHoursToReady = 0.25
	// _handoverHours is the time from Until over which the day's saving
	// for the coming night is phased in.
	_handoverHours = 1.0
	// _catchUpHours is the time a night that started short is given to
	// save what it is short of.
	_catchUpHours = 0.25
	// _maxNightShare is the most of the batteries' full usable energy a
	// night may ask for: a need the batteries cannot hold would keep the
	// plan saving all day.
	_maxNightShare = 0.9
)

// Pacing is what the controller paces the batteries with.
type Pacing struct {
	// Until is the time from which the sun alone carries the fleet's full
	// draw: the end of the night.
	Until TimeOfDay
	// ReadyBy is the time by which the batteries should hold the energy
	// for the coming night. Nil means there is no rule for the day: the
	// budget is PaceBattery's.
	ReadyBy *TimeOfDay
	// MarginPct is how many points of charge above the reserve the plan
	// leaves in the batteries.
	MarginPct float64
	// AllowancePct is extra energy counted for the night, in percent.
	AllowancePct float64
	// LowestDrawMW is what the fleet draws at its lowest: every live
	// node's base power plus the lowest limit of every GPU on a live node.
	LowestDrawMW int64
}

// LowestDrawMW is what the fleet draws at its lowest: the base power of
// every live node plus the lowest limit of every GPU on one. They are the
// nodes and GPUs the plan hands power to.
func LowestDrawMW(cluster inventory.ClusterSnapshot) int64 {
	var mw int64
	for _, n := range cluster.Nodes {
		if n.Status == inventory.NodeStale {
			continue
		}
		mw += n.BasePowerMW
		for _, g := range n.GPUs {
			mw += g.MinLimitMW
		}
	}
	return mw
}

// EnforcedLimitMW is what compute is limited to now: the base power of
// every node plus the limit each of its GPUs enforces, by its latest
// sample. A stale node counts with the limits it last reported. A budget
// from outside is met when this is at or under it.
func EnforcedLimitMW(cluster inventory.ClusterSnapshot) int64 {
	var mw int64
	for _, n := range cluster.Nodes {
		mw += n.BasePowerMW
		for _, g := range n.GPUs {
			mw += g.EnforcedLimitMW
		}
	}
	return mw
}

// capWithOutside puts a budget from outside over what the site's own
// supply allows. ownMW is what the plan would hand out without it, and own
// the site's own budget that figure came from, nil when the battery is not
// paced. It returns the budget of the tick: own itself, when there is no
// budget from outside or it is not the lower figure, and otherwise a
// budget of that many milliwatts under RuleOutside. The lowest number
// wins: the budget from outside never raises what is handed out.
func capWithOutside(own *inventory.Budget, ownMW int64, outside *inventory.OutsideBudget) *inventory.Budget {
	if outside == nil || outside.BudgetMW >= ownMW {
		return own
	}
	return underOutside(own, outside.BudgetMW)
}

// underOutside is the budget of a tick that a budget from outside decides:
// budgetMW under RuleOutside, with what the site's own budget own, nil
// when the battery is not paced, says of the battery.
func underOutside(own *inventory.Budget, budgetMW int64) *inventory.Budget {
	b := inventory.Budget{BudgetMW: budgetMW, Rule: inventory.RuleOutside}
	if own != nil {
		b.UsableWh, b.BatteryShareMW, b.NightNeedWh, b.SiteRule = own.UsableWh, own.BatteryShareMW, own.NightNeedWh, own.Rule
	}
	return &b
}

// HeldDrawMW is what compute is limited to when every GPU is held at
// holdMW: the base power of every live node plus the held limit of every
// GPU on one, fitted into the range the GPU accepts. A held limit gives
// way to a budget from outside that this total, plus the margin, is over.
func HeldDrawMW(cluster inventory.ClusterSnapshot, holdMW int64) int64 {
	var mw int64
	for _, n := range cluster.Nodes {
		if n.Status == inventory.NodeStale {
			continue
		}
		mw += n.BasePowerMW
		for _, g := range n.GPUs {
			held := max(holdMW, g.MinLimitMW)
			if g.MaxLimitMW > 0 {
				held = min(held, g.MaxLimitMW)
			}
			mw += held
		}
	}
	return mw
}

// PaceDayAndNight works out the budget of one tick when the batteries are
// paced. With no ReadyBy it is PaceBattery. With one, the day gets a rule
// too: the batteries should hold the night's energy by then.
//
// The night need is the fleet's lowest draw times the hours the night still
// has to cover, plus the allowance, and never more than 90% of what the
// batteries can hold above their reserve and the margin.
//
//  1. By day, from Until to ReadyBy, the night runs from ReadyBy to the next
//     Until. The budget is the PV plus (usable energy - night need) spread
//     over the hours to ReadyBy, never over less than a quarter hour. That
//     term is at most the inverters' discharge power, and above zero it is
//     rounded down to 10 W. Below zero it is the part of the sun left for
//     the batteries, and it is phased in over the first hour after Until:
//     the night hands over to the day with the batteries near their floor,
//     and the whole shortfall at once would cut the GPUs while the sun is
//     rising past it.
//  2. From ReadyBy to Until the night is the hours left to Until. With the
//     night's energy in the batteries the budget is PaceBattery's. With
//     less, it is the PV plus the usable energy spread over the hours left,
//     less the shortfall spread over a quarter hour.
//  3. Either way the budget is at least the fleet's lowest draw and at most
//     the inverters' AC rating.
//
// The rule's name is night_saving whenever the usable energy is below the
// night need; otherwise battery_paced when the battery's part is below the
// inverters' discharge power, and supply when it is all of it.
func PaceDayAndNight(supply site.Supply, p Pacing, at time.Time) inventory.Budget {
	paced := PaceBattery(supply, p.Until, p.MarginPct, at)
	if p.ReadyBy == nil {
		return paced
	}
	untilMin, readyMin := p.Until.minutes(), p.ReadyBy.minutes()
	if readyMin <= untilMin {
		// No day between the two times. The inventory manager refuses
		// such a pair; one that got through is treated as not stored.
		return paced
	}

	var fullWh float64
	for _, r := range supply.Inverters {
		fullWh += r.CapacityWh * max(100-r.ReservePct-p.MarginPct, 0) / 100
	}
	usableWh := paced.UsableWh
	lowestW := float64(max(p.LowestDrawMW, 0)) / 1000
	maxDischargeMW := float64(max(supply.MaxDischargeMW, 0))

	clock := float64(at.Hour()*60+at.Minute()) + float64(at.Second())/60
	byDay := clock >= float64(untilMin) && clock < float64(readyMin)
	nightHours := max(p.Until.HoursUntil(at), _minHoursLeft)
	if byDay {
		nightHours = 24 - float64(readyMin-untilMin)/60
	}
	needWh := min(lowestW*nightHours*(1+max(p.AllowancePct, 0)/100), _maxNightShare*fullWh)

	// The battery's part of the budget, in milliwatts. Below zero it is
	// taken off the PV.
	var shareMW float64
	switch {
	case byDay:
		hours := max(p.ReadyBy.HoursUntil(at), _minHoursToReady)
		shareMW = min((usableWh-needWh)/hours*1000, maxDischargeMW)
		if shareMW > 0 {
			shareMW = float64(int64(shareMW) / _shareStepMW * _shareStepMW)
		} else {
			// The night ends with its energy spent, so the day starts
			// with its largest shortfall while the sun is still low. Taken
			// at once, the saving would send GPUs the night just raised
			// to their lowest limit for the minutes the sun needs to pass
			// it. It is phased in instead; what is not saved in that hour
			// is spread over the hours that follow.
			shareMW *= min((clock-float64(untilMin))/60/_handoverHours, 1)
		}
	case usableWh >= needWh:
		shareMW = float64(paced.BatteryShareMW)
	default:
		shareMW = (usableWh/nightHours - (needWh-usableWh)/_catchUpHours) * 1000
	}

	b := inventory.Budget{UsableWh: usableWh, NightNeedWh: &needWh, Rule: inventory.RuleSupply}
	switch {
	case usableWh < needWh:
		b.Rule = inventory.RuleNightSaving
	case shareMW < maxDischargeMW:
		b.Rule = inventory.RuleBatteryPaced
	}
	b.BatteryShareMW = max(int64(math.Round(shareMW)), 0)
	budgetMW := supply.PVMW + int64(math.Round(shareMW))
	b.BudgetMW = max(min(supply.RatedACMW, max(budgetMW, p.LowestDrawMW)), 0)
	return b
}

// minutes is the time of day in minutes since midnight.
func (t TimeOfDay) minutes() int {
	return t.Hour*60 + t.Minute
}
