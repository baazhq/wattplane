// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command solartrace turns one day of a public recording of a solar plant,
// or several days in a row, into a trace file the simulator replays.
//
// The recording is AEMO's 4-second solar generation, as published in the
// "Solar Power Dataset (4 Seconds Observations)", Monash University, Zenodo,
// doi:10.5281/zenodo.4656027, CC BY 4.0: megawatt readings from 1 August
// 2019, one every 4 seconds. The plant is not named.
//
//	go run ./hack/demo/solartrace list
//	go run ./hack/demo/solartrace convert -date 2019-09-07
//	go run ./hack/demo/solartrace windows -days 3
//	go run ./hack/demo/solartrace convert -date 2019-09-07 -days 3
//
// list prints one line per day and names the day the demo uses. convert
// writes testdata/traces/aemo-solar-<date>.csv. All download the dataset
// unless -zip names a copy, and check its MD5 either way.
//
// windows -days N prints every start date from which the recording has
// N + 1 whole days in a row fit for a run of N days, with the mean full
// hours of those days and the lowest, and names the typical run and the
// dullest. convert with -days N writes such a run as
// testdata/traces/aemo-solar-<date>-<N>-days-recorded.csv: N + 1 days of
// rows, one a minute, each the mean of that minute's fifteen readings.
//
// With -source fmi-helsinki -file FILE the days are the measured output of
// the Finnish Meteorological Institute's solar system in Helsinki, read
// from a local copy of FMI_Helsinki_PV.csv, which is not downloaded: see
// fmi.go. list, windows and convert -days work on it too, and -month keeps
// the days of one month.
//
// It uses the standard library only.
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The dataset.
const (
	_url = "https://zenodo.org/api/records/4656027/files/solar_4_seconds_dataset.zip/content"
	_md5 = "7bfe6bfea883c6e5ffb48ea3ef8c87ae"
	// _source goes into the trace file, and from there into the
	// simulator's /state.
	_source = `AEMO 4-second solar generation, from "Solar Power Dataset (4 Seconds Observations)", ` +
		`Monash University, Zenodo, doi:10.5281/zenodo.4656027, CC BY 4.0`
	// _sourceURL is the dataset's page.
	_sourceURL = "https://doi.org/10.5281/zenodo.4656027"
	// _clock is the clock the recording's times are taken on.
	_clock = "+10:00"
)

// How a day is measured.
const (
	_stepSeconds = 4
	_perDay      = 86400 / _stepSeconds
	// The peak the fractions are of is this percentile of the whole
	// series, so that a few stray readings do not set it.
	_peakPercentile = 0.999
	// A dip is a fall of at least _dipFall of the peak within _dipWithin
	// that is made good within _dipRecover of its lowest point.
	_dipFall    = 0.30
	_dipWithin  = 5 * 60 / _stepSeconds
	_dipRecover = 30 * 60 / _stepSeconds
	// A dip is made good when the output is back within _dipShort of the
	// peak below where it fell from.
	_dipShort = 0.10
	// A flat zero stretch is at least this long at zero between the day's
	// first and last output.
	_flatZero = 10 * 60 / _stepSeconds
	// The fleet's full draw as a share of the array's peak (3,300 W on a
	// 10,000 W array): the output from which the sun alone carries the
	// fleet with every GPU at its maximum.
	_fullShare = 0.33
)

