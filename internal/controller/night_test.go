// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package controller

import (
	"math"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/inventory"
	"github.com/baazhq/wattplane/internal/site"
)

// usableSupply is oneInverter with the charge that leaves usableWh above a
// reserve of 10 and a margin of 10: the 32,000 Wh battery holds 25,600 Wh
// that way when full.
func usableSupply(pvW, usableWh float64) site.Supply {
	return oneInverter(pvW, 20+usableWh/320)
}

func TestWithNoReadyByEveryBudgetIsPaceBatterys(t *testing.T) {
	until := TimeOfDay{Hour: 7, Minute: 30}
	for _, marginPct := range []float64{0, 10} {
		for _, at := range []time.Time{atSite(7, 30), atSite(10, 30), atSite(14, 30), atSite(17, 0), atSite(24, 0), atSite(24+6, 30), atSite(24+7, 20)} {
			for _, pvW := range []float64{0, 700, 2400, 6000} {
				for _, chargePct := range []float64{4, 10, 15, 20, 60, 100} {
					sup := oneInverter(pvW, chargePct)
					want := PaceBattery(sup, until, marginPct, at)
					got := PaceDayAndNight(sup, Pacing{Until: until, MarginPct: marginPct, AllowancePct: 10, LowestDrawMW: 1_300_000}, at)
					if got != want {
						t.Errorf("margin %v, %s, PV %v W, charge %v%%:\n got %+v\nwant %+v", marginPct, at.Format("15:04"), pvW, chargePct, got, want)
					}
				}
			}
		}
	}
}

func TestReadyForTheNight(t *testing.T) {
	// A lowest draw of 1,300 W, the night ending at 07:30, ready by 14:30,
	// an allowance of 10, one 32 kWh battery with a reserve of 10 and a
	// margin of 10. The full usable energy is 25.6 kWh. By day the night
	// is the 17 hours from 14:30 to 07:30: 1,300 x 17 x 1.1 = 24.31 kWh,
	// held to 90% of 25.6 kWh, 23.04 kWh.
	p := Pacing{
		Until: TimeOfDay{Hour: 7, Minute: 30}, ReadyBy: &TimeOfDay{Hour: 14, Minute: 30},
		MarginPct: 10, AllowancePct: 10, LowestDrawMW: 1_300_000,
	}
	for _, tt := range []struct {
		name       string
		at         time.Time
		usableWh   float64
		pvW        float64
		needWh     float64
		wantBudget int64
		wantShare  int64
		wantRule   string
	}{
		// 12 kWh short with 4 hours to go: 3,000 W of the sun are left
		// for the battery.
		{"by day, short, strong sun", atSite(10, 30), 11040, 5000, 23040, 2_000_000, 0, inventory.RuleNightSaving},
		// The same with 3,000 W of sun leaves nothing: the fleet's lowest
		// draw.
		{"by day, short, weak sun", atSite(10, 30), 11040, 3000, 23040, 1_300_000, 0, inventory.RuleNightSaving},
		// 2 kWh more than the night needs, over 4 hours: 500 W on top of
		// the sun.
		{"by day, more than the night needs", atSite(10, 30), 25040, 2000, 23040, 2_500_000, 500_000, inventory.RuleBatteryPaced},
		// At 15:30 the night has 16 hours left and needs 22.88 kWh. With
		// 22 kWh: 1,375 W, less the 880 Wh short over a quarter hour,
		// 3,520 W.
		{"at night, short, with sun", atSite(15, 30), 22000, 4000, 22880, 1_855_000, 0, inventory.RuleNightSaving},
		// At 18:00, 13.5 hours left: 19.305 kWh. With 18 kWh and no sun
		// the sum is below zero: the lowest draw.
		{"at night, short, no sun", atSite(18, 0), 18000, 0, 19305, 1_300_000, 0, inventory.RuleNightSaving},
		// With 20 kWh the night is covered: PaceBattery's 20,000 / 13.5 =
		// 1,481 W, 1,480 W.
		{"at night, covered", atSite(18, 0), 20000, 0, 19305, 1_480_000, 1_480_000, inventory.RuleBatteryPaced},
	} {
		got := PaceDayAndNight(usableSupply(tt.pvW, tt.usableWh), p, tt.at)
		if got.BudgetMW != tt.wantBudget || got.BatteryShareMW != tt.wantShare || got.Rule != tt.wantRule ||
			math.Abs(got.UsableWh-tt.usableWh) > 1e-6 || got.NightNeedWh == nil || math.Abs(*got.NightNeedWh-tt.needWh) > 1e-6 {
			need := math.NaN()
			if got.NightNeedWh != nil {
				need = *got.NightNeedWh
			}
			t.Errorf("%s: budget %d mW, share %d mW, rule %s, usable %v Wh, night need %v Wh; want %d, %d, %s, %v, %v",
				tt.name, got.BudgetMW, got.BatteryShareMW, got.Rule, got.UsableWh, need,
				tt.wantBudget, tt.wantShare, tt.wantRule, tt.usableWh, tt.needWh)
		}
	}
}

