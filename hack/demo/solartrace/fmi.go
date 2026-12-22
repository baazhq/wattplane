// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The Helsinki file of the Finnish Meteorological Institute's dataset of
// its own solar systems: FMI_Helsinki_PV.csv, 428 MB, one row a minute from
// 26 August 2015 to 31 December 2021. Its header says what its columns
// hold; what this tool takes from it:
//
//   - "utctime" is the end of the minute a row covers, in UTC, written as
//     2015-08-26 00:01:00;
//   - "pv_inv_out" is the inverter's output to the grid (AC), in watts. It
//     is empty while the inverter is off, at night and under snow, and is
//     never zero;
//   - "GLOB_PT1M_AVG" is the global radiation on a horizontal surface, in
//     W/m2, which says whether it is daylight;
//   - "vis_SnoP" is the snow on the modules, from 0, none, and 1, unclear,
//     to 4, probably totally covered;
//   - "dataQC" is 0 for missing data or serious problems, 1 for no or only
//     minor problems and 2 for unclear.
//
// The header gives the modules' tilt, 15 degrees. It does not give the
// system's rated power or the direction the modules face.
const (
	_fmiSource = `Measured output of the Finnish Meteorological Institute's solar system in Helsinki (Kumpula), inverter output to the grid, ` +
		`from "PV production data with ancillary PV and meteorological data including solar radiation measurements from FMI's outdoor solar ` +
		`laboratories in Helsinki, Kuopio and Sodankylä (Finland)", Finnish Meteorological Institute, version 4, ` +
		`doi:10.57707/fmi-b2share.c7b3ec9f19324a6497639d6d8c0cde84, CC BY. ` +
		`Karhu, Lindfors, Wandji Nyamsi et al. 2026, Geoscience Data Journal 13(1), e70039, doi:10.1002/gdj3.70039`
	_fmiSourceURL = "https://fmi.b2share.csc.fi/records/238fk-zyw57"
	// _fmiClock is Finnish standard time, kept all year: a trace has one
	// clock.
	_fmiClock       = "+02:00"
	_fmiClockOffset = 2 * time.Hour
	_fmiTime        = "2006-01-02 15:04:05"
	// _fmiDaylight is the global radiation, in W/m2, from which a minute
	// counts as daylight.
	_fmiDaylight = 50
	// _fmiGap is the most minutes of daylight in a row with no reading of
	// the output that a day may have, unless the file says the modules
	// were under snow.
	_fmiGap = 10
	// _fmiSnow is the vis_SnoP from which a day counts as snow-covered:
	// "probably at least partially covered with snow".
	_fmiSnow = 2
)

// The columns of the file this tool reads.
var _fmiColumns = []string{"utctime", "GLOB_PT1M_AVG", "pv_inv_out", "vis_SnoP", "dataQC"}

// fmiMinute is one row of the file.
type fmiMinute struct {
	// watts is the inverter's output; has is false for a row with none.
	watts float64
	has   bool
	// daylight says the global radiation is at or above _fmiDaylight.
	daylight bool
	snow     int
	bad      bool
}

// loadFMI reads the Helsinki file, or a part of it with its header, at
// path. A path that ends in .gz is read through gzip.
func loadFMI(path string) (*dataset, error) {
	if path == "" {
		return nil, errors.New("-source fmi-helsinki needs -file: a copy of FMI_Helsinki_PV.csv, 428 MB, from " + _fmiSourceURL)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		defer func() { _ = zr.Close() }()
		r = zr
	}
	d, err := parseFMI(r)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return d, nil
}