// The month the demo's day is picked from. Only one hole in the recording
// lies before September 2019, and it can be measured against the two days
// before it that are on the clock. Later months come after more holes: their
// dates may be a day or two off.
var _pickMonths = []string{"2019-09"}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "solartrace:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: solartrace list | windows -days N | convert -date YYYY-MM-DD [-days N] [-name NAME] [-out DIR], " +
			"each with [-source aemo -zip FILE | -source fmi-helsinki -file FILE | -source pvgis -lat LAT -lon LON -clock +HH:MM -place PLACE [-year YYYY] [-file FILE]] " +
			"and, for list and windows, [-month MM]")
	}
	fs := flag.NewFlagSet("solartrace "+args[0], flag.ContinueOnError)
	source := fs.String("source", "aemo", "where the days are from: aemo, the Australian recording; fmi-helsinki, the measured output of FMI's system in Helsinki; "+
		"or pvgis, hourly output worked out by PVGIS from satellite and weather records")
	zipPath := fs.String("zip", "", "-source aemo: a copy of the dataset's zip file; downloaded if empty")
	file := fs.String("file", "", "-source fmi-helsinki: a copy of FMI_Helsinki_PV.csv, which is not downloaded; -source pvgis: a saved answer of PVGIS, read in place of asking it; "+
		"either may be gzipped, as .gz")
	lat := fs.String("lat", "", "-source pvgis: the place's latitude in degrees, north positive")
	lon := fs.String("lon", "", "-source pvgis: the place's longitude in degrees, east positive")
	clock := fs.String("clock", "", "-source pvgis: the clock of the trace files, whole hours from UTC, such as +05:00")
	place := fs.String("place", "", "-source pvgis: the place's name, such as \"Tashkent, Uzbekistan\"")
	year := fs.Int("year", 2023, "-source pvgis: the year asked for")
	date := fs.String("date", "", "convert: the day to write, as YYYY-MM-DD on the recording's clock")
	outDir := fs.String("out", "testdata/traces", "convert: the directory the trace file is written to")
	days := fs.Int("days", 0, "windows and convert: the length of the run in days; the trace file holds one day more")
	name := fs.String("name", "", "convert -days: the trace file's \"# name\" line, what the console calls the run")
	month := fs.String("month", "", "list and windows: only days, or runs whose days are all, in this month of any year, from 01 to 12")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if err := checkMonth(*month); err != nil {
		return err
	}

	// open reads the source's days at the step of its trace files.
	open := func() (*dataset, error) {
		switch *source {
		case "aemo":
			s, err := load(*zipPath)
			if err != nil {
				return nil, err
			}
			return s.dataset(), nil
		case "fmi-helsinki":
			return loadFMI(*file)
		case "pvgis":
			return loadPVGIS(pvgisQuery{file: *file, lat: *lat, lon: *lon, year: *year, clock: *clock, place: *place})
		}
		return nil, fmt.Errorf("-source %q: want aemo, fmi-helsinki or pvgis", *source)
	}

	switch args[0] {
	case "list":
		if *source == "aemo" && *month == "" {
			// The recording at its own step, with its dips and its clock.
			s, err := load(*zipPath)
			if err != nil {
				return err
			}
			return list(out, s)
		}
		d, err := open()
		if err != nil {
			return err
		}
		return listDays(out, d, *month)
	case "convert":
		if *date == "" {
			return errors.New("convert: -date is required")
		}
		if *days == 0 {
			if *source != "aemo" {
				return fmt.Errorf("convert -source %s: -days is required", *source)
			}
			s, err := load(*zipPath)
			if err != nil {
				return err
			}
			return convert(out, s, *date, *outDir)
		}
		if err := checkRunDays(*days); err != nil {
			return err
		}
		d, err := open()
		if err != nil {
			return err
		}
		return convertRun(out, d, *date, *days, *name, *outDir)
	case "windows":
		if err := checkRunDays(*days); err != nil {
			return err
		}
		d, err := open()
		if err != nil {
			return err
		}
		return listWindows(out, d, *days, *month)
	}
	return fmt.Errorf("unknown command %q: want list, windows or convert", args[0])
}

// series is the whole recording.
type series struct {
	// start is the time of the first reading, on the recording's clock.
	start time.Time
	// mw has one reading per step.
	mw []float64
	// peakMW is the output the fractions are of.
	peakMW float64
}

