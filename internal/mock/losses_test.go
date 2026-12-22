// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock_test

import (
	"math"
	"testing"

	"github.com/baazhq/wattplane/internal/mock"
)

// lossySite is the test site with an inverter of 95%, an own use of 60 W
// and a battery that gives back 96% of what goes in.
func lossySite(startPct float64) mock.Site {
	s := testSite(startPct)
	s.InverterEfficiencyPct = 95
	s.OwnUseW = 60
	s.Battery.RoundTripEfficiencyPct = 96
	return s
}

func TestReplayInverterTakesInTheLoadOverItsEfficiencyPlusItsOwnUse(t *testing.T) {
	// 1,000 W of load take 1,000 / 0.95 + 60 = 1,112.63 W into the inverter.
	const intake = 1000/0.95 + 60
	trace := hourlyTrace(t, map[int]float64{12: 0.5})

	// By day, with a full battery: the array produces the intake and no
	// more, and the AC output is still the load.
	r := hourly(t, trace, lossySite(100), 12)
	r.SetLoad(1000)
	r.Step()
	wantState(t, "sun for the load", r.State(), mock.DayState{
		EnergyWh: 32000, PVAvailableW: 5000, PVReportedW: intake, LoadW: 1000, OutputW: 1000,
	})

	// At night the battery gives the intake, and loses that much divided
	// by the square root of 0.96 in an hour.
	r.Step()
	wantState(t, "no sun", r.State(), mock.DayState{
		EnergyWh: 32000 - intake/math.Sqrt(0.96), BatteryW: intake, LoadW: 1000, OutputW: 1000,
	})
}

func TestReplayBatteryStoresWhatGoesInTimesTheRootOfItsRoundTrip(t *testing.T) {
	// An inverter with no loss, so that the sun above the load is what
	// goes to the battery: 3,000 W of sun, 2,000 W of load, 1,000 W into
	// the battery for an hour.
	s := testSite(50)
	s.Battery.RoundTripEfficiencyPct = 96
	trace := hourlyTrace(t, map[int]float64{10: 0.3})
	r := hourly(t, trace, s, 10)
	r.SetLoad(2000)
	r.Step()
	wantState(t, "an hour of charging at 1,000 W", r.State(), mock.DayState{
		EnergyWh: 16000 + 1000*math.Sqrt(0.96), PVAvailableW: 3000, PVReportedW: 3000, BatteryW: -1000, LoadW: 2000, OutputW: 2000,
	})
}

func TestReplayWithLossesReportsMorePVThanACOutput(t *testing.T) {
	// 5,000 W of sun, 2,000 W of load: the inverter takes 2,000 / 0.95 +
	// 60 = 2,165.26 W, and the other 2,834.74 W go into the battery, which
	// stores them times the square root of 0.96.
	const intake = 2000/0.95 + 60
	trace := hourlyTrace(t, map[int]float64{10: 0.5})
	r := hourly(t, trace, lossySite(50), 10)
	r.SetLoad(2000)
	r.Step()
	wantState(t, "charging", r.State(), mock.DayState{
		EnergyWh: 16000 + (5000-intake)*math.Sqrt(0.96), PVAvailableW: 5000, PVReportedW: 5000,
		BatteryW: -(5000 - intake), LoadW: 2000, OutputW: 2000,
	})
}

func TestReplayChargeAndDischargeRatesBoundThePowerAtTheBattery(t *testing.T) {
	// 10,000 W of sun and no load: the battery takes its charge rate of
	// 6,000 W, and stores 6,000 times the square root of 0.96 in an hour.
	trace := hourlyTrace(t, map[int]float64{10: 1})
	r := hourly(t, trace, lossySite(20), 10)
	r.Step()
	wantState(t, "charging at the charge rate", r.State(), mock.DayState{
		EnergyWh: 6400 + 6000*math.Sqrt(0.96), PVAvailableW: 10000, PVReportedW: 6060, BatteryW: -6000,
	})

	// A load whose intake is above the discharge rate of 5,000 W cannot be
	// served from the battery: 4,700 / 0.95 + 60 = 5,007.4 W.
	r = hourly(t, trace, lossySite(100), 20)
	r.SetLoad(4700)
	r.Step()
	if st := r.State(); !st.Dark || st.OutputW != 0 {
		t.Errorf("an intake above the discharge rate: %+v, want a dark site", st)
	}
}

