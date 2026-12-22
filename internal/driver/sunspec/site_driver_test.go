// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package sunspec_test

import (
	"context"
	"math"
	"net"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/mock"
	"github.com/baazhq/wattplane/internal/site"
)

const (
	_dataFile = "../../../testdata/wattplane-sunspec-mock.yaml"
	// _largeDataFile is the same inverter 6.3 times the size.
	_largeDataFile = "../../../testdata/wattplane-sunspec-mock-large.yaml"
)

func TestSiteReaderScenarios(t *testing.T) {
	for _, file := range []string{_dataFile, _largeDataFile} {
		t.Run(file, func(t *testing.T) { siteReaderScenarios(t, file) })
	}
}

func siteReaderScenarios(t *testing.T, file string) {
	d, err := mock.Load(file)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := mock.NewServer(d, d.Scenarios[0].ID, d.HowToServe.UnitID)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	if err := srv.Start(addr); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	c, err := sunspec.Dial(addr, d.HowToServe.UnitID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	var reader site.Reader = sunspec.NewSiteReader(c)

	for _, sc := range d.Scenarios {
		t.Run(sc.ID, func(t *testing.T) {
			if err := srv.SetScenario(sc.ID); err != nil {
				t.Fatal(err)
			}
			got, err := reader.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}

			if got.Time.IsZero() {
				t.Error("Time is zero, want the time of the read")
			}
			if !got.SiteTime.IsZero() {
				t.Errorf("SiteTime = %s, want none: the scenarios' inverter reports no time", got.SiteTime)
			}
			for _, ps := range sc.Points {
				if ps.Model == 124 && ps.Point == "ChaSt" {
					if want := site.BatteryState(*ps.Raw); got.BatteryState != want {
						t.Errorf("BatteryState = %v, want %v", got.BatteryState, want)
					}
				}
			}

			assertClose(t, "PVW", got.PVW, sc.Site["pv_w"], 1e-6)
			assertClose(t, "BatteryW", got.BatteryW, sc.Site["battery_w"], 1e-6)
			assertClose(t, "SoCPct", got.SoCPct, sc.Site["soc_pct"], 1e-6)
			assertClose(t, "LoadW", got.LoadW, sc.Expected.LoadW, 1e-6)

			assertClose(t, "ReservePct", got.ReservePct, d.Site.Battery.ReservePct, 1e-6)
			assertClose(t, "RatedACW", got.RatedACW, d.Site.Inverter.RatedACW, 1e-6)
			assertClose(t, "CapacityWh", got.CapacityWh, d.Site.Battery.CapacityWh, 1e-6)
			assertClose(t, "MaxDischargeW", got.MaxDischargeW, d.Site.Battery.MaxDischargeW, 1e-6)

			assertClose(t, "UsableWhAboveReserve", got.UsableWhAboveReserve(), sc.Expected.UsableWhAboveReserve, 1.0)
			assertClose(t, "AvailableNowW", got.AvailableNowW(), sc.Expected.AvailableNowW, 1e-6)

			hrs, ok := got.HoursAtThisLoad()
			if sc.Expected.HoursAtThisLoad == nil {
				if ok {
					t.Errorf("HoursAtThisLoad = (%v, true), want false", hrs)
				}
			} else {
				if !ok {
					t.Fatalf("HoursAtThisLoad ok = false, want %v", *sc.Expected.HoursAtThisLoad)
				}
				assertClose(t, "HoursAtThisLoad", hrs, *sc.Expected.HoursAtThisLoad, 0.01)
			}
		})
	}
}

func TestFromDeviceErrors(t *testing.T) {
	if _, err := sunspec.FromDevice(nil); err == nil {
		t.Fatal("expected error for nil device")
	}
	if _, err := sunspec.FromDevice(&sunspec.Device{}); err == nil {
		t.Fatal("expected error for empty device")
	}
}

func assertClose(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %v, want %v (tol %v)", name, got, want, tol)
	}
}