// load reads the dataset from the zip file at path, or downloads it if path
// is empty, and checks its MD5.
func load(path string) (*series, error) {
	var (
		data []byte
		err  error
	)
	if path != "" {
		data, err = os.ReadFile(path)
	} else {
		data, err = download(_url)
	}
	if err != nil {
		return nil, err
	}
	if sum := md5.Sum(data); hex.EncodeToString(sum[:]) != _md5 {
		return nil, fmt.Errorf("the dataset's MD5 is %s, want %s: not the file this tool was written for",
			hex.EncodeToString(sum[:]), _md5)
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open the dataset's zip: %w", err)
	}
	for _, f := range zr.File {
		if !strings.HasSuffix(f.Name, ".tsf") {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer func() { _ = r.Close() }()
		return parseTSF(r)
	}
	return nil, errors.New("the dataset's zip holds no .tsf file")
}

func download(url string) ([]byte, error) {
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("download the dataset: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download the dataset: %s", resp.Status)
	}
	// The file is 0.8 MB.
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

// parseTSF reads a .tsf file with one series: "#" comment lines, "@" header
// lines, and after "@data" one line "name:start:v,v,v,...". The header is
// read before the data, and anything this tool does not expect is an error.
func parseTSF(r io.Reader) (*series, error) {
	br := bufio.NewReaderSize(r, 1<<20)
	header := make(map[string]string)
	var attributes []string
	inData := false
	var s *series
	for {
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		text := strings.TrimSpace(line)
		switch {
		case text == "" || strings.HasPrefix(text, "#"):
		case !inData && strings.HasPrefix(text, "@"):
			key, value, _ := strings.Cut(text[1:], " ")
			switch key {
			case "data":
				inData = true
			case "attribute":
				attributes = append(attributes, value)
			default:
				header[key] = value
			}
		case !inData:
			return nil, fmt.Errorf(".tsf: unexpected line before @data: %.60q", text)
		case s != nil:
			return nil, errors.New(".tsf: more than one series; this tool reads a file with one")
		default:
			if header["frequency"] != "4_seconds" {
				return nil, fmt.Errorf(".tsf: @frequency is %q, want 4_seconds", header["frequency"])
			}
			if header["missing"] != "false" {
				return nil, fmt.Errorf(".tsf: @missing is %q, want false", header["missing"])
			}
			if len(attributes) != 2 || attributes[0] != "series_name string" || attributes[1] != "start_timestamp date" {
				return nil, fmt.Errorf(".tsf: attributes are %q, want series_name and start_timestamp", attributes)
			}
			if s, err = parseSeries(text); err != nil {
				return nil, err
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	if s == nil {
		return nil, errors.New(".tsf: no series after @data")
	}
	return s, nil
}

// parseSeries reads the data line "name:2019-08-01 00-00-03:v,v,...".
func parseSeries(line string) (*series, error) {
	parts := strings.SplitN(line, ":", 3)
	if len(parts) != 3 {
		return nil, errors.New(".tsf: the data line is not name:start:values")
	}
	// The recording's times are taken as UTC+10.
	start, err := time.Parse("2006-01-02 15-04-05 -07:00", parts[1]+" "+_clock)
	if err != nil {
		return nil, fmt.Errorf(".tsf: start time %q: want a time such as 2019-08-01 00-00-03", parts[1])
	}
	fields := strings.Split(parts[2], ",")
	s := &series{start: start, mw: make([]float64, len(fields))}
	for i, f := range fields {
		if s.mw[i], err = strconv.ParseFloat(f, 64); err != nil {
			return nil, fmt.Errorf(".tsf: value %d: %q is not a number", i+1, f)
		}
	}

	sorted := append([]float64(nil), s.mw...)
	sort.Float64s(sorted)
	s.peakMW = sorted[int(_peakPercentile*float64(len(sorted)-1))]
	if s.peakMW <= 0 {
		return nil, errors.New(".tsf: the series has no output")
	}
	return s, nil
}

// day is one whole day of the recording, measured.
type day struct {
	date string
	// holes is how many holes the recording has before this day. With
	// none the day is on the clock as recorded. Otherwise its clock was
	// placed by the sun, see days.
	holes int
	// shift is what the clock counted from the start of the recording
	// shows at this day's midnight.
	shift time.Duration
	// fractions is the output as a fraction of the peak, one per step
	// from midnight, each between 0 and 1.
	fractions []float64
	// fullHours is the day's energy, as hours at full output.
	fullHours float64
	dips      int
	// flatZero says whether the output sat at zero for a stretch between
	// the day's first and last output.
	flatZero bool
	// fullAt is the first step at which the output passes _fullShare, or
	// -1 if it never does.
	fullAt int
	// fullUntil is the last step at which the output is at or above
	// _fullShare, or -1 if it never is.
	fullUntil int
}

// How the days are found.
const (
	// A night is at least this long at zero.
	_night = 6 * 3600 / _stepSeconds
	// Two solar noons that are not a day apart to within this have a hole
	// between them, if the days around agree.
	_holeSlack = 3600 / _stepSeconds
	// A day's solar noon is taken from the days up to this far on either
	// side of it, as far as no hole lies between.
	_noonSpan = 3
)

// sunDay is one stretch of output between two nights.
type sunDay struct {
	// rise and set are the first step with output and the first without.
	rise, set int
	date      time.Time
	holes     int
}

// noon is the middle of the stretch, the best the readings say about solar
// noon, as a step of the series.
func (d sunDay) noon() float64 { return float64(d.rise+d.set) / 2 }

// equationOfTime is how far apparent solar time is ahead of mean solar time
// on a date, by the usual approximation, good to about a minute.
func equationOfTime(date time.Time) time.Duration {
	b := 2 * math.Pi * float64(date.YearDay()-81) / 364
	minutes := 9.87*math.Sin(2*b) - 7.53*math.Cos(b) - 1.5*math.Sin(b)
	return time.Duration(minutes * float64(time.Minute))
}

// days cuts the series into whole days from midnight.
//
// The file gives one start time and says no reading is missing, so a
// reading's time should be the start plus 4 seconds for each reading before
// it. That holds for the first day only. On the second day the readings stop
// in the morning and go on about 11.5 hours further into the series than
// they should, and from then on the sun would rise in the evening. More
// holes follow later in the series.
//
// So a day's clock is placed by the sun. The first day is on the clock as
// recorded: the middle of its output is the plant's solar noon by the clock
// on that date. Solar noon moves through the year by the equation of time
// and by nothing else, so it is known for every later date, and each later
// day is placed so that the middle of its output falls on it. The middle is
// taken over the days around, so that a cloudy morning does not move it.
// That is good to about ten minutes.
//
// Dates are counted one for each stretch of output, which is right as long
// as no hole is longer than a day.
func (s *series) days() []day {
	// The stretches of output between nights.
	var suns []sunDay
	nightEnd := -1
	for i := 0; i < len(s.mw); {
		if s.mw[i] > 0 {
			i++
			continue
		}
		j := i
		for j < len(s.mw) && s.mw[j] <= 0 {
			j++
		}
		if j-i >= _night {
			if nightEnd >= 0 {
				suns = append(suns, sunDay{rise: nightEnd, set: i})
			}
			nightEnd = j
		}
		i = j
	}
	if len(suns) == 0 {
		return nil
	}

	first := time.Date(s.start.Year(), s.start.Month(), s.start.Day(), 0, 0, 0, 0, s.start.Location())
	holes := 0
	for k := range suns {
		suns[k].date = first.AddDate(0, 0, k)
		if k > 0 {
			step := suns[k].noon() - suns[k-1].noon() - _perDay
			// A cloudy morning moves one noon and gives two steps that
			// cancel. A hole gives a step that nothing takes back.
			lasting := k+1 >= len(suns) || math.Abs(suns[k+1].noon()-suns[k-1].noon()-2*_perDay) > _holeSlack
			if math.Abs(step) > _holeSlack && lasting {
				holes++
			}
		}
		suns[k].holes = holes
	}

	// Solar noon by the clock on the first day, and from it on any date.
	stepsFromStart := func(at time.Duration) float64 {
		return float64(at-s.start.Sub(first)) / float64(_stepSeconds*time.Second)
	}
	firstNoon := time.Duration((suns[0].noon()*_stepSeconds)*float64(time.Second)) + s.start.Sub(first)
	noonOn := func(date time.Time) time.Duration {
		return firstNoon + equationOfTime(first) - equationOfTime(date)
	}

	var out []day
	for k, sun := range suns {
		// Where the series has this day's midnight.
		var midnight float64
		if sun.holes == 0 {
			midnight = stepsFromStart(sun.date.Sub(first))
		} else {
			var noons []float64
			for j := max(k-_noonSpan, 0); j <= min(k+_noonSpan, len(suns)-1); j++ {
				if suns[j].holes == sun.holes {
					noons = append(noons, suns[j].noon()-float64((j-k)*_perDay))
				}
			}
			sort.Float64s(noons)
			noon := noons[len(noons)/2]
			midnight = noon - float64(noonOn(sun.date))/float64(_stepSeconds*time.Second)
		}
		at := int(math.Round(midnight))
		if sun.holes == 0 {
			// A reading taken within a step after a step's time counts
			// for that step: the recording starts 3 seconds past midnight.
			at = int(math.Ceil(midnight))
		}
		if at < 0 || at+_perDay > len(s.mw) {
			continue
		}
		recorded := time.Duration(at)*_stepSeconds*time.Second + s.start.Sub(first)
		d := day{
			date: sun.date.Format("2006-01-02"), holes: sun.holes, fullAt: -1, fullUntil: -1,
			shift:     (recorded%(24*time.Hour) + 24*time.Hour) % (24 * time.Hour),
			fractions: make([]float64, _perDay),
		}
		for i, mw := range s.mw[at : at+_perDay] {
			d.fractions[i] = min(max(mw/s.peakMW, 0), 1)
		}
		d.measure()
		out = append(out, d)
	}
	return out
}

// The recording's first two holes lie in its first three days and can be
// measured against the days on the clock before them. Days after a later
// hole are counted one for each stretch of output from the start, which is
// right only if no hole is longer than a day.
const (
	_measuredHoles = 2
	_dateCaveat    = "The recording has holes, and this far into it the dates are counted from its start: they may be a day or two off"
)

// _minuteSteps is the readings of one minute.
const _minuteSteps = 60 / _stepSeconds

// dataset is the series as whole days of one row a minute, each the mean
// of that minute's fifteen readings. A day with a flat zero stretch in
// daylight is not fit for a run. A day is joined to the next when no hole
// of the recording lies between them.
func (s *series) dataset() *dataset {
	r := &dataset{
		file: "aemo-solar", kind: "recorded", caption: "Solar generation, Australia (AEMO)", licence: "CC BY 4.0", source: _source, sourceURL: _sourceURL,
		region: "Australia", place: "Australia", clock: _clock, stepSeconds: 60, peakMW: s.peakMW,
	}
	days := s.days()
	for i, d := range days {
		w := wholeDay{date: d.date, fullHours: d.fullHours, fractions: make([]float64, _perDay/_minuteSteps)}
		for m := range w.fractions {
			var sum float64
			for _, v := range d.fractions[m*_minuteSteps : (m+1)*_minuteSteps] {
				sum += v
			}
			w.fractions[m] = sum / _minuteSteps
		}
		if d.flatZero {
			w.unfit = "a flat zero stretch in daylight"
		}
		if d.holes > _measuredHoles {
			w.caveat = _dateCaveat
			w.note = fmt.Sprintf("after %d holes: the date may be a day or two off", d.holes)
		}
		w.joined = i+1 < len(days) && days[i+1].holes == d.holes && nextDate(d.date, days[i+1].date)
		r.days = append(r.days, w)
	}
	return r
}

func (d *day) measure() {
	f := d.fractions
	first, last := -1, -1
	for i, v := range f {
		d.fullHours += v * _stepSeconds / 3600
		if v > 0 {
			if first < 0 {
				first = i
			}
			last = i
		}
		if d.fullAt < 0 && v > _fullShare {
			d.fullAt = i
		}
		if v >= _fullShare {
			d.fullUntil = i
		}
	}

	// A flat zero stretch in daylight.
	zeros := 0
	for i := first; i >= 0 && i <= last; i++ {
		if f[i] > 0 {
			zeros = 0
			continue
		}
		if zeros++; zeros >= _flatZero {
			d.flatZero = true
			break
		}
	}

	// Dips. From each step, look for the lowest output within the next
	// five minutes; if that is a fall of 30% of the peak, look for the
	// output coming back within half an hour of the low.
	for i := 0; i < len(f); i++ {
		low := i
		for j := i + 1; j <= i+_dipWithin && j < len(f); j++ {
			if f[j] < f[low] {
				low = j
			}
		}
		if f[i]-f[low] < _dipFall {
			continue
		}
		back := -1
		for j := low + 1; j <= low+_dipRecover && j < len(f); j++ {
			if f[j] >= f[i]-_dipShort {
				back = j
				break
			}
		}
		if back < 0 {
			// Not a dip: the output stayed down, as at the end of the day.
			// Go on from the low.
			i = low
			continue
		}
		d.dips++
		i = back
	}
}

// clock says where the day's clock is from.
func (d day) clock() string {
	if d.holes == 0 {
		return "as recorded"
	}
	at := d.shift.Round(time.Minute)
	return fmt.Sprintf("placed by the sun; counted from the start its midnight would be %02d:%02d", at/time.Hour, at/time.Minute%60)
}

// clockTime writes a step of the day as HH:MM:SS.
func clockTime(step int) string {
	if step < 0 {
		return "never"
	}
	secs := step * _stepSeconds
	return fmt.Sprintf("%02d:%02d:%02d", secs/3600, secs/60%60, secs%60)
}

// batteryUntil is the time of step rounded up to the next quarter hour, as
// the setting controller.battery_until takes it.
func batteryUntil(step int) string {
	secs := step * _stepSeconds
	quarters := (secs + 15*60 - 1) / (15 * 60)
	return fmt.Sprintf("%02d:%02d", quarters/4, quarters%4*15)
}

// _readyAhead is how long before the sun stops carrying the fleet's full
// draw the batteries should hold the night's energy.
const _readyAhead = 2 * 3600

// readyBy is two hours before the time of step, rounded down to a quarter
// hour, as the setting controller.ready_by takes it. Before 02:00 there is
// no such time on the day's clock.
func readyBy(step int) (string, bool) {
	secs := step*_stepSeconds - _readyAhead
	if secs < 0 {
		return "", false
	}
	quarters := secs / (15 * 60)
	return fmt.Sprintf("%02d:%02d", quarters/4, quarters%4*15), true
}

// pick returns the day the demo uses: of the days of _pickMonths with no
// flat zero stretch in daylight, the one with the most energy among those
// with at least two dips, or with the most energy if none has two dips.
func pick(days []day) (day, bool) {
	var best *day
	bestDips := false
	for i := range days {
		d := &days[i]
		in := false
		for _, month := range _pickMonths {
			in = in || strings.HasPrefix(d.date, month)
		}
		if !in || d.flatZero {
			continue
		}
		dips := d.dips >= 2
		switch {
		case best == nil, dips && !bestDips, dips == bestDips && d.fullHours > best.fullHours:
			best, bestDips = d, dips
		}
	}
	if best == nil {
		return day{}, false
	}
	return *best, true
}

func list(out io.Writer, s *series) error {
	days := s.days()
	w := bufio.NewWriter(out)
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
	p("%d readings from %s, clock %s; peak %.3f MW (the %.1fth percentile)\n",
		len(s.mw), s.start.Format("2006-01-02 15:04:05"), _clock, s.peakMW, _peakPercentile*100)
	p("%-10s  %-10s  %-4s  %-9s  %-13s  %s\n", "date", "full_hours", "dips", "flat_zero", "passes_33_pct", "clock")
	for _, d := range days {
		flat := "no"
		if d.flatZero {
			flat = "yes"
		}
		p("%-10s  %10.2f  %4d  %-9s  %-13s  %s\n", d.date, d.fullHours, d.dips, flat, clockTime(d.fullAt), d.clock())
	}
	if d, ok := pick(days); ok {
		p("pick: %s (%.2f full hours, %d dips), from %s with no flat zero stretch in daylight\n",
			d.date, d.fullHours, d.dips, strings.Join(_pickMonths, " and "))
	}
	return w.Flush()
}

func convert(out io.Writer, s *series, date, dir string) error {
	var d *day
	days := s.days()
	for i := range days {
		if days[i].date == date {
			d = &days[i]
		}
	}
	if d == nil {
		return fmt.Errorf("the recording has no whole day %s; it runs from %s to %s", date, days[0].date, days[len(days)-1].date)
	}

	var b bytes.Buffer
	fmt.Fprintf(&b, "# source: %s\n# source_url: %s\n# date: %s\n# clock: %s\n# step_seconds: %d\n# peak_mw: %.3f\nt_seconds,pv_fraction\n",
		_source, _sourceURL, d.date, _clock, _stepSeconds, s.peakMW)
	for i, v := range d.fractions {
		fmt.Fprintf(&b, "%d,%.4f\n", i*_stepSeconds, v)
	}
	path := filepath.Join(dir, "aemo-solar-"+d.date+".csv")
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		return err
	}

	p := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format, args...) }
	p("wrote %s: %.2f full hours, %d dips, peak %.3f MW\n", path, d.fullHours, d.dips, s.peakMW)
	if d.fullAt < 0 {
		p("the output never passes %.0f%% of the peak\n", _fullShare*100)
		return nil
	}
	p("the output first passes %.0f%% of the peak at %s; controller.battery_until=%s\n",
		_fullShare*100, clockTime(d.fullAt), batteryUntil(d.fullAt))
	if ready, ok := readyBy(d.fullUntil); ok {
		p("the output is last at or above %.0f%% of the peak at %s; two hours before that, controller.ready_by=%s\n",
			_fullShare*100, clockTime(d.fullUntil), ready)
	}
	return nil
}