func TestReplayADarkInverterDrawsItsOwnUseFromTheBatteryBelowTheReserve(t *testing.T) {
	// At the reserve, at night, with a load: dark at once. The inverter's
	// 60 W still come out of the battery, which goes below its reserve of
	// 3,200 Wh.
	r := hourly(t, hourlyTrace(t, map[int]float64{2: 0.001}), lossySite(10), 0)
	r.SetLoad(2000)
	r.Step()
	wantState(t, "dark, no sun", r.State(), mock.DayState{
		EnergyWh: 3200 - 60/math.Sqrt(0.96), Dark: true, BatteryW: 60, LoadW: 2000,
	})
	r.Step()
	wantState(t, "dark for a second hour", r.State(), mock.DayState{
		EnergyWh: 3200 - 2*60/math.Sqrt(0.96), Dark: true, BatteryW: 60, LoadW: 2000,
	})
	// 10 W of sun: the battery gives the other 50 W.
	r.Step()
	wantState(t, "dark, a little sun", r.State(), mock.DayState{
		EnergyWh: 3200 - (2*60+50)/math.Sqrt(0.96), Dark: true, PVAvailableW: 10, PVReportedW: 10, BatteryW: 50, LoadW: 2000,
	})
}

func TestReplayWithoutLossesIsTheSameWhetherTheKeysAreLeftOutOrSetTo100(t *testing.T) {
	sun := map[int]float64{6: 0.05, 7: 0.3, 8: 0.6, 9: 0.9, 10: 1, 11: 1, 12: 0.8, 13: 0.4, 14: 0.2, 15: 0.05}
	trace := hourlyTrace(t, sun)
	plain := testSite(60)
	set := testSite(60)
	set.InverterEfficiencyPct, set.Battery.RoundTripEfficiencyPct = 100, 100

	a, b := hourly(t, trace, plain, 14), hourly(t, trace, set, 14)
	a.SetLoad(3300)
	b.SetLoad(3300)
	for i := range 72 {
		a.Step()
		b.Step()
		if a.State() != b.State() {
			t.Fatalf("step %d: left out %+v, set to 100 %+v", i, a.State(), b.State())
		}
	}
}

func TestBestHoldKeepsTheChargeAtTheReservePlusTheMargin(t *testing.T) {
	fleet := mock.Fleet{GPUs: 8, BaseW: 500, MinW: 100, MaxW: 350}
	for _, tt := range []struct {
		name      string
		marginPct float64
		want      float64
	}{
		// One point above the reserve: 28,480 Wh for the 16 hours of
		// night, 1,780 W, 160 W for each GPU.
		{"no margin: a point above the reserve", 0, 160},
		{"a margin under 1 counts as 1", 0.5, 160},
		// 10 points above the reserve leave 25,600 Wh: 1,600 W, 137.5 W
		// for each GPU, so 137 W.
		{"a margin of 10", 10, 137},
	} {
		got, err := mock.BestHold(bestHoldConfig(t, eightHoursOfSun(), true), fleet, tt.marginPct, 1)
		if err != nil || got != tt.want {
			t.Errorf("%s: BestHold = %g W, %v; want %g W", tt.name, got, err, tt.want)
		}
	}
	if _, err := mock.BestHold(bestHoldConfig(t, eightHoursOfSun(), true), fleet, -1, 1); err == nil {
		t.Error("a negative margin: no error")
	}
}

func TestBestHoldPlaysTheLosses(t *testing.T) {
	// With losses the same night costs more, so the best limit is lower
	// than the 160 W of the site without them. Each hour takes
	// (500 + 8 x limit) / 0.95 + 60 W out of the battery's terminals, and
	// that divided by the square root of 0.96 out of its store: 28,480 Wh
	// over 16 hours allow 1,744.04 W at the terminals, 1,599.84 W of
	// load, 137.48 W for each GPU.
	cfg := bestHoldConfig(t, eightHoursOfSun(), true)
	cfg.Site = lossySite(100)
	got, err := mock.BestHold(cfg, mock.Fleet{GPUs: 8, BaseW: 500, MinW: 100, MaxW: 350}, 0, 1)
	if err != nil || got != 137 {
		t.Errorf("BestHold = %g W, %v; want 137 W", got, err)
	}
}
