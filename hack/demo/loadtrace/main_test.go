// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// flatDays is a recording with one hourly day per number of watts, from a
// date on, each day flat at its number.
func flatDays(first string, watts ...float64) *recording {
	r := &recording{file: "test", source: "a test", sourceURL: "https://example.com", use: "a test load", place: "Nowhere", stepSeconds: 3600,
		caption: "A test meter, nowhere", licence: "CC BY 4.0"}
	at, _ := time.Parse("2006-01-02", first)
	for i, w := range watts {
		d := loadDay{date: at.AddDate(0, 0, i).Format("2006-01-02"), clock: "+01:00", joined: i+1 < len(watts)}
		for range 24 {
			d.watts = append(d.watts, w)
		}
		r.days = append(r.days, d)
	}
	return r
}

func TestTheThreeRunsAreChosenByRule(t *testing.T) {
	// Two weeks from Monday 2024-01-01. The second Wednesday is the
	// busiest day and the first Saturday comes close.
	r := flatDays("2024-01-01", 50, 30, 40, 20, 60, 95, 10, 45, 35, 100, 25, 55, 15, 5)
	if err := r.setPeak(); err != nil {
		t.Fatal(err)
	}
	// The weekdays' watts in order: 20 25 30 35 40 45 50 55 60 100. Of ten
	// the median is the lower of the two in the middle: 40, on 3 January.
	if i, err := r.typicalWeekday(); err != nil || r.days[i].date != "2024-01-03" {
		t.Errorf("typical weekday: %v %v, want 2024-01-03", r.days[i].date, err)
	}
	if i, err := r.busiestDay(); err != nil || r.days[i].date != "2024-01-10" {
		t.Errorf("busiest day: %v %v, want 2024-01-10", r.days[i].date, err)
	}
	// Of two weeks the typical one is the lower: the second, 280 against
	// 305.
	if i, err := r.typicalWeek(); err != nil || r.days[i].date != "2024-01-08" {
		t.Errorf("typical week: %v %v, want from 2024-01-08", r.days[i].date, err)
	}

	// An unfit day is never chosen, and no week holds it.
	r.days[9].unfit = "a gap"
	if i, _ := r.busiestDay(); r.days[i].date != "2024-01-06" {
		t.Errorf("busiest day with the 10th unfit: %s, want 2024-01-06", r.days[i].date)
	}
	if i, _ := r.typicalWeek(); r.days[i].date != "2024-01-01" {
		t.Errorf("typical week with the 10th unfit: from %s, want from 2024-01-01", r.days[i].date)
	}
	// Nor does a week whose days do not follow one another.
	r.days[2].joined = false
	if _, err := r.typicalWeek(); err == nil {
		t.Error("typical week with a break in the only fit week: want an error")
	}
}

func TestConvertWritesTraceFilesThatSayWhatTheyHold(t *testing.T) {
	r := flatDays("2024-01-01", 50, 30, 40, 20, 60, 95, 10)
	// One reading in a thousand and more above the rest: the peak is the
	// 99.9th percentile, 95 W, and the reading above it is written as 1.
	r.days[5].watts[12] = 400
	if err := r.setPeak(); err != nil {
		t.Fatal(err)
	}
	if r.peakW != 95 {
		t.Fatalf("peak %v W, want 95", r.peakW)
	}
	dir := t.TempDir()
	var out bytes.Buffer
	if err := r.convert(&out, dir); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%v; convert said:\n%s", err, out.String())
		}
		return string(b)
	}
	day := read("load-test-2024-01-03-typical-weekday.csv")
	for _, want := range []string{
		"# source: a test\n", "# source_url: https://example.com\n# caption: A test meter, nowhere\n# licence: CC BY 4.0\n", "# name: A typical weekday\n", "# use: a test load\n", "# kind: recorded\n",
		"# date: 2024-01-03\n# clock: +01:00\n# step_seconds: 3600\n# peak_w: 95\nt_seconds,load_fraction\n0,0.4211\n3600,0.4211\n",
	} {
		if !strings.Contains(day, want) {
			t.Errorf("the typical weekday's file has no %q:\n%s", want, day[:min(len(day), 400)])
		}
	}
	if strings.Contains(day, "# days") || strings.Contains(day, "# note") || strings.Count(day, "\n") != 13+24 {
		t.Errorf("the typical weekday's file: want no days line, no note and 24 rows:\n%s", day[:min(len(day), 400)])
	}
	busiest := read("load-test-2024-01-06-busiest-day.csv")
	if !strings.Contains(busiest, "# note: 1 of the 24 readings are above the peak and written as 1.\n") || !strings.Contains(busiest, "\n43200,1.0000\n") {
		t.Errorf("the busiest day's file does not say its reading above the peak:\n%s", busiest[:min(len(busiest), 500)])
	}
	week := read("load-test-2024-01-01-typical-week.csv")
	if !strings.Contains(week, "# days: 7\n") || !strings.HasSuffix(week, fmt.Sprintf("\n%d,0.1053\n", 7*86400-3600)) {
		t.Errorf("the week's file: want \"# days: 7\" and seven days of rows; it ends %q", week[max(len(week)-40, 0):])
	}
}

