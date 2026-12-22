// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock_test

import (
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/mock"
)

// bestHoldConfig is a replay of the test site in steps of one hour from
// 14:00, with a full battery of 32,000 Wh. One point above the reserve of
// 10% is 3,520 Wh, so 28,480 Wh can be spent.
func bestHoldConfig(t *testing.T, byHour map[int]float64, loop bool) mock.ReplayConfig {
	t.Helper()
	return mock.ReplayConfig{
		Trace: hourlyTrace(t, byHour),
		Speed: 4 * 3600, // a step is 250 ms
		Start: 14 * time.Hour,
		Loop:  loop,
		Site:  testSite(100),
		Unit:  1,
	}
}

// eightHoursOfSun has 5,000 W of sun from 08:00 to 16:00 and none for the
// other 16 hours.
func eightHoursOfSun() map[int]float64 {
	sun := make(map[int]float64)
	for h := 8; h < 16; h++ {
		sun[h] = 0.5
	}
	return sun
}

func TestBestHoldOnAHandWorkedDay(t *testing.T) {
	tests := []struct {
		name  string
		sun   map[int]float64
		fleet mock.Fleet
		want  float64
	}{
		{
			// At 160 W the load is 500 + 8 x 160 = 1,780 W. The sun
			// carries it until 16:00 and from 08:00; the 16 hours between
			// take 16 x 1,780 = 28,480 Wh, all that can be spent, to the
			// watt-hour. At 161 W the night takes 16 x 1,788 = 28,608 Wh:
			// 128 Wh too many, and the charge ends below a point above
			// the reserve.
			name: "the night takes exactly what can be spent",
			sun:  eightHoursOfSun(), fleet: mock.Fleet{GPUs: 8, BaseW: 500, MinW: 100, MaxW: 350}, want: 160,
		},
		{
			// With 520 W of base power 160 W makes 1,800 W: the night
			// takes 28,800 Wh and ends exactly on the reserve. The site is
			// never dark, but the charge is not a point above the reserve,
			// so 160 W is not good, nor are 159 W and 158 W (1,784 W, 28,544
			// Wh). 157 W makes 1,776 W and 28,416 Wh, 64 Wh to spare.
			name: "not dark is not enough: the charge stays a point above the reserve",
			sun:  eightHoursOfSun(), fleet: mock.Fleet{GPUs: 8, BaseW: 520, MinW: 100, MaxW: 350}, want: 157,
		},
		{
			// Sun for the full load, 3,300 W, in every hour.
			name: "sun all day: the highest limit",
			sun: func() map[int]float64 {
				sun := make(map[int]float64)
				for h := range 24 {
					sun[h] = 0.4
				}
				return sun
			}(),
			fleet: mock.Fleet{GPUs: 8, BaseW: 500, MinW: 100, MaxW: 350}, want: 350,
		},
		{
			// 2 GPUs: 16 x (500 + 2 x 350) = 19,200 Wh for the night.
			name: "a small fleet runs flat out",
			sun:  eightHoursOfSun(), fleet: mock.Fleet{GPUs: 2, BaseW: 500, MinW: 100, MaxW: 350}, want: 350,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The trace is played over midnight with and without loop.
			for _, loop := range []bool{true, false} {
				got, err := mock.BestHold(bestHoldConfig(t, tt.sun, loop), tt.fleet, 0, 1)
				if err != nil || got != tt.want {
					t.Errorf("loop %v: BestHold = %g W, %v; want %g W", loop, got, err, tt.want)
				}
			}
		})
	}
}

func TestBestHoldFailsWhenNoLimitKeepsTheSiteUp(t *testing.T) {
	// At the lowest limit the load is 2,000 + 8 x 100 = 2,800 W: the night
	// takes 44,800 Wh.
	_, err := mock.BestHold(bestHoldConfig(t, eightHoursOfSun(), true), mock.Fleet{GPUs: 8, BaseW: 2000, MinW: 100, MaxW: 350}, 0, 1)
	if err == nil || !strings.Contains(err.Error(), "no limit") {
		t.Errorf("BestHold with a base power the battery cannot carry: %v, want an error that no limit holds", err)
	}
}

func TestBestHoldChecksTheFleet(t *testing.T) {
	cfg := bestHoldConfig(t, eightHoursOfSun(), true)
	for name, fleet := range map[string]mock.Fleet{
		"no GPUs":              {GPUs: 0, BaseW: 500, MinW: 100, MaxW: 350},
		"negative base power":  {GPUs: 8, BaseW: -1, MinW: 100, MaxW: 350},
		"lowest above highest": {GPUs: 8, BaseW: 500, MinW: 360, MaxW: 350},
		"no lowest limit":      {GPUs: 8, BaseW: 500, MinW: 0, MaxW: 350},
	} {
		if _, err := mock.BestHold(cfg, fleet, 0, 1); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
