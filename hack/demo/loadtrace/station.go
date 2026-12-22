// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

// The charging station: "Level 3 electric vehicle charging dataset",
// Distributed Electrical Systems Laboratory (DESL), EPFL, MIT licence,
// https://github.com/DESL-EPFL/Level-3-EV-charging-dataset. A public fast
// charging station in southwestern Switzerland, two CCS plugs, one reading
// a minute from 12 April 2022 to 4 July 2023.
//
// The file is Measurement_data.xlsx: one sheet per plug, one row per minute
// of the whole period, with "P (W)", the plug's AC charging power, filled
// in only while a vehicle is charging. A row of a trace file is the sum of
// the two plugs in that minute.
//
// What the workbook shows and does not say:
//
//   - Its clock. The times step back an hour on 30 October 2022 and forward
//     an hour on 26 March 2023, the days the clocks change in Switzerland:
//     they are Swiss local time. loadStation checks this and gives every
//     day the offset of its date. The day of a change is unfit.
//   - A minute with no power. Every minute has a row, so a row with no
//     power is no gap in the file. On a day with charging it is taken as a
//     minute with no vehicle, 0 W. But 229 of the 450 days have no charging
//     at all, in stretches of up to 69 days, which a public station does
//     not have: the workbook cannot tell a day with no vehicle from a day
//     that was not recorded. So a day is fit only if it has charging and
//     so do the day before and the day after.
const (
	_stationSource = `AC charging power of a public fast charging station in southwestern Switzerland, the sum of its two CCS plugs, ` +
		`from "Level 3 electric vehicle charging dataset", Distributed Electrical Systems Laboratory (DESL), EPFL, MIT licence`
	_stationURL  = "https://github.com/DESL-EPFL/Level-3-EV-charging-dataset"
	_stationNote = "The two plugs are added minute by minute. A minute in which no vehicle charges is 0 W. " +
		"The times are Swiss local time, which the dataset does not state: its clock steps on the days the clocks change there."
	_stationTime  = "Date and time"
	_stationPower = "P (W)"
)

// _excelEpoch is day 0 of a workbook's dates.
var _excelEpoch = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)

// plugMinute is one row of a plug's sheet.
type plugMinute struct {
	// minute is the row's time in minutes since _excelEpoch, on the
	// workbook's clock.
	minute int
	watts  float64
}

// loadStation reads Measurement_data.xlsx.
func loadStation(path string) (*recording, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = z.Close() }()
	plugs, err := readStation(&z.Reader)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return stationRecording(plugs)
}