// workbook is a workbook like the charging station's: one sheet per plug,
// a row per minute from a time on, power only where a plug has some.
// plugs maps a minute's index to its watts.
func workbook(t *testing.T, start time.Time, minutes []int, plugs ...map[int]float64) *zip.Reader {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	add := func(name, content string) {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(content))
	}
	add("xl/sharedStrings.xml", `<sst><si><t>Date and time</t></si><si><t>CCS</t></si><si><t>P (W)</t></si><si><t>CCS1</t></si></sst>`)
	for n, plug := range plugs {
		var b strings.Builder
		b.WriteString(`<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c><c r="D1" t="s"><v>2</v></c></row>`)
		for i, m := range minutes {
			days := start.Add(time.Duration(m)*time.Minute).Sub(_excelEpoch).Minutes() / (24 * 60)
			fmt.Fprintf(&b, `<row r="%d"><c r="A%d" s="4"><v>%.12f</v></c><c r="B%d" t="s"><v>3</v></c>`, i+2, i+2, days, i+2)
			if p, ok := plug[i]; ok {
				fmt.Fprintf(&b, `<c r="D%d"><v>%g</v></c>`, i+2, p)
			}
			b.WriteString(`</row>`)
		}
		b.WriteString(`</sheetData></worksheet>`)
		add(fmt.Sprintf("xl/worksheets/sheet%d.xml", n+1), b.String())
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func TestTheChargingStationsWorkbook(t *testing.T) {
	// Six days from Thursday 27 October 2022, with the hour that comes
	// twice on Sunday the 30th: the clock goes back from 02:59 to 02:00.
	start := time.Date(2022, 10, 27, 0, 0, 0, 0, time.UTC)
	var minutes []int
	for m := 0; m < 6*1440; m++ {
		minutes = append(minutes, m)
		if m == 3*1440+179 {
			for again := 3*1440 + 120; again < 3*1440+180; again++ {
				minutes = append(minutes, again)
			}
		}
	}
	// index is where a day's minute is in the rows: after the Sunday's
	// second hour, 60 rows further.
	index := func(day, minute int) int {
		i := day*1440 + minute
		if day > 3 {
			i += 60
		}
		return i
	}
	// Both plugs charge at 10:00 on the first three days and on the
	// Sunday; one more charges on the Tuesday. Nothing on the Monday.
	one := map[int]float64{index(0, 600): 50000, index(1, 600): 60000, index(2, 600): 30000, index(3, 600): 10000, index(5, 601): 20000}
	two := map[int]float64{index(0, 600): 25000, index(1, 601): 40000}
	// Twenty minutes more, so that the 99.9th percentile is above zero.
	for m := 700; m < 720; m++ {
		one[index(1, m)] = 5000
	}
	plugs, err := readStation(workbook(t, start, minutes, one, two))
	if err != nil {
		t.Fatalf("readStation: %v", err)
	}
	r, err := stationRecording(plugs)
	if err != nil {
		t.Fatalf("stationRecording: %v", err)
	}
	if len(r.days) != 6 || r.stepSeconds != 60 {
		t.Fatalf("%d days at a step of %d s, want 6 days of minutes", len(r.days), r.stepSeconds)
	}
	// The two plugs are added in the minute they share, and a minute with
	// no power is 0 W.
	if d := r.days[0]; d.watts[600] != 75000 || d.watts[601] != 0 || len(d.watts) != 1440 {
		t.Errorf("27 October at 10:00 and 10:01: %v and %v W in %d rows, want 75000 and 0 in 1440", d.watts[600], d.watts[601], len(d.watts))
	}
	if d := r.days[1]; d.watts[600] != 60000 || d.watts[601] != 40000 {
		t.Errorf("28 October at 10:00 and 10:01: %v and %v W, want 60000 and 40000", d.watts[600], d.watts[601])
	}
	for i, want := range []string{
		"next to a day with no charging", // nothing is known of the day before the first
		"", "",
		"the clocks change on this day",
		"no charging all day",
		"next to a day with no charging",
	} {
		d := r.days[i]
		if (want == "") != (d.unfit == "") || !strings.Contains(d.unfit, want) {
			t.Errorf("%s: unfit %q, want %q", d.date, d.unfit, want)
		}
	}
	// Summer time until the change, winter time after it.
	if r.days[1].clock != "+02:00" || r.days[5].clock != "+01:00" {
		t.Errorf("clocks %s and %s, want +02:00 before the change and +01:00 after", r.days[1].clock, r.days[5].clock)
	}

	// A workbook whose clock does not step on the day is not on Swiss
	// local time, and is refused.
	var plain []int
	for m := range 6 * 1440 {
		plain = append(plain, m)
	}
	plugs, err = readStation(workbook(t, start, plain, map[int]float64{600: 1000}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stationRecording(plugs); err == nil || !strings.Contains(err.Error(), "not Swiss local time") {
		t.Errorf("a workbook with no clock change: %v, want it refused", err)
	}
}

func TestTheOfficeBuildingsMeter(t *testing.T) {
	// Five days from Friday 11 March 2016; the clocks go forward on the
	// 13th. The building's column is the third, and the 14th has an hour
	// with no reading.
	var b strings.Builder
	b.WriteString("timestamp,Another_office,Hog_office_Shon\n")
	start := time.Date(2016, 3, 11, 0, 0, 0, 0, time.UTC)
	for h := range 5 * 24 {
		at := start.Add(time.Duration(h) * time.Hour)
		reading := "100.5"
		if h == 3*24+7 {
			reading = ""
		}
		fmt.Fprintf(&b, "%s,1,%s\n", at.Format("2006-01-02 15:04:05"), reading)
	}
	r, err := parseOffice(strings.NewReader(b.String()), _officeColumn)
	if err != nil {
		t.Fatalf("parseOffice: %v", err)
	}
	if len(r.days) != 5 || r.stepSeconds != 3600 || r.peakW != 100500 {
		t.Fatalf("%d days, step %d s, peak %v W; want 5 days of hours and 100.5 kWh an hour as 100500 W", len(r.days), r.stepSeconds, r.peakW)
	}
	for i, want := range []string{"", "", "the clocks change on this day", "1 hours have no reading", ""} {
		d := r.days[i]
		if (want == "") != (d.unfit == "") || !strings.Contains(d.unfit, want) {
			t.Errorf("%s: unfit %q, want %q", d.date, d.unfit, want)
		}
	}
	// The hour with no reading is not filled.
	if n := len(r.days[3].watts); n != 23 {
		t.Errorf("the day with a gap holds %d readings, want the 23 the file has", n)
	}
	if r.days[0].clock != "-06:00" || r.days[4].clock != "-05:00" {
		t.Errorf("clocks %s and %s, want -06:00 before the change and -05:00 after", r.days[0].clock, r.days[4].clock)
	}
	if _, err := parseOffice(strings.NewReader("timestamp,Another_office\n"), _officeColumn); err == nil {
		t.Error("a file without the building's column: want an error")
	}
}

func TestTheApartmentGaragesMeter(t *testing.T) {
	// Four days from Friday 29 March 2019; the clocks go forward on the
	// 31st, so its hour from 02:00 is not in the file. The 1st of April
	// has a reading the file writes as NA. The columns after AMS_kWh are
	// worked out, not measured: they hold other numbers and are not read.
	var b strings.Builder
	b.WriteString("date_from;date_to;month;AMS_kWh;Synthetic_3_6kW;Synthetic_7_2kW;Simultaneous_if_3_6kW\r\n")
	start := time.Date(2019, 3, 29, 0, 0, 0, 0, time.UTC)
	for h := range 4 * 24 {
		at := start.Add(time.Duration(h) * time.Hour)
		if at.Day() == 31 && at.Hour() == 2 {
			continue
		}
		reading := "2,5"
		if at.Day() == 1 && at.Hour() == 7 {
			reading = "NA"
		}
		fmt.Fprintf(&b, "%s;%s;Mar;%s;99;99;9\r\n", at.Format("02.01.2006 15:04"), at.Add(time.Hour).Format("02.01.2006 15:04"), reading)
	}
	r, err := parseApartments(strings.NewReader(b.String()))
	if err != nil {
		t.Fatalf("parseApartments: %v", err)
	}
	if len(r.days) != 4 || r.stepSeconds != 3600 || r.peakW != 2500 {
		t.Fatalf("%d days, step %d s, peak %v W; want 4 days of hours and 2.5 kWh an hour as 2500 W", len(r.days), r.stepSeconds, r.peakW)
	}
	for i, want := range []string{"", "", "the clocks change on this day", "1 hours have no reading"} {
		d := r.days[i]
		if (want == "") != (d.unfit == "") || !strings.Contains(d.unfit, want) {
			t.Errorf("%s: unfit %q, want %q", d.date, d.unfit, want)
		}
	}
	// The hour with no reading is not filled.
	if n := len(r.days[3].watts); n != 23 {
		t.Errorf("the day with a gap holds %d readings, want the 23 the file has", n)
	}
	if r.days[0].clock != "+01:00" || r.days[3].clock != "+02:00" {
		t.Errorf("clocks %s and %s, want +01:00 before the change and +02:00 after", r.days[0].clock, r.days[3].clock)
	}
	if r.caption == "" || len(strings.Fields(r.caption)) > 10 || r.licence != "CC BY 4.0" || !strings.HasPrefix(r.sourceURL, "https://") {
		t.Errorf("caption %q, licence %q, link %q: want a caption of ten words or fewer, CC BY 4.0 and an https link", r.caption, r.licence, r.sourceURL)
	}
	if _, err := parseApartments(strings.NewReader("date_from;date_to;month;Synthetic_3_6kW\n")); err == nil {
		t.Error("a file without the meter's column: want an error")
	}
}
