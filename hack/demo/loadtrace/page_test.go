// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The docs page docs/charging-site-numbers.md shows the sums behind the
// default cluster's sample charging site. This test works its day
// numbers out again from the garage's two day files and the h100 fleet's
// file, so that the page cannot drift from them.

const _repoRoot = "../../.."

// fleetFile reads the KEY=number lines of a fleet's file.
func fleetFile(t *testing.T, name string) map[string]float64 {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(_repoRoot, "deploy/kind/fleets", name))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.HasPrefix(key, "#") {
			continue
		}
		if v, err := strconv.ParseFloat(value, 64); err == nil {
			out[key] = v
		}
	}
	return out
}

// dayFile reads a day file of other load: its readings in watts.
func dayFile(t *testing.T, name string) []float64 {
	t.Helper()
	f, err := os.Open(filepath.Join(_repoRoot, "testdata/traces", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var (
		peakW float64
		watts []float64
	)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "# peak_w:"); ok {
			if peakW, err = strconv.ParseFloat(strings.TrimSpace(v), 64); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if line == "" || line[0] < '0' || line[0] > '9' {
			continue
		}
		_, fraction, _ := strings.Cut(line, ",")
		v, err := strconv.ParseFloat(fraction, 64)
		if err != nil {
			t.Fatalf("%s: %q: %v", name, line, err)
		}
		watts = append(watts, v*peakW)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if peakW <= 0 || len(watts) != 24 {
		t.Fatalf("%s: peak %v W and %d readings, want a peak and 24 hours", name, peakW, len(watts))
	}
	return watts
}

func TestTheChargingSiteNumbersPageHoldsItsNumbers(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(_repoRoot, "docs/charging-site-numbers.md"))
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)

	fleet := fleetFile(t, "h100.env")
	gpus := fleet["GPUS_PER_SERVER"] * fleet["SERVERS"]
	baseW := fleet["NODE_BASE_W"] * fleet["SERVERS"]
	minW, maxW, limitW, peakW := fleet["GPU_MIN_W"], fleet["GPU_MAX_W"], fleet["GARAGE_LIMIT_W"], fleet["GARAGE_PEAK_W"]
	lowW, fullW := gpus*minW, gpus*maxW
	// The all-busy sample workloads: half the GPUs firm, half flexible.
	firm := gpus / 2

	busiest := dayFile(t, "load-apartment-garage-2019-10-08-busiest-day.csv")
	// The day files keep four decimals of a share of 24 kW.
	const nearKWh = 0.1
	var chargersWh, gpusWh float64
	heldBack := 0
	type hour struct{ chargersKW, leftKW, firmW, flexibleW float64 }
	var hours []hour
	for _, w := range busiest {
		chargersWh += w
		left := math.Min(limitW-w-baseW, fullW)
		gpusWh += math.Max(left, lowW)
		if w+baseW+fullW > limitW+1e-6 {
			heldBack++
		}
		// Every GPU its lowest, the firm ones raised to their highest
		// first, and the flexible ones share the rest.
		rest := left - lowW
		firmW := minW + math.Min(rest/firm, maxW-minW)
		flexibleW := minW + math.Max(rest-firm*(firmW-minW), 0)/(gpus-firm)
		hours = append(hours, hour{w / 1000, left / 1000, math.Floor(firmW + 1e-6), math.Floor(flexibleW + 1e-6)})
	}

	// The day's sums, as the page writes them.
	if math.Abs(chargersWh/1000-223.35) > nearKWh {
		t.Errorf("the chargers' day: %.2f kWh, and the page says 223.35 kWh", chargersWh/1000)
	}
	if math.Abs(gpusWh/1000-512.65) > nearKWh {
		t.Errorf("left for the GPUs over the day: %.2f kWh, and the page says 512.65 kWh", gpusWh/1000)
	}
	if heldBack != 11 {
		t.Errorf("the GPUs are held back in %d hours, and the page says 11", heldBack)
	}
	fixedCap := (limitW - peakW - baseW) / gpus
	if fixedCap != 250 {
		t.Errorf("the fixed cap that fits at charger peak: %v W, and the page says 250 W", fixedCap)
	}
	if h := hours[17]; h.firmW != 700 || h.flexibleW != 237 {
		t.Errorf("at 17:00 a firm GPU has %v W and a flexible one %v W, and the page says 700 and 237", h.firmW, h.flexibleW)
	}
	for _, want := range []string{
		"| **The day** | **223.35 kWh** | **512.65 kWh** | | |",
		"On this day that is 11 of the 24 hours.",
		"(40,000 − 24,000 − 8,000) W ÷ 32 = 250 W for each GPU",
		"| Following the chargers, busiest day | 512.65 kWh | 95% |",
		"| Over the limit at full power | 11 h |",
		"| Highest charger load | 17 kW |",
		"each flexible GPU    200 W + 600 W ÷ 16       =  237 W",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page no longer says %q", want)
		}
	}
	if got := math.Round(gpusWh / (fullW * 24) * 100); got != 95 {
		t.Errorf("the busiest day is %v%% of full power, and the page says 95%%", got)
	}

	// The page's 24 rows, one an hour.
	row := regexp.MustCompile(`(?m)^\| (\d\d):00 \| ([\d.]+) \| ([\d.]+) \| (\d+) \| (\d+) \|$`)
	rows := row.FindAllStringSubmatch(page, -1)
	if len(rows) != 24 {
		t.Fatalf("the page's table has %d rows of an hour, want 24", len(rows))
	}
	for i, m := range rows {
		num := func(s string) float64 {
			v, err := strconv.ParseFloat(s, 64)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		h := hours[i]
		if m[1] != fmt.Sprintf("%02d", i) {
			t.Fatalf("row %d of the page's table is for %s:00", i, m[1])
		}
		// The page prints two decimals of numbers the file keeps to 2.4 W.
		if math.Abs(num(m[2])-h.chargersKW) > 0.006 || math.Abs(num(m[3])-h.leftKW) > 0.006 || num(m[4]) != h.firmW || num(m[5]) != h.flexibleW {
			t.Errorf("%s:00: the page says %s kW of chargers, %s kW left, %s W firm and %s W flexible; the day file gives %.4f, %.4f, %v and %v",
				m[1], m[2], m[3], m[4], m[5], h.chargersKW, h.leftKW, h.firmW, h.flexibleW)
		}
	}

	// The typical weekday: the chargers never pass 8.15 kW, so the GPUs
	// are never held back.
	weekday := dayFile(t, "load-apartment-garage-2019-06-07-typical-weekday.csv")
	highest, held := 0.0, 0
	for _, w := range weekday {
		highest = math.Max(highest, w)
		if w+baseW+fullW > limitW+1e-6 {
			held++
		}
	}
	if held != 0 || math.Abs(highest/1000-8.15) > 0.006 {
		t.Errorf("the typical weekday: held back in %d hours with the chargers at %.4f kW at most, and the page says 0 h and 8.15 kW", held, highest/1000)
	}
	if !strings.Contains(page, "the chargers never pass 8.15 kW") {
		t.Error("the page no longer says that the chargers never pass 8.15 kW on the typical weekday")
	}
}

