// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"time"
)

// The office building: "The Building Data Genome Project 2", Miller et
// al., Zenodo, doi:10.5281/zenodo.3887306, CC BY 4.0: hourly meters of
// 1,636 buildings for 2016 and 2017. The file is
// data/meters/raw/electricity.csv of the record's zip: the readings as
// the meters gave them, one column per building, in kWh per hour.
//
// The building is one office of 7,838 m² in the central United States,
// under the name the dataset gives it, which is made up. It was picked by
// a rule: of the 296 offices, 11 have a reading for every hour of both
// years, none of them zero and none repeated for more than six hours; of
// those it is the one of median floor area.
//
// What the file shows and does not say: its clock. The building's morning
// rise is at the same hour in January and in July, the hour from 02:00 on
// the day the clocks go forward is split in two halves, and the hour from
// 01:00 on the day they go back holds two hours. So the times are local
// time, and those two days of a year hold values that were not recorded as
// they stand: they are unfit.
const (
	_officeColumn = "Hog_office_Shon"
	_officeSource = `Whole-building electricity meter of one office building of 7,838 m² in the central United States (` + _officeColumn + `, raw readings), ` +
		`from "The Building Data Genome Project 2", Miller, Kathirgamanathan, Picchetti, Arjunan, Park, Nagy, Raftery, Hobson, Shi and Meggers, ` +
		`Zenodo, doi:10.5281/zenodo.3887306, CC BY 4.0`
	_officeURL  = "https://doi.org/10.5281/zenodo.3887306"
	_officeNote = "Each row is one hour's reading of the meter. The times are the building's local time, which the dataset's files do not state: " +
		"the day's rise stays at the same hour all year."
)

// loadOffice reads the building's column of electricity.csv. An empty
// building is the one the trace files are of.
func loadOffice(path, building string) (*recording, error) {
	if building == "" {
		building = _officeColumn
	}
	if building != _officeColumn {
		return nil, fmt.Errorf("-building %q: the source line and the clock are those of %s only", building, _officeColumn)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	r, err := parseOffice(f, building)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

// usCentralOffset is the offset from UTC of the central United States on
// a date: five hours behind from the second Sunday of March to the first
// Sunday of November, six otherwise. changes reports whether the clocks
// change on the date.
func usCentralOffset(date time.Time) (clock string, changes bool) {
	sunday := func(month time.Month, nth int) time.Time {
		d := time.Date(date.Year(), month, 1, 0, 0, 0, 0, time.UTC)
		d = d.AddDate(0, 0, (7-int(d.Weekday()))%7)
		return d.AddDate(0, 0, 7*(nth-1))
	}
	spring, autumn := sunday(time.March, 2), sunday(time.November, 1)
	switch {
	case date.Equal(spring) || date.Equal(autumn):
		return "-06:00", true
	case date.After(spring) && date.Before(autumn):
		return "-05:00", false
	}
	return "-06:00", false
}

// parseOffice reads the timestamp column and the building's.
func parseOffice(in io.Reader, building string) (*recording, error) {
	rd := csv.NewReader(in)
	rd.ReuseRecord = true
	header, err := rd.Read()
	if err != nil {
		return nil, fmt.Errorf("header: %w", err)
	}
	col := -1
	for i, h := range header {
		if h == building {
			col = i
		}
	}
	if len(header) == 0 || header[0] != "timestamp" || col < 0 {
		return nil, fmt.Errorf("want a first column \"timestamp\" and a column %q", building)
	}

	r := &recording{
		file: "office", caption: "Office building electricity meter, central United States", licence: "CC BY 4.0", source: _officeSource, sourceURL: _officeURL, use: "office building",
		place: "Central United States", note: _officeNote, stepSeconds: 3600,
	}
	// hours and gaps are of the day being read.
	var (
		cur   *loadDay
		hours []int
		gaps  int
	)
	finish := func() {
		if cur == nil {
			return
		}
		whole := len(hours) == 24
		for i, h := range hours {
			whole = whole && h == i
		}
		_, changes := usCentralOffset(cur.day())
		switch {
		case !whole:
			cur.unfit = fmt.Sprintf("%d rows, not the 24 hours of a day in order", len(hours))
		case gaps > 0:
			cur.unfit = fmt.Sprintf("%d hours have no reading", gaps)
		case changes:
			cur.unfit = "the clocks change on this day: the file spreads one hour's reading over two, or holds two hours in one"
		}
		r.days = append(r.days, *cur)
	}
	for line := 2; ; line++ {
		rec, err := rd.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		at, err := time.Parse("2006-01-02 15:04:05", rec[0])
		if err != nil || at.Minute() != 0 || at.Second() != 0 {
			return nil, fmt.Errorf("line %d: timestamp %q: want a whole hour such as 2016-01-01 00:00:00", line, rec[0])
		}
		date := at.Format("2006-01-02")
		if cur == nil || cur.date != date {
			finish()
			clock, _ := usCentralOffset(at.Truncate(24 * time.Hour))
			cur, hours, gaps = &loadDay{date: date, clock: clock}, nil, 0
		}
		hours = append(hours, at.Hour())
		if rec[col] == "" {
			// No reading: the day is unfit, and the hour is not filled.
			gaps++
			continue
		}
		kwh, err := strconv.ParseFloat(rec[col], 64)
		if err != nil || math.IsNaN(kwh) || kwh < 0 {
			return nil, fmt.Errorf("line %d: reading %q is not a number of kWh", line, rec[col])
		}
		// kWh in one hour is that many kW on average.
		cur.watts = append(cur.watts, kwh*1000)
	}
	finish()
	if len(r.days) == 0 {
		return nil, errors.New("no rows")
	}
	for i := range r.days {
		d := &r.days[i]
		d.joined = i+1 < len(r.days) && r.days[i+1].date == d.day().AddDate(0, 0, 1).Format("2006-01-02")
	}
	if err := r.setPeak(); err != nil {
		return nil, err
	}
	return r, nil
}
