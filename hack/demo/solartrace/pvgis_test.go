// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baazhq/wattplane/internal/mock"
)

// _pvgisFixture is one answer of PVGIS as it came: seriescalc for Tashkent
// (41.31, 69.24) and the year 2023, 1 kW of panels, 14% losses, the tilt
// PVGIS finds best, facing south, as JSON.
const _pvgisFixture = "testdata/pvgis-tashkent-2023.json.gz"

func tashkent(t *testing.T) *dataset {
	t.Helper()
	d, err := loadPVGIS(pvgisQuery{file: _pvgisFixture, clock: "+05:00", place: "Tashkent, Uzbekistan"})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPVGISReadsASavedAnswer(t *testing.T) {
	d := tashkent(t)
	if d.file != "pvgis-tashkent" || d.kind != "weather" || d.region != "Central Asia" || d.place != "Tashkent, Uzbekistan" ||
		d.clock != "+05:00" || d.stepSeconds != 3600 || d.sourceURL != "https://re.jrc.ec.europa.eu/pvg_tools/en/#HR" {
		t.Errorf("the dataset: %+v", *d)
	}
	// The radiation database and the tilt are the ones the answer names.
	if want := "PVGIS 5.3 hourly data, PVGIS-ERA5. PVGIS © European Union, 2001-2026"; d.source != want {
		t.Errorf("source %q, want %q", d.source, want)
	}
	if got := strings.Join(d.lines, "; "); got != "latitude: 41.31; panel_tilt_degrees: 38" {
		t.Errorf("lines %q", got)
	}
	// The peak is the 99.9th percentile of the year's hours, in watts for
	// 1 kW of panels.
	if math.Abs(d.peakMW-850.94e-6) > 1e-12 {
		t.Errorf("peak %v MW, want 0.00085094", d.peakMW)
	}
	// The year's hours are in UTC: on the clock +05:00 the first day is
	// short, and the rest are whole.
	if len(d.days) != 364 || d.days[0].date != "2023-01-02" || d.days[363].date != "2023-12-31" {
		t.Fatalf("%d days, from %s to %s", len(d.days), d.days[0].date, d.days[len(d.days)-1].date)
	}
	for i, day := range d.days {
		if len(day.fractions) != 24 || day.unfit != "" || day.joined != (i < 363) {
			t.Fatalf("%s: %d rows, unfit %q, joined %v", day.date, len(day.fractions), day.unfit, day.joined)
		}
	}
	// The answer's hour 20230615:0730, 657.19 W, is the hour from 07:00
	// UTC: the row from 12:00 on 15 June. Nothing is worked out between
	// the hours.
	day := d.days[164]
	if got, want := day.fractions[12], 657.19/850.94; day.date != "2023-06-15" || math.Abs(got-want) > 1e-9 {
		t.Errorf("12:00 on %s is %v, want %v", day.date, got, want)
	}
	if day.fractions[0] != 0 || day.fractions[23] != 0 {
		t.Error("midnight is not at zero")
	}
}

func TestPVGISListsRunsOfAMonthAndWritesOne(t *testing.T) {
	d := tashkent(t)
	var out strings.Builder
	if err := listWindows(&out, d, 7, "12"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"typical: 2023-12-22 (mean 3.00 full hours, lowest day 0.18), the mean nearest the median of the 24 runs",
		"dullest: 2023-12-08 (mean 2.52 full hours, lowest day 0.57), the lowest mean",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("windows -days 7 -month 12 does not say %q:\n%s", want, out.String())
		}
	}

	dir := t.TempDir()
	out.Reset()
	if err := convertRun(&out, d, "2023-12-08", 7, "The seven dullest December days", dir); err != nil {
		t.Fatal(err)
	}
	const file = "pvgis-tashkent-2023-12-08-7-days-weather.csv"
	got, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	head := "# source: PVGIS 5.3 hourly data, PVGIS-ERA5. PVGIS © European Union, 2001-2026\n" +
		"# source_url: https://re.jrc.ec.europa.eu/pvg_tools/en/#HR\n" +
		"# caption: Solar output worked out for Tashkent, Uzbekistan (PVGIS)\n# licence: CC BY 4.0, © European Union\n" +
		"# name: The seven dullest December days\n# region: Central Asia\n# place: Tashkent, Uzbekistan\n# kind: weather\n# days: 7\n" +
		"# latitude: 41.31\n# panel_tilt_degrees: 38\n# date: 2023-12-08\n# clock: +05:00\n# step_seconds: 3600\n# peak_mw: 0.00085094\n" +
		"t_seconds,pv_fraction\n0,0.0000\n3600,0.0000\n"
	if !strings.HasPrefix(string(got), head) {
		t.Errorf("the file starts\n%s\nwant\n%s", string(got)[:len(head)], head)
	}
	// The file is the one of the repository, and a trace the simulator
	// reads: eight days of rows, an hour apart.
	repo, err := os.ReadFile(filepath.Join("../../../testdata/traces", file))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, repo) {
		t.Errorf("%s of the repository is not what this tool writes from the saved answer", file)
	}
	tr, err := mock.LoadTrace(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	if tr.Days() != 8 || tr.StepSeconds != 3600 || tr.Rows() != 8*24 {
		t.Errorf("%d days, a row every %d seconds, %d rows", tr.Days(), tr.StepSeconds, tr.Rows())
	}
}

