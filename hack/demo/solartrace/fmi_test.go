// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/mock"
)

// _fmiFixture is the real file's header and its rows from 2018-04-25
// 22:01 to 2018-04-29 22:00 UTC: four whole days on the clock +02:00. On
// the last of them the file has no reading of the output all day, and
// does not mark it as snow or as bad.
const _fmiFixture = "testdata/fmi-helsinki-2018-04-26-four-days.csv.gz"

func TestFMIReadsTheRealHeaderAndRows(t *testing.T) {
	d, err := loadFMI(_fmiFixture)
	if err != nil {
		t.Fatal(err)
	}
	if d.file != "fmi-helsinki" || d.kind != "recorded" || d.region != "Nordics" || d.place != "Helsinki, Finland" ||
		d.clock != "+02:00" || d.stepSeconds != 60 || d.sourceURL != "https://fmi.b2share.csc.fi/records/238fk-zyw57" {
		t.Errorf("the dataset: %+v", *d)
	}
	// The peak is the 99.9th percentile of the fixture's minutes.
	if math.Abs(d.peakMW-0.0198224) > 1e-9 {
		t.Errorf("peak %v MW, want 0.0198224", d.peakMW)
	}
	var got []string
	for _, day := range d.days {
		got = append(got, fmt.Sprintf("%s %.2f %q %v", day.date, day.fullHours, day.unfit, day.joined))
	}
	want := []string{
		`2018-04-26 5.07 "" true`, `2018-04-27 4.76 "" true`, `2018-04-28 3.74 "" true`,
		`2018-04-29 0.00 "638 minutes of daylight in a row with no reading" false`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("days:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The row stamped 10:01:00 UTC on 26 April, 17078.6 W, covers the
	// minute from 12:00 on the clock +02:00.
	if got, want := d.days[0].fractions[12*60], 17078.6/19822.4; math.Abs(got-want) > 1e-9 {
		t.Errorf("12:00 on 26 April is %v, want %v", got, want)
	}
	// No reading at night is no output.
	if d.days[0].fractions[0] != 0 || d.days[0].fractions[23*60+59] != 0 {
		t.Error("midnight is not at zero")
	}

	// windows and convert work as for the Australian recording.
	var out strings.Builder
	if err := listWindows(&out, d, 1, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"2018-04-26             4.91        4.76\n", "2018-04-27             4.25        3.74\n",
		"typical: 2018-04-26", "dullest: 2018-04-27",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("windows -days 1 does not say %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "2018-04-28 ") {
		t.Errorf("a run holds the day with the gap:\n%s", out.String())
	}
	// -month: no day of the fixture is in May.
	if err := listWindows(&out, d, 1, "05"); err == nil {
		t.Error("windows -month 05: got no error")
	}
	out.Reset()
	if err := listDays(&out, d, "04"); err != nil || strings.Count(out.String(), "2018-04-") != 4 {
		t.Errorf("list -month 04: %v\n%s", err, out.String())
	}

	dir := t.TempDir()
	if err := convertRun(&out, d, "2018-04-26", 2, "Three test days", dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "fmi-helsinki-2018-04-26-2-days-recorded.csv")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	head, rows, _ := strings.Cut(string(raw), "t_seconds,pv_fraction\n")
	for _, want := range []string{
		"# source: " + _fmiSource + "\n", "# source_url: https://fmi.b2share.csc.fi/records/238fk-zyw57\n# caption: Solar system output, Helsinki (FMI)\n# licence: CC BY\n",
		"# name: Three test days\n# region: Nordics\n# place: Helsinki, Finland\n# kind: recorded\n# days: 2\n",
		"# latitude: 60.20\n# panel_tilt_degrees: 15\n# date: 2018-04-26\n# clock: +02:00\n# step_seconds: 60\n# peak_mw: 0.0198224\n",
	} {
		if !strings.Contains(head, want) {
			t.Errorf("the file's \"#\" lines do not have %q:\n%s", want, head)
		}
	}
	if lines := strings.Split(strings.TrimSpace(rows), "\n"); len(lines) != 3*1440 || lines[12*60] != "43200,0.8616" {
		t.Errorf("%d rows, 12:00 is %q; want three days and 43200,0.8616", len(lines), lines[12*60])
	}
	if trace, err := mock.LoadTrace(path); err != nil || trace.Days() != 3 {
		t.Errorf("the simulator reads the file as %v, %v", trace, err)
	}
	if err := convertRun(&out, d, "2018-04-27", 2, "", dir); err == nil || !strings.Contains(err.Error(), "no reading") {
		t.Errorf("a run over the day with the gap: got %v", err)
	}
}

// fmiRows writes a file of whole UTC days with the real file's column
// names. Each day is a function of the minute of the day that gives the
// output in watts (below zero for no reading), the global radiation, the
// snow mark and the quality mark.
func fmiRows(days ...func(minute int) (watts, ghi float64, snow, qc int)) string {
	var b strings.Builder
	b.WriteString("#\n# a test\n#\nutctime;fmisid;stationname;GLOB_PT1M_AVG;pv_inv_out;vis_SnoP;dataQC;Remarks\n")
	start := time.Date(2020, 1, 31, 22, 1, 0, 0, time.UTC)
	for d, day := range days {
		for m := range 1440 {
			watts, ghi, snow, qc := day(m)
			pv := ""
			if watts >= 0 {
				pv = fmt.Sprintf("%g", watts)
			}
			fmt.Fprintf(&b, "%s;1;Test;%g;%s;%d;%d;a remark; with a semicolon\n",
				start.Add(time.Duration(d*1440+m)*time.Minute).Format(_fmiTime), ghi, pv, snow, qc)
		}
	}
	return b.String()
}

// sunny is a day with light and output from 08:00 to 16:00 on the clock
// +02:00, and no reading outside it.
func sunny(m int) (float64, float64, int, int) {
	if m >= 8*60 && m < 16*60 {
		return 1000, 400, 0, 1
	}
	return -1, 0, 0, 1
}

func TestFMISnowIsKeptAndGapsAndBadDataAreNot(t *testing.T) {
	text := fmiRows(
		sunny,
		// Under snow the inverter does not start: light and no reading.
		func(m int) (float64, float64, int, int) {
			_, ghi, _, _ := sunny(m)
			return -1, ghi, 4, 1
		},
		// Eleven minutes of daylight with no reading, and no snow.
		func(m int) (float64, float64, int, int) {
			w, ghi, _, _ := sunny(m)
			if m >= 12*60 && m < 12*60+11 {
				w = -1
			}
			return w, ghi, 0, 1
		},
		// Ten minutes is not a gap.
		func(m int) (float64, float64, int, int) {
			w, ghi, _, _ := sunny(m)
			if m >= 12*60 && m < 12*60+10 {
				w = -1
			}
			return w, ghi, 1, 1
		},
		// Marked as bad.
		func(m int) (float64, float64, int, int) {
			w, ghi, _, _ := sunny(m)
			return w, ghi, 0, 0
		},
	)
	d, err := parseFMI(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, day := range d.days {
		got = append(got, fmt.Sprintf("%s %.2f %q %q", day.date, day.fullHours, day.unfit, day.said()))
	}
	want := []string{
		`2020-02-01 8.00 "" ""`,
		`2020-02-02 0.00 "" "snow on the modules (vis_SnoP 4)"`,
		`2020-02-03 7.82 "11 minutes of daylight in a row with no reading" ""`,
		`2020-02-04 7.83 "" ""`,
		`2020-02-05 8.00 "the file marks its data as missing or bad (dataQC 0)" ""`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("days:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The run of one day from 1 February holds the snow day, and says so:
	// in what it prints, and in the trace file's "# note" line.
	var out strings.Builder
	dir := t.TempDir()
	if err := convertRun(&out, d, "2020-02-01", 1, "", dir); err != nil || !strings.Contains(out.String(), "2020-02-02   0.00 full hours  snow on the modules (vis_SnoP 4)") {
		t.Errorf("convert: %v\n%s", err, out.String())
	}
	file, err := os.ReadFile(filepath.Join(dir, "fmi-helsinki-2020-02-01-1-days-recorded.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "# days: 1\n# note: snow on the modules on 2 February\n# latitude:"; !strings.Contains(string(file), want) {
		t.Errorf("the trace file does not have %q:\n%s", want, firstLines(string(file), 12))
	}
}

// firstLines is the first n lines of text.
func firstLines(text string, n int) string {
	lines := strings.SplitN(text, "\n", n+1)
	return strings.Join(lines[:min(n, len(lines))], "\n")
}

func TestRunNoteNamesTheDaysOfEachNote(t *testing.T) {
	day := func(date, note string) wholeDay { return wholeDay{date: date, note: note, detail: "more"} }
	for _, c := range []struct {
		days []wholeDay
		want string
	}{
		{[]wholeDay{day("2020-02-01", ""), day("2020-02-02", "")}, ""},
		{[]wholeDay{day("2020-02-01", "snow"), day("2020-02-02", "snow")}, "snow on every day"},
		{[]wholeDay{day("2020-02-01", "snow")}, "snow on 1 February"},
		{[]wholeDay{day("2020-02-01", "snow"), day("2020-02-02", ""), day("2020-02-03", "snow"), day("2020-02-04", "snow")}, "snow on 1, 3 and 4 February"},
		{[]wholeDay{day("2020-01-31", "snow"), day("2020-02-01", "snow"), day("2020-02-02", "")}, "snow on 31 January and 1 February"},
		{[]wholeDay{day("2020-02-01", "snow"), day("2020-02-02", "fog"), day("2020-02-03", "snow")}, "snow on 1 and 3 February; fog on 2 February"},
	} {
		if got := runNote(c.days); got != c.want {
			t.Errorf("runNote = %q, want %q", got, c.want)
		}
	}
}

func TestFMIRefusesWhatItDoesNotExpect(t *testing.T) {
	good := fmiRows(sunny)
	for name, text := range map[string]string{
		"no output column": strings.Replace(good, "pv_inv_out", "pv_out", 1),
		"a missing minute": strings.Replace(good, "2020-01-31 22:05:00;", "2020-01-31 22:06:00;", 1),
		"a bad time":       strings.Replace(good, "2020-01-31 22:05:00;", "yesterday;", 1),
		"a bad output":     strings.Replace(good, ";1000;", ";lots;", 1),
		"no rows":          strings.SplitAfter(good, "Remarks\n")[0],
		"under a day":      strings.Join(strings.SplitAfter(good, "\n")[:500], ""),
	} {
		if _, err := parseFMI(strings.NewReader(text)); err == nil {
			t.Errorf("%s: got no error", name)
		}
	}
	if _, err := loadFMI(""); err == nil || !strings.Contains(err.Error(), "-file") {
		t.Errorf("no -file: got %v", err)
	}
}
