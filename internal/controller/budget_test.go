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

// _siteZone is UTC+10 all year.
var _siteZone = mustZone("Australia/Brisbane")

func mustZone(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// atSite is a time on the site's clock on 20 March 2000.
func atSite(hour, minute int) time.Time {
	return time.Date(2000, 3, 20, hour, minute, 0, 0, _siteZone)
}

// oneInverter is a site with one 5 kW inverter and a 32 kWh battery with a
// reserve of 10%, which can discharge at 5 kW.
func oneInverter(pvW, chargePct float64) site.Supply {
	sup, err := site.AggregateReadings([]site.Reading{{
		PVW: pvW, SoCPct: chargePct, ReservePct: 10, RatedACW: 5000, CapacityWh: 32000, MaxChargeW: 6000, MaxDischargeW: 5000,
	}})
	if err != nil {
		panic(err)
	}
	return sup
}

func TestPaceBatterySpreadsTheUsableEnergyOverTheHoursLeft(t *testing.T) {
	until := TimeOfDay{Hour: 7, Minute: 30}

	for name, tt := range map[string]struct {
		supply site.Supply
		at     time.Time
		want   inventory.Budget
	}{
		// 28,800 Wh above the reserve over 14.5 hours is 1,986.2 W: 1,980 W.
		"a full battery at sunset": {
			oneInverter(0, 100), atSite(17, 0),
			inventory.Budget{UsableWh: 28800, BatteryShareMW: 1_980_000, BudgetMW: 1_980_000, Rule: inventory.RuleBatteryPaced},
		},
		// 16,000 Wh over 7.5 hours is 2,133.3 W: 2,130 W.
		"at midnight": {
			oneInverter(0, 60), atSite(24, 0),
			inventory.Budget{UsableWh: 16000, BatteryShareMW: 2_130_000, BudgetMW: 2_130_000, Rule: inventory.RuleBatteryPaced},
		},
		// The sun's power is added to the share.
		"with some sun": {
			oneInverter(1200, 60), atSite(24, 0),
			inventory.Budget{UsableWh: 16000, BatteryShareMW: 2_130_000, BudgetMW: 3_330_000, Rule: inventory.RuleBatteryPaced},
		},
		// And the sum is held to what the inverter can put out.
		"more than the inverter's rating": {
			oneInverter(4000, 60), atSite(24, 0),
			inventory.Budget{UsableWh: 16000, BatteryShareMW: 2_130_000, BudgetMW: 5_000_000, Rule: inventory.RuleBatteryPaced},
		},
		// 28,800 Wh over 1 hour is more than the battery can discharge:
		// the share is the whole discharge power, as with no pacing.
		"more energy than the hours left can take": {
			oneInverter(0, 100), atSite(6, 30),
			inventory.Budget{UsableWh: 28800, BatteryShareMW: 5_000_000, BudgetMW: 5_000_000, Rule: inventory.RuleSupply},
		},
		// Ten minutes before the time, 800 Wh are spread over half an
		// hour, 1,600 W, not over ten minutes, 4,800 W.
		"never over less than half an hour": {
			oneInverter(0, 12.5), atSite(7, 20),
			inventory.Budget{UsableWh: 800, BatteryShareMW: 1_600_000, BudgetMW: 1_600_000, Rule: inventory.RuleBatteryPaced},
		},
		// At the time itself the next one is a day away: 1,600 Wh over 24
		// hours is 66.7 W: 60 W.
		"at the time itself": {
			oneInverter(900, 15), atSite(7, 30),
			inventory.Budget{UsableWh: 1600, BatteryShareMW: 60_000, BudgetMW: 960_000, Rule: inventory.RuleBatteryPaced},
		},
		"at the reserve": {
			oneInverter(700, 10), atSite(3, 0),
			inventory.Budget{UsableWh: 0, BatteryShareMW: 0, BudgetMW: 700_000, Rule: inventory.RuleBatteryPaced},
		},
		// Below the reserve the usable energy is zero, not negative.
		"below the reserve": {
			oneInverter(700, 4), atSite(3, 0),
			inventory.Budget{UsableWh: 0, BatteryShareMW: 0, BudgetMW: 700_000, Rule: inventory.RuleBatteryPaced},
		},
	} {
		if got := PaceBattery(tt.supply, until, 0, tt.at); got != tt.want {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, tt.want)
		}
	}
}

