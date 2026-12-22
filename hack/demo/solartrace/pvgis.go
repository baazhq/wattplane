// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PVGIS, the European Commission's Photovoltaic Geographical Information
// System, works out the hourly output of a solar system at any place from
// satellite and weather records. It is not a recording of a plant. What
// this tool takes from the answer of its "seriescalc" call:
//
//   - "outputs.hourly" has one entry an hour, in order. Its "time" is
//     written as 20230101:0030, in UTC; the answer calls the values hourly
//     averages. The minutes differ from one radiation database to another
//     (30 for PVGIS-ERA5), so an entry is taken as the hour its time falls
//     in: 0030 is the hour from 00:00 to 01:00;
//   - "P" is the system's output in watts, for the 1 kW of panels asked
//     for, after the 14% of losses asked for;
//   - "inputs.mounting_system.fixed.slope.value" is the tilt PVGIS chose
//     as the best for the place, in degrees;
//   - "inputs.meteo_data.radiation_db" is the radiation database PVGIS
//     used for the place;
//   - "inputs.location.latitude" is the place's latitude.
const (
	_pvgisAPI = "https://re.jrc.ec.europa.eu/api/v5_3/seriescalc"
	// _pvgisSourceURL is PVGIS's own page for hourly data, where the same
	// numbers can be asked for by hand.
	_pvgisSourceURL = "https://re.jrc.ec.europa.eu/pvg_tools/en/#HR"
	// _pvgisCredit is what PVGIS prints under its own output, and asks of
	// a copy: "Reproduction is authorised, provided the source is
	// acknowledged, save where otherwise stated."
	_pvgisCredit = "PVGIS © European Union, 2001-2026"
	_pvgisTime   = "20060102:1504"
	_pvgisRegion = "Central Asia"
)

// pvgisQuery is what -source pvgis asks PVGIS for.
type pvgisQuery struct {
	// file is a saved answer; with it nothing is downloaded.
	file string
	// lat, lon and year are what is asked for when file is empty.
	lat, lon string
	year     int
	// clock is the clock of the trace files, such as "+05:00", and place
	// their "# place" line, such as "Tashkent, Uzbekistan".
	clock, place string
}

// pvgisAnswer is the part of PVGIS's answer this tool reads.
type pvgisAnswer struct {
	Inputs struct {
		Location struct {
			Latitude *float64 `json:"latitude"`
		} `json:"location"`
		MeteoData struct {
			RadiationDB string `json:"radiation_db"`
		} `json:"meteo_data"`
		MountingSystem struct {
			Fixed struct {
				Slope struct {
					Value *float64 `json:"value"`
				} `json:"slope"`
			} `json:"fixed"`
		} `json:"mounting_system"`
	} `json:"inputs"`
	Outputs struct {
		Hourly []struct {
			Time string   `json:"time"`
			P    *float64 `json:"P"`
		} `json:"hourly"`
	} `json:"outputs"`
}

// url is the call that gives the year's hours for the place.
func (q pvgisQuery) url() string {
	v := url.Values{}
	v.Set("lat", q.lat)
	v.Set("lon", q.lon)
	v.Set("startyear", strconv.Itoa(q.year))
	v.Set("endyear", strconv.Itoa(q.year))
	v.Set("pvcalculation", "1")
	v.Set("peakpower", "1")
	v.Set("loss", "14")
	v.Set("optimalinclination", "1")
	v.Set("aspect", "0")
	v.Set("outputformat", "json")
	return _pvgisAPI + "?" + v.Encode()
}

// loadPVGIS reads a saved answer, or asks PVGIS, and cuts the hours into
// whole days on the query's clock. A saved answer whose name ends in .gz is
// read through gzip.
func loadPVGIS(q pvgisQuery) (*dataset, error) {
	offset, err := pvgisClock(q.clock)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(q.place) == "" {
		return nil, errors.New(`-source pvgis needs -place: the place's name, such as "Tashkent, Uzbekistan"`)
	}
	var data []byte
	switch {
	case q.file != "":
		if data, err = readMaybeGzip(q.file); err != nil {
			return nil, err
		}
	case q.lat == "" || q.lon == "":
		return nil, errors.New("-source pvgis needs -lat and -lon, or -file with a saved answer")
	default:
		for name, v := range map[string]string{"-lat": q.lat, "-lon": q.lon} {
			if _, err := strconv.ParseFloat(v, 64); err != nil {
				return nil, fmt.Errorf("%s %q is not a number", name, v)
			}
		}
		if data, err = download(q.url()); err != nil {
			return nil, err
		}
	}
	d, err := parsePVGIS(data, q.place, q.clock, offset)
	if err != nil {
		if q.file != "" {
			return nil, fmt.Errorf("%s: %w", q.file, err)
		}
		return nil, fmt.Errorf("the answer of PVGIS: %w", err)
	}
	return d, nil
}

// readMaybeGzip reads the file at path, through gzip if its name ends in
// .gz.
func readMaybeGzip(path string) ([]byte, error) {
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
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return data, nil
}

