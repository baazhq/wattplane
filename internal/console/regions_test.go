package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/mock"
)

// repoDays reads the traces of the repository's testdata, as the
// simulator of the kind cluster lists them.
func repoDays(t *testing.T) ([]day, map[string][]float64) {
	t.Helper()
	files, err := filepath.Glob("../../testdata/traces/*.csv")
	if err != nil || len(files) == 0 {
		t.Fatalf("no traces: %v", err)
	}
	var days []day
	rows := map[string][]float64{}
	for _, f := range files {
		content, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mock.ParseTrace(strings.NewReader(string(content)), f); err != nil {
			t.Fatal(err)
		}
		d, fractions, err := traceDay(filepath.Base(f), string(content))
		if err != nil {
			// A file with no "# region" line is not listed.
			continue
		}
		days = append(days, d)
		rows[d.File] = fractions
	}
	sortDays(days)
	return days, rows
}

// kindFleet is the fleet of deploy/kind: two servers of 250 W, eight GPUs
// from 100 to 350 W.
func kindFleet() fleet {
	return fleet{GPUs: 8, BaseMW: 500_000, GPUMinMW: 800_000, GPUMaxMW: 2_800_000, HighestLimitMW: 350_000}
}

// kindSite is the site of deploy/kind.
func kindSite() simSite {
	var s simSite
	s.PVPeakW, s.RatedACW, s.Battery.CapacityWh, s.Battery.ReservePct, s.Battery.StartSoCPct = 10000, 5000, 32000, 10, 100
	return s
}

