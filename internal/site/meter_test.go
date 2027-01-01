// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package site

import (
	"errors"
	"testing"
)

func TestMeterReadingLeavesTheCeilingLessTheOtherLoad(t *testing.T) {
	for _, tc := range []struct {
		name               string
		limit, other, want float64
	}{
		{"nothing else on the connection", 3000, 0, 3000},
		{"another load", 6000, 4000, 2000},
		{"the other load takes it all", 3000, 3500, 0},
		{"no ceiling known", 0, 500, 0},
		{"power fed in does not raise the ceiling", 3000, -800, 3000},
	} {
		r := Reading{Meter: true, ConnectionLimitW: tc.limit, OtherLoadW: tc.other}
		if got := r.AvailableNowW(); got != tc.want {
			t.Errorf("%s: AvailableNowW = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAggregateMeterReadings(t *testing.T) {
	sup, err := AggregateReadings([]Reading{{Meter: true, OtherLoadW: 1200}, {Meter: true, OtherLoadW: 300}})
	if err != nil {
		t.Fatal(err)
	}
	if !sup.Meter || sup.OtherLoadMW != 1_500_000 || sup.ConnectionLimitMW != 0 || sup.AvailableNowMW != 0 {
		t.Fatalf("with no ceiling: %+v, want a meter supply with 1,500 W of other load and nothing available", sup)
	}
	if sup.PVMW != 0 || sup.BatteryMW != 0 || sup.RatedACMW != 0 || sup.MinSoCPct != 0 {
		t.Errorf("a meter supply has solar or battery numbers: %+v", sup)
	}

	with := sup.WithConnectionLimit(6_000_000)
	if with.ConnectionLimitMW != 6_000_000 || with.AvailableNowMW != 4_500_000 {
		t.Errorf("under 6,000 W: limit %d, available %d, want 6000000 and 4500000", with.ConnectionLimitMW, with.AvailableNowMW)
	}
	if got := sup.WithConnectionLimit(1_000_000).AvailableNowMW; got != 0 {
		t.Errorf("under a ceiling below the other load: available %d, want 0", got)
	}
	if got := with.WithConnectionLimit(0); got.AvailableNowMW != 0 || got.ConnectionLimitMW != 0 {
		t.Errorf("the ceiling taken away: %+v, want nothing available", got)
	}
}

func TestConnectionLimitLeavesAnInverterSupplyAlone(t *testing.T) {
	sup, err := AggregateReadings([]Reading{{PVW: 3000, RatedACW: 5000, SoCPct: 10, ReservePct: 10}})
	if err != nil {
		t.Fatal(err)
	}
	got := sup.WithConnectionLimit(1_000_000)
	if got.Meter || got.AvailableNowMW != 3_000_000 || got.ConnectionLimitMW != 0 {
		t.Errorf("an inverter supply under a connection limit: %+v, want it unchanged", got)
	}
}

func TestAggregateRefusesInvertersAndMetersTogether(t *testing.T) {
	_, err := AggregateReadings([]Reading{{PVW: 3000, RatedACW: 5000}, {Meter: true, OtherLoadW: 100}})
	if !errors.Is(err, ErrMixedReadings) {
		t.Fatalf("err = %v, want ErrMixedReadings", err)
	}
}
