package console

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// recordedRun is a recording of a run of two days: three days of hourly
// rows, with sun from 06:00 to 18:00 on day 1, from 08:00 to 16:00 on
// day 2 and none on day 3. Day n's sun is at 1/n of the solar peak.
func recordedRun(extra string) string {
	var b strings.Builder
	b.WriteString("# source: Made for the tests.\n# name: Two recorded days\n# region: North\n# place: the north\n# kind: recorded\n# days: 2\n" +
		extra + "# date: 2019-09-07\n# clock: +10:00\n# step_seconds: 3600\n# peak_mw: 1\nt_seconds,pv_fraction\n")
	for h := range 72 {
		v, hour := 0.0, h%24
		switch h / 24 {
		case 0:
			if hour >= 6 && hour < 18 {
				v = 1
			}
		case 1:
			if hour >= 8 && hour < 16 {
				v = 0.5
			}
		}
		fmt.Fprintf(&b, "%d,%g\n", h*3600, v)
	}
	return b.String()
}

// Recorded data comes first in a region, then data worked out from
// weather records, then calculated and scaled days.
func TestDaysAreListedByKind(t *testing.T) {
	days := []day{
		{File: "calculated", Region: "North", Kind: "calculated", Days: 1, FullHours: 9},
		{File: "scaled", Region: "North", Kind: "scaled", Days: 3, FullHours: 8},
		{File: "weather", Region: "North", Kind: "weather", Days: 1, FullHours: 3, Latitude: 50},
		{File: "recorded", Region: "North", Kind: "recorded", Days: 1, FullHours: 2, Latitude: 60},
	}
	sortDays(days)
	var got []string
	for _, d := range days {
		got = append(got, d.File)
	}
	if want := "recorded weather calculated scaled"; strings.Join(got, " ") != want {
		t.Errorf("order %q, want %q", strings.Join(got, " "), want)
	}
}

func TestSourceURLTakesAPlainHTTPSAddressOnly(t *testing.T) {
	for raw, want := range map[string]string{
		"https://doi.org/10.5281/zenodo.4656027": "https://doi.org/10.5281/zenodo.4656027",
		" https://example.org/data ":             "https://example.org/data",
		"http://example.org/data":                "",
		"javascript:alert(1)":                    "",
		"https://user:secret@example.org/":       "",
		"example.org/data":                       "",
		"":                                       "",
	} {
		if got := sourceURL(raw); got != want {
			t.Errorf("sourceURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestARecordingOfSeveralDaysShowsEachDaysOwnSun(t *testing.T) {
	d, fractions, err := traceDay("two-days-recorded.csv", recordedRun(""))
	if err != nil {
		t.Fatal(err)
	}
	if !d.recorded() || d.Days != 2 || len(d.Each) != 3 || d.Rows() != 72 || len(fractions) != 72 {
		t.Fatalf("days %d, %d days of rows, %d rows, %d fractions", d.Days, len(d.Each), d.Rows(), len(fractions))
	}
	sn := sun{day: d, fractions: fractions}

	// The sun at a site time is the row of that day.
	at := func(day, hour int) time.Time { return d.Date.AddDate(0, 0, day-1).Add(time.Duration(hour) * time.Hour) }
	for _, tc := range []struct {
		day, hour int
		want      float64
	}{{1, 12, 1}, {2, 7, 0}, {2, 12, 0.5}, {3, 12, 0}, {4, 12, 1}} {
		if got := sn.At(at(tc.day, tc.hour)); got != tc.want {
			t.Errorf("day %d at %02d:00: %v, want %v", tc.day, tc.hour, got, tc.want)
		}
	}
	// The run's settings come from day 1 alone.
	if first, last, ok := sn.Carries(0.4); !ok || first != 6*3600 || last != 17*3600 {
		t.Errorf("carries from %d to %d (%v), want day 1's 06:00 to 17:00", first, last, ok)
	}
	if got := sn.Mean(36*3600, 37*3600); got != 0.5 {
		t.Errorf("mean at noon of day 2: %v, want 0.5", got)
	}
	// Day 3 has no sun: the night after day 2 runs to the end.
	nights := d.nights(at(1, 14), at(3, 14))
	want := [][2]time.Time{{at(1, 18), at(2, 8)}, {at(2, 16), at(3, 14)}}
	if len(nights) != 2 || !nights[0][0].Equal(want[0][0]) || !nights[0][1].Equal(want[0][1]) ||
		!nights[1][0].Equal(want[1][0]) || !nights[1][1].Equal(want[1][1]) {
		t.Errorf("nights %v, want %v", nights, want)
	}
	if !d.Night(at(2, 7)) || d.Night(at(1, 7)) || !d.Night(at(3, 12)) {
		t.Error("night: want 07:00 dark on day 2, light on day 1, and day 3 dark at noon")
	}

	view := &choosePage{}
	fillChoose(view, []day{d}, planOf(sn, kindFleet(), kindSite()), 144)
	if want := "Two recorded days, from 7 September 2019 to 9 September 2019."; view.Title != "Two recorded days" || view.Subtitle != want {
		t.Errorf("title %q, subtitle %q, want %q", view.Title, view.Subtitle, want)
	}
	var tiles []string
	for _, tl := range view.Tiles {
		tiles = append(tiles, tl.Label+": "+tl.Value+", "+tl.Note)
	}
	if want := "Runs for: 2 days, 14:00 on day 1 to 14:00 on day 3|Day 1: 12 full-sun hours, 10 kW at its peak|Day 2: 4 full-sun hours, 5 kW at its peak"; strings.Join(tiles, "|") != want {
		t.Errorf("tiles %q\nwant  %q", strings.Join(tiles, "|"), want)
	}
	if want := "7 to 9 Sep 2019, 8 full-sun hours a day"; view.Days[0].Line != want {
		t.Errorf("list line %q, want %q", view.Days[0].Line, want)
	}
	// The chart draws all the rows: day 2's noon is at half the height
	// of day 1's. The run is 48 hours from 14:00, one point every 20 min.
	if len(view.Chart.Midnights) != 2 || !strings.Contains(view.Chart.Description, "day 1 peaks at 10 kilowatts and day 2 peaks at 5 kilowatts") {
		t.Errorf("chart: midnights %v, %q", view.Chart.Midnights, view.Chart.Description)
	}

	// A recording of several days that is also scaled, or whose days do
	// not match its rows, is not a day of the list.
	for _, extra := range []string{"# day_scale_pct: 100, 50, 100\n", "# days: 5\n"} {
		if _, _, err := traceDay("bad.csv", recordedRun(extra)); err == nil {
			t.Errorf("with %q: no error", strings.TrimSpace(extra))
		}
	}
}