func TestReadyForTheNightAtItsEdges(t *testing.T) {
	p := Pacing{
		Until: TimeOfDay{Hour: 7, Minute: 30}, ReadyBy: &TimeOfDay{Hour: 14, Minute: 30},
		MarginPct: 10, AllowancePct: 10, LowestDrawMW: 1_300_000,
	}
	budget := func(at time.Time, usableWh, pvW float64) inventory.Budget {
		return PaceDayAndNight(usableSupply(pvW, usableWh), p, at)
	}

	// The day starts at battery_until itself and ends at ready_by itself.
	// At 07:30 the night need is the day's, 23.04 kWh; a minute earlier
	// it is the half hour PaceBattery never goes below: 1,300 x 0.5 x 1.1.
	if b := budget(atSite(7, 30), 3200, 4000); math.Abs(*b.NightNeedWh-23040) > 1e-6 || b.Rule != inventory.RuleNightSaving {
		t.Errorf("at battery_until: %+v, need %v", b, *b.NightNeedWh)
	}
	if b := budget(atSite(7, 29), 3200, 4000); math.Abs(*b.NightNeedWh-715) > 1e-6 || b.Rule != inventory.RuleSupply {
		t.Errorf("a minute before battery_until: %+v, need %v", b, *b.NightNeedWh)
	}
	// At 14:30 the night has begun: 17 hours left, 24.31 kWh, held to
	// 23.04 kWh.
	if b := budget(atSite(14, 30), 25600, 0); math.Abs(*b.NightNeedWh-23040) > 1e-6 || b.Rule != inventory.RuleBatteryPaced || b.BudgetMW != 1_500_000 {
		t.Errorf("at ready_by: %+v, need %v", b, *b.NightNeedWh)
	}

	// Five minutes before ready_by the surplus is spread over a quarter
	// hour, not over five minutes: 2,560 Wh / 0.25 h is 10,240 W, held to
	// the battery's 5,000 W, and the sum to the inverter's 5,000 W. All of
	// the discharge power counted is the rule "supply".
	if b := budget(atSite(14, 25), 25600, 1000); b.BudgetMW != 5_000_000 || b.BatteryShareMW != 5_000_000 || b.Rule != inventory.RuleSupply {
		t.Errorf("five minutes before ready_by, full: %+v", b)
	}
	// A surplus is rounded down to 10 W: 2,000 Wh over 4 hours less a
	// little is 496 W, 490 W.
	if b := budget(atSite(10, 30), 25024, 0); b.BatteryShareMW != 490_000 || b.BudgetMW != 1_300_000 {
		t.Errorf("rounding: %+v", b)
	}
	// The budget is never below the lowest draw, also where PaceBattery's
	// is: 400 Wh over 2 hours is 200 W.
	if b := budget(atSite(24+5, 30), 2000, 0); b.BudgetMW != 1_300_000 || b.Rule != inventory.RuleNightSaving {
		t.Errorf("end of the night, short: %+v", b)
	}

	// A ready_by that is not after battery_until is treated as not stored.
	bad := p
	bad.ReadyBy = &TimeOfDay{Hour: 7, Minute: 30}
	sup := usableSupply(4000, 3200)
	if got, want := PaceDayAndNight(sup, bad, atSite(10, 30)), PaceBattery(sup, p.Until, 10, atSite(10, 30)); got != want {
		t.Errorf("ready_by at battery_until:\n got %+v\nwant %+v", got, want)
	}
}