// The command "room" on a recording made for the test: four hours on a
// limit of 10 kW, with 2 GPUs of 100 to 300 W on 400 W of servers.
func TestRoom(t *testing.T) {
	r := &recording{file: "test", stepSeconds: 3600, peakW: 9000, days: []loadDay{
		{date: "2024-01-01", watts: []float64{1000, 9100}},
		// An unfit day is read too: no day is left out.
		{date: "2024-01-02", watts: []float64{9500, 9450}, unfit: "a gap"},
	}}
	f := roomFleet{limitW: 10000, baseW: 400, gpus: 2, minW: 100, maxW: 300}
	res := r.room(f)
	// Full power is 1,000 W and the lowest 600 W: above the limit from
	// 9,000 W and from 9,400 W of load.
	if res.readings != 4 || res.hours != 4 || res.overFullHours != 3 || res.overLowestHours != 2 {
		t.Errorf("read %d readings over %v h, %v h above at full power and %v h at the lowest; want 4, 4, 3 and 2", res.readings, res.hours, res.overFullHours, res.overLowestHours)
	}
	// Room for the GPUs: 600, 500, then twice the lowest 200, of 600.
	if want := (600.0 + 500 + 200 + 200) / (4 * 600); math.Abs(res.share-want) > 1e-9 {
		t.Errorf("the GPUs can take %v of full power, want %v", res.share, want)
	}
	// At the recorded peak of 9,000 W, 600 W is left for two GPUs.
	if !res.fits || res.capW != 300 || res.capShare != 1 {
		t.Errorf("the fixed cap: %+v, want 300 W, all of full power", res)
	}
	r.peakW = 9300
	if res = r.room(f); !res.fits || res.capW != 150 || res.capShare != 0.5 {
		t.Errorf("the fixed cap at a peak of 9,300 W: %+v, want 150 W, half of full power", res)
	}
	r.peakW = 9500
	if res = r.room(f); res.fits {
		t.Errorf("the fixed cap at a peak of 9,500 W: %+v, want none that fits", res)
	}

	var out strings.Builder
	r.peakW = 9300
	if err := r.printRoom(&out, f); err != nil {
		t.Fatal(err)
	}
	want := "test: 4 hours with a reading, one every hour, on a limit of 10000 W with 2 GPUs of 100 to 300 W and 400 W of servers\n" +
		"above the limit with the fleet at full power, 1000 W: 3 hours\n" +
		"above the limit with the fleet at its lowest, 600 W: 2 hours\n" +
		"energy the GPUs can take: 62.5% of full power\n" +
		"fixed cap that fits at the recorded peak of 9300 W: 150 W for each GPU, 50% of full power\n"
	if out.String() != want {
		t.Errorf("room printed:\n%s\nwant:\n%s", out.String(), want)
	}
	if err := r.printRoom(&out, roomFleet{limitW: 10000}); err == nil {
		t.Error("room with no fleet printed something")
	}
}