func TestPVGISTellsWhatIsMissing(t *testing.T) {
	hour := func(at string, p string) string { return fmt.Sprintf(`{"time": %q%s}`, at, p) }
	answer := func(hours ...string) string {
		return `{"inputs": {"location": {"latitude": 41.31}, "meteo_data": {"radiation_db": "PVGIS-ERA5"},
			"mounting_system": {"fixed": {"slope": {"value": 38, "optimal": true}}}},
			"outputs": {"hourly": [` + strings.Join(hours, ",") + `]}}`
	}
	for name, tc := range map[string]struct{ data, want string }{
		"not JSON":       {"Latitude (decimal degrees):\t41.310", "not the JSON PVGIS answers with"},
		"no hours":       {answer(), `no "outputs.hourly"`},
		"no output":      {answer(hour("20230101:0030", "")), `hour 1: no "P": want the answer of seriescalc with pvcalculation=1`},
		"a time":         {answer(hour("2023-01-01 00:30", `, "P": 0`)), `hour 1: time "2023-01-01 00:30"`},
		"an hour missed": {answer(hour("20230101:0030", `, "P": 0`), hour("20230101:0230", `, "P": 1`)), "hour 2: time is 20230101:0230, want the hour from 20230101:0100"},
		"all dark":       {answer(hour("20230101:0030", `, "P": 0`)), "the answer has no output"},
		"no database":    {`{"outputs": {"hourly": [` + hour("20230101:0030", `, "P": 1`) + `]}}`, `no "inputs.meteo_data.radiation_db"`},
	} {
		_, err := parsePVGIS([]byte(tc.data), "Tashkent, Uzbekistan", "+05:00", 5*3600e9)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
	// Less than a whole day on the clock.
	short := make([]string, 0, 24)
	for h := 0; h < 24; h++ {
		short = append(short, hour(fmt.Sprintf("20230101:%02d30", h), `, "P": 5`))
	}
	if _, err := parsePVGIS([]byte(answer(short...)), "Tashkent, Uzbekistan", "+05:00", 5*3600e9); err == nil ||
		!strings.Contains(err.Error(), "no whole day on the clock +05:00") {
		t.Errorf("a day in UTC on the clock +05:00: %v", err)
	}

	for name, tc := range map[string]struct {
		q    pvgisQuery
		want string
	}{
		"no clock":     {pvgisQuery{file: _pvgisFixture, place: "Tashkent, Uzbekistan"}, "-source pvgis needs -clock"},
		"a half hour":  {pvgisQuery{file: _pvgisFixture, place: "A, B", clock: "+05:30"}, "the clock must be whole hours from UTC"},
		"no place":     {pvgisQuery{file: _pvgisFixture, clock: "+05:00"}, "-source pvgis needs -place"},
		"no latitude":  {pvgisQuery{lon: "69.24", clock: "+05:00", place: "Tashkent, Uzbekistan"}, "-source pvgis needs -lat and -lon, or -file"},
		"a bad number": {pvgisQuery{lat: "north", lon: "69.24", clock: "+05:00", place: "Tashkent, Uzbekistan"}, `-lat "north" is not a number`},
	} {
		if _, err := loadPVGIS(tc.q); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
}

func TestPVGISAsksForAYearOfOneKilowatt(t *testing.T) {
	got := pvgisQuery{lat: "43.24", lon: "76.89", year: 2023}.url()
	want := "https://re.jrc.ec.europa.eu/api/v5_3/seriescalc?aspect=0&endyear=2023&lat=43.24&lon=76.89&loss=14" +
		"&optimalinclination=1&outputformat=json&peakpower=1&pvcalculation=1&startyear=2023"
	if got != want {
		t.Errorf("the call\n%s\nwant\n%s", got, want)
	}
	for place, want := range map[string]string{"Tashkent, Uzbekistan": "tashkent", "Nur-Sultan (Astana), KZ": "nur-sultan-astana", " Almaty ": "almaty"} {
		if got := pvgisSlug(place); got != want {
			t.Errorf("slug of %q is %q, want %q", place, got, want)
		}
	}
}

func TestRunTakesPVGISAsASource(t *testing.T) {
	var out strings.Builder
	err := run([]string{"list", "-source", "pvgis", "-file", _pvgisFixture, "-clock", "+05:00", "-place", "Tashkent, Uzbekistan", "-month", "06"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "Tashkent, Uzbekistan: 364 whole days, clock +05:00, one row every 3600 seconds; peak 0.00085094 MW\n") ||
		!strings.Contains(out.String(), "2023-06-15        5.94") || strings.Contains(out.String(), "2023-07-01") {
		t.Errorf("list -month 06:\n%s", out.String())
	}
	if err := run([]string{"list", "-source", "nowhere"}, &out); err == nil || !strings.Contains(err.Error(), "want aemo, fmi-helsinki or pvgis") {
		t.Errorf("an unknown source: %v", err)
	}
}