func TestLowestDrawCountsLiveNodes(t *testing.T) {
	cluster := inventory.ClusterSnapshot{Nodes: []inventory.Node{
		{Status: inventory.NodeLive, BasePowerMW: 250_000, GPUs: []inventory.GPU{{MinLimitMW: 100_000}, {MinLimitMW: 100_000}}},
		{Status: inventory.NodeLive, BasePowerMW: 300_000, GPUs: []inventory.GPU{{MinLimitMW: 150_000}}},
		{Status: inventory.NodeStale, BasePowerMW: 999_000, GPUs: []inventory.GPU{{MinLimitMW: 999_000}}},
	}}
	if got := LowestDrawMW(cluster); got != 900_000 {
		t.Errorf("lowest draw %d mW, want 900,000", got)
	}
}

// The night ends with its energy spent, so the day starts 22.5 kWh short.
// That shortfall over the seven hours to 14:30 is more than the morning's
// sun can spare, and taken at once it would send the GPUs to their lowest
// limit as the sun passes the fleet's draw. It is phased in over the first
// hour after 07:30.
func TestTheDaysSavingIsPhasedInAfterTheNight(t *testing.T) {
	p := Pacing{
		Until: TimeOfDay{Hour: 7, Minute: 30}, ReadyBy: &TimeOfDay{Hour: 14, Minute: 30},
		MarginPct: 10, AllowancePct: 10, LowestDrawMW: 1_300_000,
	}
	for _, tt := range []struct {
		name       string
		at         time.Time
		pvW        float64
		wantBudget int64
	}{
		// The last minute of the night: the sun and what is left of the
		// battery, 540 Wh over half an hour, less the 175 Wh the night is
		// short of over a quarter of an hour.
		{"just before 07:30", atSite(7, 29), 3800, 4_180_000},
		// 07:30: none of the shortfall yet, so the sun alone.
		{"at 07:30", atSite(7, 30), 3800, 3_800_000},
		// 07:45: a quarter of 22,500 Wh over 6.75 hours, 833 W.
		{"a quarter of an hour in", atSite(7, 45), 5200, 4_366_667},
		// 08:00: half of 22,500 Wh over 6.5 hours, 1,731 W.
		{"half an hour in", atSite(8, 0), 6400, 4_669_231},
		// 08:30 and after: all of it, as before. 22,500 Wh over 6 hours.
		{"an hour in", atSite(8, 30), 8200, 4_450_000},
		{"two hours in", atSite(9, 30), 9500, 5_000_000},
		// A dull morning still falls to the fleet's lowest draw once the
		// shortfall is counted.
		{"a dull morning, at 07:30", atSite(7, 30), 1700, 1_700_000},
		{"a dull morning, half an hour in", atSite(8, 0), 2900, 1_300_000},
	} {
		got := PaceDayAndNight(usableSupply(tt.pvW, 540), p, tt.at)
		if got.BudgetMW != tt.wantBudget || got.Rule != inventory.RuleNightSaving {
			t.Errorf("%s: budget %d mW under %q, want %d under night_saving", tt.name, got.BudgetMW, got.Rule, tt.wantBudget)
		}
	}
}
