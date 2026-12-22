// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// The apartment garage: Åse Lekang Sørensen (2021). Residential electric
// vehicle charging datasets from apartment buildings. Mendeley Data,
// version 2. doi:10.17632/jbks2rcwyj.2, CC BY 4.0. The article that
// describes the data is by Åse Lekang Sørensen, Karen Byskov Lindberg,
// Igor Sartori and Inger Andresen (Data in Brief, volume 36, 2021,
// doi:10.1016/j.dib.2021.107105). The
// file is "Dataset 5_AMS data from garage Bl2.csv": the smart meter (AMS)
// of one garage of the apartment buildings, in kWh for each hour, from
// 2 January 2019 to 1 February 2020.
//
// Only the column AMS_kWh is read. The file's other value columns
// (Synthetic_3_6kW, Synthetic_7_2kW, Simultaneous_if_3_6kW) are worked
// out, not measured, and are never used.
//
// The file is separated by semicolons, with decimal commas, and its times
// are local Norwegian time: the hour from 02:00 is missing on the day the
// clocks go forward and comes twice on the day they go back. Those two
// days are unfit. A reading the file writes as NA is not filled: its day
// is unfit.
const (
	_apartmentColumn = "AMS_kWh"
	_apartmentSource = `Åse Lekang Sørensen (2021). Residential electric vehicle charging datasets from apartment buildings. ` +
		`Mendeley Data, version 2. doi:10.17632/jbks2rcwyj.2. CC BY 4.0. ` +
		`Read from it: the smart meter (AMS) of one garage, Dataset 5, column ` + _apartmentColumn + `.`
	_apartmentURL  = "https://data.mendeley.com/datasets/jbks2rcwyj/2"
	_apartmentNote = "Changed from the source: each reading is divided by the recorded peak (the peak_w line). " +
		"Each row is one hour's reading of the garage's meter, held for the hour. The times are local Norwegian time; " +
		"the two days the clocks change on are left out."
)

// loadApartments reads the garage meter's column of the dataset's file.
func loadApartments(path string) (*recording, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	r, err := parseApartments(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

// norwayOffset is the offset from UTC of Norway on a date: two hours
// ahead from the last Sunday of March to the last Sunday of October, one
// otherwise. changes reports whether the clocks change on the date.
func norwayOffset(date time.Time) (clock string, changes bool) {
	lastSunday := func(month time.Month) time.Time {
		d := time.Date(date.Year(), month+1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
		return d.AddDate(0, 0, -int(d.Weekday()))
	}
	spring, autumn := lastSunday(time.March), lastSunday(time.October)
	switch {
	case date.Equal(spring) || date.Equal(autumn):
		return "+01:00", true
	case date.After(spring) && date.Before(autumn):
		return "+02:00", false
	}
	return "+01:00", false
}

// parseApartments reads the columns date_from and AMS_kWh.
func parseApartments(in io.Reader) (*recording, error) {
	sc := bufio.NewScanner(in)
	if !sc.Scan() {
		return nil, errors.New("no header")
	}
	header := strings.Split(strings.TrimPrefix(strings.TrimRight(sc.Text(), "\r"), "\ufeff"), ";")
	col := -1
	for i, h := range header {
		if h == _apartmentColumn {
			col = i
		}
	}
	if header[0] != "date_from" || col < 0 {
		return nil, fmt.Errorf("want a first column \"date_from\" and a column %q, separated by semicolons", _apartmentColumn)
	}

	r := &recording{
		file: "apartment-garage", source: _apartmentSource, sourceURL: _apartmentURL, use: "apartment garage",
		place: "Norway", note: _apartmentNote, stepSeconds: 3600,
		caption: "Garage smart meter, apartment buildings in Norway", licence: "CC BY 4.0",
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
		_, changes := norwayOffset(cur.day())
		switch {
		case changes:
			cur.unfit = "the clocks change on this day"
		case !whole:
			cur.unfit = fmt.Sprintf("%d rows, not the 24 hours of a day in order", len(hours))
		case gaps > 0:
			cur.unfit = fmt.Sprintf("%d hours have no reading", gaps)
		}
		r.days = append(r.days, *cur)
	}
	for line := 2; sc.Scan(); line++ {
		text := strings.TrimRight(sc.Text(), "\r")
		if text == "" {
			continue
		}
		rec := strings.Split(text, ";")
		if len(rec) <= col {
			return nil, fmt.Errorf("line %d: %d columns, want %d", line, len(rec), len(header))
		}
		at, err := time.Parse("02.01.2006 15:04", rec[0])
		if err != nil || at.Minute() != 0 {
			return nil, fmt.Errorf("line %d: date_from %q: want a whole hour such as 02.01.2019 19:00", line, rec[0])
		}
		date := at.Format("2006-01-02")
		if cur == nil || cur.date != date {
			finish()
			clock, _ := norwayOffset(at.Truncate(24 * time.Hour))
			cur, hours, gaps = &loadDay{date: date, clock: clock}, nil, 0
		}
		hours = append(hours, at.Hour())
		if rec[col] == "NA" || rec[col] == "" {
			// No reading: the day is unfit, and the hour is not filled.
			gaps++
			continue
		}
		kwh, err := strconv.ParseFloat(strings.Replace(rec[col], ",", ".", 1), 64)
		if err != nil || math.IsNaN(kwh) || kwh < 0 {
			return nil, fmt.Errorf("line %d: reading %q is not a number of kWh", line, rec[col])
		}
		// kWh in one hour is that many kW on average.
		cur.watts = append(cur.watts, kwh*1000)
	}
	if err := sc.Err(); err != nil {
		return nil, err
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