// parseFMI reads the file: "#" lines, a line of column names separated by
// ";", and one row a minute. Rows that do not follow one another a minute
// apart are an error.
func parseFMI(r io.Reader) (*dataset, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var (
		col   map[string]int
		most  int
		start time.Time
		rows  []fmiMinute
		line  int
	)
	for sc.Scan() {
		line++
		text := sc.Text()
		switch {
		case strings.HasPrefix(text, "#") || strings.TrimSpace(text) == "":
			continue
		case col == nil:
			col = make(map[string]int)
			for i, name := range strings.Split(strings.TrimSpace(text), ";") {
				col[name] = i
			}
			for _, name := range _fmiColumns {
				i, ok := col[name]
				if !ok {
					return nil, fmt.Errorf("line %d: the file has no column %q", line, name)
				}
				most = max(most, i)
			}
			continue
		}
		// A remark may hold a ";": the columns this tool reads all come
		// before the remarks, so they are taken from the front.
		p := strings.Split(text, ";")
		if len(p) <= most {
			return nil, fmt.Errorf("line %d: %d columns, want at least %d", line, len(p), most+1)
		}
		at, err := time.Parse(_fmiTime, p[col["utctime"]])
		if err != nil {
			return nil, fmt.Errorf("line %d: utctime %q: want a time such as 2015-08-26 00:01:00", line, p[col["utctime"]])
		}
		if len(rows) == 0 {
			start = at
		} else if want := start.Add(time.Duration(len(rows)) * time.Minute); !at.Equal(want) {
			return nil, fmt.Errorf("line %d: utctime is %s, want %s: the rows must follow one another a minute apart",
				line, at.Format(_fmiTime), want.Format(_fmiTime))
		}
		var m fmiMinute
		if raw := p[col["pv_inv_out"]]; raw != "" {
			if m.watts, err = strconv.ParseFloat(raw, 64); err != nil {
				return nil, fmt.Errorf("line %d: pv_inv_out %q is not a number", line, raw)
			}
			m.has = true
		}
		if raw := p[col["GLOB_PT1M_AVG"]]; raw != "" {
			ghi, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				return nil, fmt.Errorf("line %d: GLOB_PT1M_AVG %q is not a number", line, raw)
			}
			m.daylight = ghi >= _fmiDaylight
		}
		if raw := p[col["vis_SnoP"]]; raw != "" {
			if m.snow, err = strconv.Atoi(raw); err != nil {
				return nil, fmt.Errorf("line %d: vis_SnoP %q is not a whole number", line, raw)
			}
		}
		m.bad = p[col["dataQC"]] == "0"
		rows = append(rows, m)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if col == nil || len(rows) == 0 {
		return nil, errors.New("no rows after the line of column names")
	}
	return fmiDataset(start, rows)
}

// fmiDataset cuts the rows into whole days on the clock +02:00.
//
// A row's time is the end of its minute, so the minute that starts at a
// time is the row stamped a minute later. A minute with no reading of the
// output has none: the inverter was off. The peak the fractions are of is
// the 99.9th percentile of all the minutes, as for the Australian
// recording.
//
// A day is not fit for a run when the file marks it as bad (dataQC 0), or
// when it has more than ten minutes of daylight in a row with no reading
// while the file does not say the modules were under snow: a gap. Under
// snow the inverter does not start, and such a day is real: it is kept,
// and noted.
func fmiDataset(start time.Time, rows []fmiMinute) (*dataset, error) {
	sorted := make([]float64, len(rows))
	for i, m := range rows {
		sorted[i] = m.watts
	}
	sort.Float64s(sorted)
	peakW := sorted[int(_peakPercentile*float64(len(sorted)-1))]
	if peakW <= 0 {
		return nil, errors.New("the file has no output")
	}

	d := &dataset{
		file: "fmi-helsinki", kind: "recorded", caption: "Solar system output, Helsinki (FMI)", licence: "CC BY", source: _fmiSource, sourceURL: _fmiSourceURL,
		region: "Nordics", place: "Helsinki, Finland", clock: _fmiClock, stepSeconds: 60, peakMW: peakW / 1e6,
		lines: []string{"latitude: 60.20", "panel_tilt_degrees: 15"},
	}
	// The start of the first minute, on the trace's clock, and the first
	// midnight at or after it.
	first := start.Add(-time.Minute).Add(_fmiClockOffset)
	midnight := first.Truncate(24 * time.Hour)
	if midnight.Before(first) {
		midnight = midnight.Add(24 * time.Hour)
	}
	const perDay = 24 * 60
	for at := int(midnight.Sub(first) / time.Minute); at+perDay <= len(rows); at += perDay {
		day := wholeDay{date: midnight.Format("2006-01-02"), fractions: make([]float64, perDay), joined: at+2*perDay <= len(rows)}
		midnight = midnight.Add(24 * time.Hour)
		var gap, longest, snow int
		bad := false
		for i, m := range rows[at : at+perDay] {
			v := min(max(m.watts/peakW, 0), 1)
			day.fractions[i] = v
			day.fullHours += v / 60
			// The file's marks count where the day has something to mark.
			if m.daylight || m.has {
				bad = bad || m.bad
				snow = max(snow, m.snow)
			}
			if m.daylight && !m.has {
				gap++
				longest = max(longest, gap)
			} else {
				gap = 0
			}
		}
		switch {
		case bad:
			day.unfit = "the file marks its data as missing or bad (dataQC 0)"
		case longest > _fmiGap && snow < _fmiSnow:
			day.unfit = fmt.Sprintf("%d minutes of daylight in a row with no reading", longest)
		}
		if snow >= _fmiSnow {
			day.note, day.detail = "snow on the modules", fmt.Sprintf("vis_SnoP %d", snow)
		}
		d.days = append(d.days, day)
	}
	if len(d.days) == 0 {
		return nil, errors.New("the file holds no whole day on the clock " + _fmiClock)
	}
	return d, nil
}