// readStation reads every sheet of the workbook as one plug.
func readStation(z *zip.Reader) ([][]plugMinute, error) {
	open := func(name string) (io.ReadCloser, error) {
		for _, f := range z.File {
			if f.Name == name {
				return f.Open()
			}
		}
		return nil, fmt.Errorf("the workbook has no %s", name)
	}
	f, err := open("xl/sharedStrings.xml")
	if err != nil {
		return nil, err
	}
	shared, err := sharedStrings(f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	var plugs [][]plugMinute
	for n := 1; ; n++ {
		name := fmt.Sprintf("xl/worksheets/sheet%d.xml", n)
		f, err := open(name)
		if err != nil {
			break
		}
		rows, err := readPlug(f, shared)
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		plugs = append(plugs, rows)
	}
	if len(plugs) == 0 {
		return nil, errors.New("the workbook has no sheet")
	}
	return plugs, nil
}

// sharedStrings reads the workbook's table of strings.
func sharedStrings(r io.Reader) ([]string, error) {
	var sst struct {
		Items []struct {
			Text  string   `xml:"t"`
			Parts []string `xml:"r>t"`
		} `xml:"si"`
	}
	if err := xml.NewDecoder(r).Decode(&sst); err != nil {
		return nil, fmt.Errorf("shared strings: %w", err)
	}
	out := make([]string, len(sst.Items))
	for i, it := range sst.Items {
		out[i] = it.Text + strings.Join(it.Parts, "")
	}
	return out, nil
}

// readPlug reads one sheet: its time and power columns, found by their
// names in the first row.
func readPlug(r io.Reader, shared []string) ([]plugMinute, error) {
	type cell struct {
		Ref   string `xml:"r,attr"`
		Type  string `xml:"t,attr"`
		Value string `xml:"v"`
	}
	type row struct {
		Cells []cell `xml:"c"`
	}
	column := func(ref string) string { return strings.TrimRight(ref, "0123456789") }

	dec := xml.NewDecoder(r)
	var out []plugMinute
	timeCol, powerCol := "", ""
	for n := 0; ; {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "row" {
			continue
		}
		var rw row
		if err := dec.DecodeElement(&rw, &start); err != nil {
			return nil, err
		}
		n++
		if n == 1 {
			for _, c := range rw.Cells {
				i, err := strconv.Atoi(c.Value)
				if c.Type != "s" || err != nil || i < 0 || i >= len(shared) {
					continue
				}
				switch shared[i] {
				case _stationTime:
					timeCol = column(c.Ref)
				case _stationPower:
					powerCol = column(c.Ref)
				}
			}
			if timeCol == "" || powerCol == "" {
				return nil, fmt.Errorf("the first row has no column %q or no column %q", _stationTime, _stationPower)
			}
			continue
		}
		var m plugMinute
		hasTime := false
		for _, c := range rw.Cells {
			if c.Value == "" {
				continue
			}
			switch column(c.Ref) {
			case timeCol:
				days, err := strconv.ParseFloat(c.Value, 64)
				if err != nil {
					return nil, fmt.Errorf("row %d: time %q is not a number of days", n, c.Value)
				}
				m.minute, hasTime = int(math.Round(days*24*60)), true
			case powerCol:
				w, err := strconv.ParseFloat(c.Value, 64)
				if err != nil || math.IsNaN(w) || w < 0 {
					return nil, fmt.Errorf("row %d: power %q is not a number of watts", n, c.Value)
				}
				m.watts = w
			}
		}
		if !hasTime {
			return nil, fmt.Errorf("row %d has no time", n)
		}
		out = append(out, m)
	}
	if len(out) == 0 {
		return nil, errors.New("the sheet has no rows")
	}
	return out, nil
}

// swissOffset is the offset from UTC of Swiss local time on a date: two
// hours from the last Sunday of March to the last Sunday of October, one
// hour otherwise. changes reports whether the clocks change on the date.
func swissOffset(date time.Time) (clock string, changes bool) {
	lastSunday := func(month time.Month) time.Time {
		d := time.Date(date.Year(), month+1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
		return d.AddDate(0, 0, -int(d.Weekday()))
	}
	spring, autumn := lastSunday(time.March), lastSunday(time.October)
	switch {
	case date.Equal(spring) || date.Equal(autumn):
		return "", true
	case date.After(spring) && date.Before(autumn):
		return "+02:00", false
	}
	return "+01:00", false
}

// stationRecording adds the plugs minute by minute and cuts the series
// into days.
func stationRecording(plugs [][]plugMinute) (*recording, error) {
	first := plugs[0]
	total := make([]float64, len(first))
	for _, p := range plugs {
		if len(p) != len(first) {
			return nil, fmt.Errorf("the sheets have %d and %d rows: want the same minutes on each", len(first), len(p))
		}
		for i, m := range p {
			if m.minute != first[i].minute {
				return nil, fmt.Errorf("row %d: the sheets are at different times", i+2)
			}
			total[i] += m.watts
		}
	}

	r := &recording{
		file: "charging-station", caption: "Public fast charging station, Switzerland", licence: "MIT", source: _stationSource, sourceURL: _stationURL, use: "fast charging",
		place: "Southwestern Switzerland", note: _stationNote, stepSeconds: 60,
	}
	const perDay = 24 * 60
	// charging says whether a date has a minute with power.
	charging := make(map[string]bool)
	for i := 0; i < len(first); {
		date := _excelEpoch.Add(time.Duration(first[i].minute) * time.Minute).Truncate(24 * time.Hour)
		day := loadDay{date: date.Format("2006-01-02")}
		whole := first[i].minute%perDay == 0
		j := i
		for ; j < len(first) && first[j].minute/perDay == first[i].minute/perDay; j++ {
			// The rows of a whole day are its minutes in order.
			whole = whole && first[j].minute-first[i].minute == j-i
			day.watts = append(day.watts, total[j])
			if total[j] > 0 {
				charging[day.date] = true
			}
		}
		clock, changes := swissOffset(date)
		day.clock = clock
		switch {
		case changes && (!whole || len(day.watts) != perDay):
			day.clock, day.unfit = "+01:00", "the clocks change on this day"
		case changes:
			return nil, fmt.Errorf("%s: the clocks change in Switzerland on this day and the workbook's do not: its times are not Swiss local time", day.date)
		case !whole || len(day.watts) != perDay:
			day.unfit = fmt.Sprintf("%d rows, not the %d minutes of a day in order", len(day.watts), perDay)
		}
		r.days = append(r.days, day)
		i = j
	}
	for i := range r.days {
		d := &r.days[i]
		next := d.day().AddDate(0, 0, 1).Format("2006-01-02")
		d.joined = i+1 < len(r.days) && r.days[i+1].date == next
		if d.unfit != "" {
			continue
		}
		before := d.day().AddDate(0, 0, -1).Format("2006-01-02")
		switch {
		case !charging[d.date]:
			d.unfit = "no charging all day: the workbook cannot tell a day with no vehicle from a day that was not recorded"
		case !charging[before] || !charging[next]:
			d.unfit = "next to a day with no charging, which may not have been recorded"
		}
	}
	if err := r.setPeak(); err != nil {
		return nil, err
	}
	return r, nil
}