func TestRegionsAndDaysKeepTheOrderOfTheFrames(t *testing.T) {
	days, rows := repoDays(t)
	var got []string
	for _, d := range days {
		got = append(got, d.Region+": "+d.File)
	}
	want := []string{
		"Australia: aemo-solar-2019-09-07.csv",
		"Australia: aemo-solar-2019-08-18-2-days-recorded.csv",
		"Australia: aemo-solar-2020-04-25-2-days-recorded.csv",
		"Australia: aemo-solar-2020-03-18-3-days-recorded.csv",
		"Australia: aemo-solar-2020-04-24-3-days-recorded.csv",
		"Australia: aemo-solar-2019-08-20-5-days-recorded.csv",
		"Australia: aemo-solar-2020-04-22-5-days-recorded.csv",
		"Australia: aemo-solar-2020-03-16-7-days-recorded.csv",
		"Australia: aemo-solar-2020-04-20-7-days-recorded.csv",
		"Australia: aemo-solar-2019-09-07-three-days.csv",
		"Nordics: fmi-helsinki-2017-06-22-3-days-recorded.csv",
		"Nordics: fmi-helsinki-2019-03-01-3-days-recorded.csv",
		"Nordics: fmi-helsinki-2017-12-07-3-days-recorded.csv",
		"Nordics: fmi-helsinki-2016-06-16-7-days-recorded.csv",
		"Nordics: fmi-helsinki-2016-12-19-7-days-recorded.csv",
		"Nordics: fmi-helsinki-2018-03-06-7-days-recorded.csv",
		"Nordics: calculated-helsinki-2025-06-21.csv",
		"Nordics: calculated-helsinki-2025-03-21.csv",
		"Nordics: calculated-helsinki-2025-12-21.csv",
		"Central Asia: pvgis-tashkent-2023-06-15-3-days-weather.csv",
		"Central Asia: pvgis-tashkent-2023-12-11-3-days-weather.csv",
		"Central Asia: pvgis-tashkent-2023-06-18-7-days-weather.csv",
		"Central Asia: pvgis-tashkent-2023-12-08-7-days-weather.csv",
		"Central Asia: pvgis-almaty-2023-06-02-3-days-weather.csv",
		"Central Asia: pvgis-almaty-2023-12-04-3-days-weather.csv",
		"Central Asia: pvgis-almaty-2023-06-07-7-days-weather.csv",
		"Central Asia: pvgis-almaty-2023-12-09-7-days-weather.csv",
		"Central Asia: pvgis-astana-2023-12-18-7-days-weather.csv",
		"Central Asia: calculated-tashkent-2025-06-21.csv",
		"Central Asia: calculated-tashkent-2025-12-21.csv",
		"Central Asia: calculated-almaty-2025-06-21.csv",
		"Central Asia: calculated-almaty-2025-12-21.csv",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the days in order:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	choose := func(file string) *choosePage {
		t.Helper()
		d := chooseDay(days, "", file)
		view := &choosePage{}
		fillChoose(view, days, planOf(sun{day: d, fractions: rows[d.File]}, kindFleet(), kindSite()), 144)
		return view
	}
	view := choose("calculated-helsinki-2025-12-21.csv")
	var regions []string
	for _, r := range view.Regions {
		regions = append(regions, r.Label)
	}
	if strings.Join(regions, ", ") != "Australia, Nordics, Central Asia" {
		t.Errorf("regions %q", regions)
	}
	var lines []string
	for _, d := range view.Days {
		lines = append(lines, d.Name+" / "+d.Line+" / "+d.Tag)
	}
	if want := "Three typical June days / 22 to 25 Jun 2017, 6 full-sun hours a day / Recorded|" +
		"Three typical March days / 1 to 4 Mar 2019, 2.3 full-sun hours a day / Recorded|" +
		"Three typical December days / 7 to 10 Dec 2017, 0.06 full-sun hours a day / Recorded|" +
		"The seven dullest June days / 16 to 23 Jun 2016, 4 full-sun hours a day / Recorded|" +
		"Seven typical December days / 19 to 26 Dec 2016, 0.04 full-sun hours a day / Recorded|" +
		"The seven dullest March days / 6 to 13 Mar 2018, 0.01 full-sun hours a day / Recorded|" +
		"Midsummer day / Helsinki, 21 June / Calculated|Spring day / Helsinki, 21 March / Calculated|Midwinter day / Helsinki, 21 December / Calculated"; strings.Join(lines, "|") != want {
		t.Errorf("Nordics: %q", lines)
	}
	if view.Title != "Midwinter day, Helsinki" || view.Subtitle != "Calculated for a clear sky. A real day has clouds and gives less." {
		t.Errorf("title %q, subtitle %q", view.Title, view.Subtitle)
	}
	if want := "Solar data: calculated for Helsinki (60.2° N) on 21 December. Clear sky, panels tilted 40° and facing south, scaled to this site's 10 kW of panels. Not measured data."; view.Source != want {
		t.Errorf("source %q\nwant   %q", view.Source, want)
	}
	// The site's 10 kW of panels make 14 kWh on the day; the fleet draws
	// 1.3 kW at its lowest, 31 kWh a day.
	if want := "On this day the panels make about 14 kWh. The GPUs need 31 kWh a day at their lowest power, so the battery drains a little more each day."; view.Warning != want {
		t.Errorf("warning %q", view.Warning)
	}
	if got := view.Tiles[1].Note + " | " + view.Tiles[2].Note; got != "Under 6 hours of daylight | About 2 hours around midday" {
		t.Errorf("tiles %q", got)
	}

	view = choose("calculated-tashkent-2025-06-21.csv")
	lines = nil
	for _, d := range view.Days {
		lines = append(lines, d.Line)
	}
	// Weather-based runs come before the calculated days, each with its
	// city and its tag.
	var weather []string
	for _, d := range view.Days[:9] {
		weather = append(weather, d.Name+" / "+d.Line+" / "+d.Tag)
	}
	if want := "Three typical June days / Tashkent, 15 to 18 Jun 2023, 6.1 full-sun hours a day / From weather records|" +
		"Three typical December days / Tashkent, 11 to 14 Dec 2023, 3.1 full-sun hours a day / From weather records|" +
		"The seven dullest June days / Tashkent, 18 to 25 Jun 2023, 5.8 full-sun hours a day / From weather records|" +
		"The seven dullest December days / Tashkent, 8 to 15 Dec 2023, 2.7 full-sun hours a day / From weather records|" +
		"Three typical June days / Almaty, 2 to 5 Jun 2023, 4.9 full-sun hours a day / From weather records|" +
		"Three typical December days / Almaty, 4 to 7 Dec 2023, 3.9 full-sun hours a day / From weather records|" +
		"The seven dullest June days / Almaty, 7 to 14 Jun 2023, 4.8 full-sun hours a day / From weather records|" +
		"The seven dullest December days / Almaty, 9 to 16 Dec 2023, 3.4 full-sun hours a day / From weather records|" +
		"The seven dullest December days / Astana, 18 to 25 Dec 2023, 1.2 full-sun hours a day / From weather records"; strings.Join(weather, "|") != want {
		t.Errorf("Central Asia, from weather records: %q", weather)
	}
	lines = lines[9:]
	if want := "Tashkent, Uzbekistan, 21 June|Tashkent, Uzbekistan, 21 December|Almaty, Kazakhstan, 21 June|Almaty, Kazakhstan, 21 December"; strings.Join(lines, "|") != want {
		t.Errorf("Central Asia: %q", lines)
	}
	if view.Title != "Summer day, Tashkent" {
		t.Errorf("title %q", view.Title)
	}

	// A run worked out by PVGIS says so, and says it is not a recording.
	view = choose("pvgis-astana-2023-12-18-7-days-weather.csv")
	if want := "The seven dullest December days, Astana"; view.Title != want {
		t.Errorf("title %q", view.Title)
	}
	if want := "Seven days, from 18 December 2023 to 25 December 2023. Hourly output worked out by PVGIS from satellite and weather records for these dates. Not a recording of a plant."; view.Subtitle != want {
		t.Errorf("subtitle %q", view.Subtitle)
	}
	if want := "Solar data: PVGIS 5.3 hourly data, PVGIS-ERA5. PVGIS © European Union, 2001-2026. Worked out for Astana (51.2° N), panels tilted 42° and facing south, scaled to this site's 10 kW of panels. Not measured data."; view.Source != want {
		t.Errorf("source %q\nwant   %q", view.Source, want)
	}
	// An hour a row: each day's own sun, from its 24 rows.
	if got := view.Tiles[4].Label + ": " + view.Tiles[4].Value + ", " + view.Tiles[4].Note; got != "Day 4: 0.21 full-sun hours, 0.51 kW at its peak" {
		t.Errorf("day 4 %q", got)
	}

	// A day made from public data links to its page; a
	// calculated day has none.
	for _, d := range days {
		v := choose(d.File)
		want := ""
		switch {
		case strings.HasPrefix(d.File, "aemo-solar-"):
			want = "https://doi.org/10.5281/zenodo.4656027"
		case strings.HasPrefix(d.File, "fmi-helsinki-"):
			want = "https://fmi.b2share.csc.fi/records/238fk-zyw57"
		case strings.HasPrefix(d.File, "pvgis-"):
			want = "https://re.jrc.ec.europa.eu/pvg_tools/en/#HR"
		}
		if v.SourceURL != want {
			t.Errorf("%s: source link %q, want %q", d.File, v.SourceURL, want)
		}
	}

	// The Helsinki midwinter day and the two dullest short Australian runs
	// have too little sun for the kind site; every day can be started.
	tooLittle := map[string]bool{
		"calculated-helsinki-2025-12-21.csv":        true,
		"aemo-solar-2020-04-25-2-days-recorded.csv": true,
		"aemo-solar-2020-04-24-3-days-recorded.csv": true,
		// Helsinki's measured March and December runs.
		"fmi-helsinki-2019-03-01-3-days-recorded.csv": true,
		"fmi-helsinki-2018-03-06-7-days-recorded.csv": true,
		"fmi-helsinki-2017-12-07-3-days-recorded.csv": true,
		"fmi-helsinki-2016-12-19-7-days-recorded.csv": true,
		// December from weather records: both of Tashkent's runs, and
		// Astana's.
		"pvgis-tashkent-2023-12-11-3-days-weather.csv": true,
		"pvgis-tashkent-2023-12-08-7-days-weather.csv": true,
		"pvgis-astana-2023-12-18-7-days-weather.csv":   true,
	}
	for _, d := range days {
		v := choose(d.File)
		if (v.Warning != "") != tooLittle[d.File] {
			t.Errorf("%s: warning %q", d.File, v.Warning)
		}
		if v.StartProblem != "" {
			t.Errorf("%s: %q", d.File, v.StartProblem)
		}
		// Recorded days keep their date and step.
		if d.Region == "Australia" && v.Title == "" {
			t.Errorf("%s: no title", d.File)
		}
	}
}

func TestATashkentDayStoresItsOwnClockOnTheControllers(t *testing.T) {
	days, rows := repoDays(t)
	d := chooseDay(days, "", "calculated-tashkent-2025-06-21.csv")
	pl := planOf(sun{day: d, fractions: rows[d.File]}, kindFleet(), kindSite())
	if !pl.carries || pl.batteryUntil == "" {
		t.Fatalf("the plan: %+v", pl.batteryUntil)
	}
	brisbane, err := time.LoadLocation("Australia/Brisbane")
	if err != nil {
		t.Fatal(err)
	}
	// Brisbane is five hours ahead of Tashkent.
	at, _ := time.Parse("15:04", pl.batteryUntil)
	want := at.Add(5 * time.Hour).Format("15:04")
	if got := d.onClock(pl.batteryUntil, brisbane); got != want {
		t.Errorf("battery_until %s on the day's clock is %s on the controller's, want %s", pl.batteryUntil, got, want)
	}
	// A trace on the controller's own clock is stored as it is.
	aus := chooseDay(days, "", "aemo-solar-2019-09-07.csv")
	if got := aus.onClock("07:30", brisbane); got != "07:30" {
		t.Errorf("the recorded day's 07:30 is %s on the controller's clock", got)
	}
	if got := d.onClock("", brisbane); got != "" {
		t.Errorf("no time is %q", got)
	}
}