// pvgisClock reads a -clock such as "+05:00". The rows are an hour apart,
// so the clock must be whole hours from UTC.
func pvgisClock(clock string) (time.Duration, error) {
	t, err := time.Parse("-07:00", clock)
	if err != nil {
		return 0, fmt.Errorf(`-source pvgis needs -clock: the place's clock, such as "+05:00"; got %q`, clock)
	}
	_, seconds := t.Zone()
	if seconds%3600 != 0 {
		return 0, fmt.Errorf("-clock %s: the rows of PVGIS are an hour apart, so the clock must be whole hours from UTC", clock)
	}
	return time.Duration(seconds) * time.Second, nil
}

// parsePVGIS cuts the hours of an answer into whole days on the clock.
//
// The answer's times are in UTC: an hour is moved to the clock by adding
// the clock's distance from UTC, so a year of answers gives every day of
// the year but the first or the last, which the move leaves short. The
// rows of a trace file are the hours as PVGIS gives them, one an hour,
// with nothing worked out between them. The peak the fractions are of is
// the 99.9th percentile of all the hours, as for the recordings.
func parsePVGIS(data []byte, place, clock string, offset time.Duration) (*dataset, error) {
	var a pvgisAnswer
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, fmt.Errorf("not the JSON PVGIS answers with: %w", err)
	}
	hours := a.Outputs.Hourly
	switch {
	case len(hours) == 0:
		return nil, errors.New(`no "outputs.hourly": want the answer of seriescalc with outputformat=json`)
	case a.Inputs.MeteoData.RadiationDB == "":
		return nil, errors.New(`no "inputs.meteo_data.radiation_db"`)
	case a.Inputs.MountingSystem.Fixed.Slope.Value == nil:
		return nil, errors.New(`no "inputs.mounting_system.fixed.slope.value": want a fixed system`)
	case a.Inputs.Location.Latitude == nil:
		return nil, errors.New(`no "inputs.location.latitude"`)
	}

	var start time.Time
	watts := make([]float64, len(hours))
	for i, h := range hours {
		at, err := time.Parse(_pvgisTime, h.Time)
		if err != nil {
			return nil, fmt.Errorf("hour %d: time %q: want a time such as 20230101:0030", i+1, h.Time)
		}
		at = at.Truncate(time.Hour)
		if i == 0 {
			start = at
		} else if want := start.Add(time.Duration(i) * time.Hour); !at.Equal(want) {
			return nil, fmt.Errorf("hour %d: time is %s, want the hour from %s: the hours must follow one another",
				i+1, h.Time, want.Format(_pvgisTime))
		}
		if h.P == nil {
			return nil, fmt.Errorf(`hour %d: no "P": want the answer of seriescalc with pvcalculation=1`, i+1)
		}
		watts[i] = *h.P
	}
	sorted := append([]float64(nil), watts...)
	sort.Float64s(sorted)
	peakW := sorted[int(_peakPercentile*float64(len(sorted)-1))]
	if peakW <= 0 {
		return nil, errors.New("the answer has no output")
	}

	d := &dataset{
		file: "pvgis-" + pvgisSlug(place), kind: "weather", caption: "Solar output worked out for " + place + " (PVGIS)", licence: "CC BY 4.0, © European Union",
		source:    fmt.Sprintf("PVGIS 5.3 hourly data, %s. %s", a.Inputs.MeteoData.RadiationDB, _pvgisCredit),
		sourceURL: _pvgisSourceURL, region: _pvgisRegion, place: place, clock: clock, stepSeconds: 3600, peakMW: peakW / 1e6,
		lines: []string{
			fmt.Sprintf("latitude: %.2f", *a.Inputs.Location.Latitude),
			fmt.Sprintf("panel_tilt_degrees: %s", strconv.FormatFloat(*a.Inputs.MountingSystem.Fixed.Slope.Value, 'f', -1, 64)),
		},
	}
	first := start.Add(offset)
	midnight := first.Truncate(24 * time.Hour)
	if midnight.Before(first) {
		midnight = midnight.Add(24 * time.Hour)
	}
	const perDay = 24
	for at := int(midnight.Sub(first) / time.Hour); at+perDay <= len(watts); at += perDay {
		day := wholeDay{date: midnight.Format("2006-01-02"), fractions: make([]float64, perDay), joined: at+2*perDay <= len(watts)}
		midnight = midnight.Add(24 * time.Hour)
		for i, w := range watts[at : at+perDay] {
			v := min(max(w/peakW, 0), 1)
			day.fractions[i] = v
			day.fullHours += v
		}
		d.days = append(d.days, day)
	}
	if len(d.days) == 0 {
		return nil, errors.New("the answer holds no whole day on the clock " + clock)
	}
	return d, nil
}

// pvgisSlug is the part of a trace file's name that says the place: the
// place's name up to its first comma, in small letters, with "-" for
// anything that is not a letter or a digit.
func pvgisSlug(place string) string {
	name, _, _ := strings.Cut(place, ",")
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
