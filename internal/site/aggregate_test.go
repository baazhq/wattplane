// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package site

import (
	"context"
	"errors"
	"testing"
	"time"
)

type stubReader struct {
	r   Reading
	err error
}

func (s stubReader) Read(context.Context) (Reading, error) {
	return s.r, s.err
}

func TestMultiReaderAggregatesInverters(t *testing.T) {
	r1 := stubReader{r: Reading{
		PVW: 3000, BatteryW: -500, LoadW: 2500,
		SoCPct: 60, ReservePct: 10, RatedACW: 10000, MaxDischargeW: 5000,
	}}
	r2 := stubReader{r: Reading{
		PVW: 2000, BatteryW: 0, LoadW: 2000,
		SoCPct: 10, ReservePct: 10, RatedACW: 5000, MaxDischargeW: 5000,
	}}

	mr, err := NewMultiReader(r1, r2)
	if err != nil {
		t.Fatalf("NewMultiReader: %v", err)
	}
	sup, err := mr.ReadAll(context.Background())
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}

	// r1 AvailableNowW = min(10000, 3000+5000) = 8000 W
	// r2 AvailableNowW = min(5000, 2000+0) = 2000 W (at reserve)
	// Total = 10000 W = 10,000,000 mW
	if sup.AvailableNowMW != 10_000_000 {
		t.Fatalf("AvailableNowMW = %d, want 10000000", sup.AvailableNowMW)
	}
	if sup.PVMW != 5_000_000 || sup.LoadMW != 4_500_000 {
		t.Fatalf("PVMW=%d LoadMW=%d, want 5000000 / 4500000", sup.PVMW, sup.LoadMW)
	}
	if sup.MinSoCPct != 10 {
		t.Fatalf("MinSoCPct = %v, want 10", sup.MinSoCPct)
	}
	if len(sup.Inverters) != 2 {
		t.Fatalf("len(Inverters) = %d, want 2", len(sup.Inverters))
	}
}

func TestMultiReaderErrors(t *testing.T) {
	if _, err := NewMultiReader(); err == nil {
		t.Fatal("expected error for empty readers")
	}
	mr, err := NewMultiReader(stubReader{err: errors.New("timeout")})
	if err != nil {
		t.Fatalf("NewMultiReader: %v", err)
	}
	if _, err := mr.ReadAll(context.Background()); err == nil {
		t.Fatal("expected error when inverter read fails")
	}
}

func TestSupplySiteTimeIsTheFirstInvertersThatGaveOne(t *testing.T) {
	at := time.Date(2000, 3, 20, 4, 0, 0, 0, time.UTC)
	for name, tt := range map[string]struct {
		readings []Reading
		want     time.Time
	}{
		"none gave a time":  {[]Reading{{}, {}}, time.Time{}},
		"the first did":     {[]Reading{{SiteTime: at}, {SiteTime: at.Add(time.Hour)}}, at},
		"only the second":   {[]Reading{{}, {SiteTime: at}}, at},
		"a single inverter": {[]Reading{{SiteTime: at}}, at},
	} {
		sup, err := AggregateReadings(tt.readings)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !sup.SiteTime.Equal(tt.want) {
			t.Errorf("%s: SiteTime = %s, want %s", name, sup.SiteTime, tt.want)
		}
	}
}