func TestPaceBatterySumsTheInverters(t *testing.T) {
	// One battery holds 9,000 Wh above its reserve, one is below its
	// reserve and counts as zero, not as less. Over 10 hours: 900 W, of the
	// 8 kW the two can discharge. With 500 W of sun: 1,400 W.
	sup, err := site.AggregateReadings([]site.Reading{
		{PVW: 500, SoCPct: 55, ReservePct: 10, RatedACW: 5000, CapacityWh: 20000, MaxDischargeW: 5000},
		{PVW: 0, SoCPct: 15, ReservePct: 20, RatedACW: 3000, CapacityWh: 10000, MaxDischargeW: 3000},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := inventory.Budget{UsableWh: 9000, BatteryShareMW: 900_000, BudgetMW: 1_400_000, Rule: inventory.RuleBatteryPaced}
	if got := PaceBattery(sup, TimeOfDay{Hour: 7, Minute: 30}, 0, atSite(21, 30)); got != want {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestReserveMarginComesOffTheUsableEnergy(t *testing.T) {
	until := TimeOfDay{Hour: 7, Minute: 30}

	// A margin of 10 points lowers the usable energy by 10% of the
	// capacity of 32,000 Wh: from 16,000 Wh to 12,800 Wh. Over 7.5 hours
	// that is 1,706.7 W, 1,700 W, where it was 2,130 W.
	without := PaceBattery(oneInverter(0, 60), until, 0, atSite(24, 0))
	with := PaceBattery(oneInverter(0, 60), until, 10, atSite(24, 0))
	if got := without.UsableWh - with.UsableWh; got != 3200 {
		t.Errorf("a margin of 10 lowered the usable energy by %v Wh, want 3,200 Wh, 10%% of the capacity", got)
	}
	want := inventory.Budget{UsableWh: 12800, BatteryShareMW: 1_700_000, BudgetMW: 1_700_000, Rule: inventory.RuleBatteryPaced}
	if with != want {
		t.Errorf("with a margin of 10:\n got %+v\nwant %+v", with, want)
	}

	for name, tt := range map[string]struct {
		chargePct, marginPct, wantWh float64
	}{
		"no margin":                      {60, 0, 16000},
		"a margin of 2.5 points":         {60, 2.5, 15200},
		"at the reserve plus the margin": {20, 10, 0},
		"between reserve and margin":     {15, 10, 0}, // zero, not negative
		"below the reserve":              {4, 10, 0},
		"a full battery, margin of 30":   {100, 30, 19200},
	} {
		if got := UsableWh(oneInverter(0, tt.chargePct), tt.marginPct); math.Abs(got-tt.wantWh) > 1e-9 {
			t.Errorf("%s: usable %v Wh, want %v Wh", name, got, tt.wantWh)
		}
	}

	// Each battery has the margin above its own reserve. The first holds
	// 45 points above its reserve, 35 above the margin: 7,000 Wh. The
	// second is 5 points above its reserve, inside the margin: zero.
	sup, err := site.AggregateReadings([]site.Reading{
		{SoCPct: 55, ReservePct: 10, RatedACW: 5000, CapacityWh: 20000, MaxDischargeW: 5000},
		{SoCPct: 25, ReservePct: 20, RatedACW: 3000, CapacityWh: 10000, MaxDischargeW: 3000},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := UsableWh(sup, 10); got != 7000 {
		t.Errorf("two inverters with a margin of 10: usable %v Wh, want 7,000 Wh", got)
	}
}

func TestHoursUntilIsOnTheClockOfTheTimeItIsGiven(t *testing.T) {
	until := TimeOfDay{Hour: 7, Minute: 30}
	for name, tt := range map[string]struct {
		at   time.Time
		want float64
	}{
		"in the evening":      {atSite(17, 0), 14.5},
		"after midnight":      {atSite(24+3, 0), 4.5},
		"a minute before":     {atSite(7, 29), 1.0 / 60},
		"at the time":         {atSite(7, 30), 24},
		"a minute after":      {atSite(7, 31), 24 - 1.0/60},
		"the same moment UTC": {atSite(17, 0).UTC(), 0.5}, // 07:00 UTC
	} {
		if got := until.HoursUntil(tt.at); got < tt.want-1e-9 || got > tt.want+1e-9 {
			t.Errorf("%s: %v hours, want %v", name, got, tt.want)
		}
	}
}

func TestParseTimeOfDay(t *testing.T) {
	got, err := ParseTimeOfDay("07:30")
	if err != nil || got != (TimeOfDay{Hour: 7, Minute: 30}) || got.String() != "07:30" {
		t.Errorf("07:30: %v, %v", got, err)
	}
	for _, bad := range []string{"", "24:00", "07:60", "0730", "07:30:00"} {
		if _, err := ParseTimeOfDay(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}
