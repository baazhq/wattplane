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
