// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/mock"
)

const (
	// _uploadMax is the largest file of readings the console takes, and
	// _uploadForm the most it reads of the form that carries it.
	_uploadMax  = 5 << 20
	_uploadForm = _uploadMax + 64<<10
	// _uploadName is the most characters of a file's name kept.
	_uploadName = 120
	// _savedPrefix starts the name the pages and the runs give a saved
	// day, followed by its id.
	_savedPrefix = "saved:"
	// _savedRegion is the region of the days people brought.
	_savedRegion = "Your data"
	// The spacing of the readings a file may have, in seconds.
	_stepMin = 4
	_stepMax = 300
	// _readingTime is how a file writes a reading's time.
	_readingTime = "2006-01-02 15:04:05"
	// A file that passed its checks is kept until it is saved, for at
	// most _pendingFor, and at most _pendingMax of them.
	_pendingFor = time.Hour
	_pendingMax = 10
)

// savedFile is the name of a saved day.
func savedFile(id int64) string { return _savedPrefix + strconv.FormatInt(id, 10) }

// savedID returns the id of a saved day's name. ok is false for any
// other name.
func savedID(file string) (id int64, ok bool) {
	raw, ok := strings.CutPrefix(file, _savedPrefix)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

// saved reports whether the day is one a person brought.
func (d day) saved() bool {
	_, ok := savedID(d.File)
	return ok
}

// savedTrace is a saved day as the console keeps it: its content never
// changes, so it is read once.
type savedTrace struct {
	day       day
	fractions []float64
	content   string
}

// traceDay reads the content of a trace file as a day of the list, with
// its fractions at the resolution of its rows.
func traceDay(file, content string) (day, []float64, error) {
	t, err := mock.ParseTrace(strings.NewReader(content), file)
	if err != nil {
		return day{}, nil, err
	}
	var each []simFacts
	days := t.Days()
	if t.Load {
		// A recording of charger load holds as many days of rows as it
		// has days.
		days = max(t.Rows()*t.StepSeconds/_daySeconds, 1)
	}
	for n := 1; n <= days; n++ {
		f := t.FactsOf(n)
		facts := simFacts{FullOutputHours: f.FullOutputHours, HighestFraction: f.HighestFraction}
		if f.HasOutput {
			first, last := f.FirstOutput, f.LastOutput
			facts.FirstOutputSeconds, facts.LastOutputSeconds = &first, &last
		}
		each = append(each, facts)
	}
	st := simTrace{Name: file, Fields: t.Fields, Facts: &each[0], Days: each, Load: t.Load}
	d, ok, err := newDay(st)
	if t.Load {
		d, ok, err = newLoadDay(st)
	}
	switch {
	case err != nil:
		return day{}, nil, err
	case !ok:
		return day{}, nil, fmt.Errorf("trace %s: no \"# region\" line", file)
	}
	fractions, err := t.Series(d.Rows())
	if err != nil {
		return day{}, nil, err
	}
	return d, fractions, nil
}

// savedTrace returns a saved day, read from the inventory manager the
// first time.
func (s *Server) savedTrace(ctx context.Context, id int64) (savedTrace, error) {
	s.mu.Lock()
	cached, ok := s.saved[id]
	s.mu.Unlock()
	if ok {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.GetTrace(ctx, &inventoryv1.GetTraceRequest{Id: id})
	if err != nil {
		return savedTrace{}, fmt.Errorf("saved day %d: %w", id, err)
	}
	content := resp.GetTrace().GetContent()
	d, fractions, err := traceDay(savedFile(id), content)
	if err != nil {
		return savedTrace{}, err
	}
	st := savedTrace{day: d, fractions: fractions, content: content}
	s.mu.Lock()
	s.saved[id] = st
	s.mu.Unlock()
	return st, nil
}

// savedDays returns the saved days of solar power, or with load those of
// charger load, oldest first. A day that cannot be
// read is left out, and all of them when the inventory manager does not
// answer: the simulator's days can still be replayed.
func (s *Server) savedDays(ctx context.Context, load bool) []day {
	lctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	resp, err := s.inv.ListTraces(lctx, &inventoryv1.ListTracesRequest{})
	cancel()
	if err != nil {
		s.cfg.Logger.Printf("console: list saved days: %v", err)
		return nil
	}
	var out []day
	for _, t := range resp.GetTraces() {
		st, err := s.savedTrace(ctx, t.GetId())
		if err != nil {
			s.cfg.Logger.Printf("console: %v", err)
			continue
		}
		if st.day.Load == load {
			out = append(out, st.day)
		}
	}
	return out
}

// playOf names a day the way POST /replay and POST /hold take it: a saved
// day is sent as its content.
func (s *Server) playOf(ctx context.Context, file string) (simPlay, error) {
	id, ok := savedID(file)
	if !ok {
		return simPlay{Trace: file}, nil
	}
	st, err := s.savedTrace(ctx, id)
	if err != nil {
		return simPlay{}, err
	}
	return simPlay{TraceContent: st.content, TraceName: file}, nil
}

// siteZone is the time zone the site controller keeps the site's clock
// in, as its GET /status says.
func (s *Server) siteZone(ctx context.Context) (*time.Location, error) {
	var st struct {
		Settings struct {
			SiteTimeZone string `json:"site_time_zone"`
		} `json:"settings"`
	}
	code, body, err := s.get(ctx, s.cfg.ControllerURL+"/status")
	switch {
	case err != nil:
		return nil, err
	case code != http.StatusOK:
		return nil, fmt.Errorf("controller: GET /status: %d", code)
	case json.Unmarshal(body, &st) != nil || st.Settings.SiteTimeZone == "":
		return nil, errors.New("controller: GET /status gives no site_time_zone")
	}
	return time.LoadLocation(st.Settings.SiteTimeZone)
}

// check is one line of what the upload page found: passed or failed, or
// not checked because a line before it failed.
type check struct {
	OK, Skipped bool
	Text        string
}

// readings is a file of readings once it has been read: each reading's
// time as written, as if it were UTC, and its power in kW. A reading
// with no power is missing.
type readings struct {
	at      []time.Time
	kw      []float64
	missing []bool
	lines   []int
}

// _exampleReading is a row in the format a file takes, for the messages.
const _exampleReading = "2025-03-01 12:00:00,4.2"

// readReadings reads a file of readings. column is what its second
// column holds, "solar" or "charger": the header names it with its unit,
// "solar_kw" or "solar_w". problem says what is wrong, in words the page
// shows; empty when nothing is.
func readReadings(data []byte, column string) (r readings, problem string) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return readings{}, "The file is not a text file. Save it as CSV and try again."
	}
	// unit turns a reading into kW: a file may give watts.
	header, unit := false, 1.0
	for n, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !header {
			switch got := strings.ToLower(strings.ReplaceAll(line, " ", "")); got {
			case "time," + column + "_kw":
			case "time," + column + "_w":
				unit = 0.001
			default:
				return readings{}, fmt.Sprintf("The first line must be the header time,%s_kw.", column)
			}
			header = true
			continue
		}
		at, power, ok := strings.Cut(line, ",")
		t, err := time.Parse(_readingTime, strings.TrimSpace(at))
		if !ok || err != nil || strings.Contains(power, ",") {
			return readings{}, fmt.Sprintf("Line %d: want a time and a number of kW, such as %s.", n+1, _exampleReading)
		}
		power = strings.TrimSpace(power)
		v, err := strconv.ParseFloat(power, 64)
		missing := power == ""
		if !missing && (err != nil || math.IsNaN(v) || math.IsInf(v, 0)) {
			return readings{}, fmt.Sprintf("Line %d: %q is not a number of kW.", n+1, power)
		}
		r.at, r.kw, r.missing, r.lines = append(r.at, t), append(r.kw, v*unit), append(r.missing, missing), append(r.lines, n+1)
	}
	switch {
	case !header:
		return readings{}, "The file is empty."
	case len(r.at) < 2:
		return readings{}, "The file has fewer than two readings."
	}
	return r, ""
}

// fileDay is the day of a file that is used, once its checks pass.
type fileDay struct {
	// Date is the day's midnight, as written in the file.
	Date time.Time
	Step int
	// KW is the day's readings from midnight, one every Step seconds.
	KW []float64
}

// checkReadings checks a file's readings by the four rules: evenly
// spaced, a full day, no gap in it, and every reading from 0 to the
// solar peak. It returns a line for each, and the day to use when all
// pass.
func checkReadings(r readings, peakW float64, load bool) ([]check, *fileDay) {
	checks := make([]check, 4)
	checks[3] = checkPower(r, peakW, load)
	stepMax, upTo := _stepMax, fmt.Sprintf("%d minutes", _stepMax/60)
	if load {
		// A meter's readings are often hourly.
		stepMax, upTo = 3600, "1 hour"
	}
	skip := func(from int, why string) {
		for i := from; i < 3; i++ {
			checks[i] = check{Skipped: true, Text: why}
		}
	}

	// 1. The spacing: the gap the readings have most often.
	count := map[int]int{}
	step := 0
	for i := 1; i < len(r.at); i++ {
		gap := int(r.at[i].Sub(r.at[i-1]) / time.Second)
		if gap <= 0 {
			checks[0].Text = fmt.Sprintf("The readings are not in time order: line %d is not later than the line before.", r.lines[i])
			skip(1, "Not checked until the readings are in time order")
			return checks, nil
		}
		count[gap]++
		if count[gap] > count[step] || (count[gap] == count[step] && gap < step) {
			step = gap
		}
	}
	switch {
	case step < _stepMin || step > stepMax:
		checks[0].Text = fmt.Sprintf("One reading every %s. Use one every %d seconds to %s.", every(step), _stepMin, upTo)
	case _daySeconds%step != 0:
		checks[0].Text = fmt.Sprintf("One reading every %s, which does not divide a day evenly.", every(step))
	}
	for i := 1; i < len(r.at) && checks[0].Text == ""; i++ {
		if gap := int(r.at[i].Sub(r.at[i-1]) / time.Second); gap%step != 0 {
			checks[0].Text = fmt.Sprintf("The readings are not evenly spaced: line %d is off the spacing of one every %s.", r.lines[i], every(step))
		}
	}
	if checks[0].Text != "" {
		skip(1, "Not checked until the readings are evenly spaced")
		return checks, nil
	}
	checks[0] = check{OK: true, Text: fmt.Sprintf("%s readings, one every %s", thousands(len(r.at)), every(step))}

	// 2. The first full day, midnight to midnight.
	first, last := r.at[0], r.at[len(r.at)-1]
	midnight := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, time.UTC)
	offset := int(first.Sub(midnight) / time.Second)
	if offset > 0 {
		midnight = midnight.AddDate(0, 0, 1)
	}
	days := 0
	if !last.Before(midnight) {
		days = int(last.Sub(midnight)/time.Second+time.Duration(step)) / _daySeconds
	}
	switch {
	case offset%step != 0:
		checks[1].Text = "No full day, midnight to midnight: no reading falls on midnight."
	case days < 1:
		checks[1].Text = fmt.Sprintf("No full day, midnight to midnight: the readings run from %s to %s.",
			first.Format("2 Jan 2006 15:04"), last.Format("2 Jan 2006 15:04"))
	case days == 1:
		checks[1] = check{OK: true, Text: "One full day, midnight to midnight"}
	default:
		checks[1] = check{OK: true, Text: fmt.Sprintf("%d full days, midnight to midnight. The first, %s, is used", days, midnight.Format("2 January 2006"))}
	}
	if !checks[1].OK {
		skip(2, "Not checked until the file has a full day")
		return checks, nil
	}

	// 3. No gap in that day.
	n := _daySeconds / step
	kw := make([]float64, n)
	have := make([]bool, n)
	for i, at := range r.at {
		k := int(at.Sub(midnight)/time.Second) / step
		if k >= 0 && k < n && !r.missing[i] {
			kw[k], have[k] = r.kw[i], true
		}
	}
	gaps, firstGap := 0, -1
	for k, ok := range have {
		if !ok {
			if firstGap < 0 {
				firstGap = k
			}
			gaps++
		}
	}
	if gaps > 0 {
		checks[2].Text = fmt.Sprintf("%s missing on %s, the first at %s.", plural(gaps, "reading", "readings"),
			midnight.Format("2 January 2006"), midnight.Add(time.Duration(firstGap*step)*time.Second).Format("15:04:05"))
		return checks, nil
	}
	checks[2] = check{OK: true, Text: "No gaps in the readings"}
	if !checks[3].OK {
		return checks, nil
	}
	return checks, &fileDay{Date: midnight, Step: step, KW: kw}
}

// checkPower checks that no reading of a file is below zero or above the
// site's solar peak, and a reading of charger load above its charger
// peak.
func checkPower(r readings, peakW float64, load bool) check {
	highest := math.Inf(-1)
	for i, v := range r.kw {
		if r.missing[i] {
			continue
		}
		if v < 0 {
			return check{Text: fmt.Sprintf("A reading is below zero: %s kW on line %d.", trim(v, 3), r.lines[i])}
		}
		highest = math.Max(highest, v)
	}
	switch {
	case math.IsInf(highest, -1):
		return check{Text: "The file has no reading with a number of kW."}
	case load && highest <= 0:
		return check{Text: "Every reading is zero, so the day has no charger load."}
	case load && peakW <= 0:
		return check{Text: "The site has no charger peak. Set it on the Site page."}
	case load && highest*1000 > peakW+1e-6:
		return check{Text: fmt.Sprintf("Highest reading %s, above your %s charger peak. Change Charger peak on the Site page, or check the file.",
			kw(highest*1000), kw(peakW))}
	case load:
		// The file keeps its real size: the day is saved at the site's
		// charger peak, as a solar file is at the solar size.
		return check{OK: true, Text: fmt.Sprintf("Highest reading %s, within your %s charger peak", kw(highest*1000), kw(peakW))}
	case peakW <= 0:
		return check{Text: "The site has no solar size. Set it on the Site page."}
	case highest*1000 > peakW+1e-6:
		return check{Text: fmt.Sprintf("Highest reading %s, above your %s peak. Change Solar on the Site page, or check the file.",
			kw(highest*1000), kw(peakW))}
	}
	return check{OK: true, Text: fmt.Sprintf("Highest reading %s, within your %s peak", kw(highest*1000), kw(peakW))}
}

// traceContent turns a day of readings into a trace file: each reading
// divided by the solar peak, on the clock of the site's time zone that
// day.
func traceContent(name string, fd fileDay, peakW float64, zone *time.Location, now time.Time) string {
	noon := time.Date(fd.Date.Year(), fd.Date.Month(), fd.Date.Day(), 12, 0, 0, 0, zone)
	_, offset := noon.Zone()
	sign := "+"
	if offset < 0 {
		sign, offset = "-", -offset
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# source: Readings uploaded from the file %s on %s\n", name, now.In(zone).Format("2 January 2006"))
	fmt.Fprintf(&b, "# name: %s\n# region: %s\n# kind: recorded\n", name, _savedRegion)
	fmt.Fprintf(&b, "# date: %s\n# clock: %s%02d:%02d\n", fd.Date.Format("2006-01-02"), sign, offset/3600, offset%3600/60)
	fmt.Fprintf(&b, "# step_seconds: %d\n# peak_mw: %s\n", fd.Step, strconv.FormatFloat(peakW/1e6, 'f', -1, 64))
	b.WriteString("t_seconds,pv_fraction\n")
	for k, v := range fd.KW {
		fmt.Fprintf(&b, "%d,%s\n", k*fd.Step, trim(math.Min(math.Max(v*1000/peakW, 0), 1), 6))
	}
	return b.String()
}

// loadTraceContent turns a day of charger readings into a trace file of
// load: each reading divided by the site's charger peak, on the clock
// of the site's time zone that day.
func loadTraceContent(name string, fd fileDay, peakW float64, zone *time.Location, now time.Time) string {
	noon := time.Date(fd.Date.Year(), fd.Date.Month(), fd.Date.Day(), 12, 0, 0, 0, zone)
	_, offset := noon.Zone()
	sign := "+"
	if offset < 0 {
		sign, offset = "-", -offset
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# source: Readings uploaded from the file %s on %s\n", name, now.In(zone).Format("2 January 2006"))
	fmt.Fprintf(&b, "# name: %s\n# use: %s\n# kind: recorded\n", name, _savedUse)
	fmt.Fprintf(&b, "# date: %s\n# clock: %s%02d:%02d\n", fd.Date.Format("2006-01-02"), sign, offset/3600, offset%3600/60)
	fmt.Fprintf(&b, "# step_seconds: %d\n# peak_w: %s\n# days: 1\n", fd.Step, strconv.FormatFloat(peakW, 'f', -1, 64))
	fmt.Fprintf(&b, "# note: each reading is divided by the site's charger peak when the file was saved\n")
	b.WriteString("t_seconds,load_fraction\n")
	for k, v := range fd.KW {
		fmt.Fprintf(&b, "%d,%s\n", k*fd.Step, trim(math.Min(math.Max(v*1000/peakW, 0), 1), 6))
	}
	return b.String()
}

// uploadName is the name a file is kept by: its base name, on one line,
// not too long.
func uploadName(filename string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, path.Base(strings.ReplaceAll(filename, "\\", "/")))
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == "/" {
		name = "readings.csv"
	}
	if runes := []rune(name); len(runes) > _uploadName {
		name = string(runes[:_uploadName])
	}
	return name
}

// thousands writes a count with commas, such as "21,600".
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// uploadPage is what "Bring your own data" shows.
type uploadPage struct {
	// Load is true on an EV charging site: the file is a day of charger
	// load, not of solar power.
	Load bool
	// Example is the file format, a few rows.
	Example string
	// Legend is the legend of the day's chart.
	Legend []legendItem
	// Problem says why the file could not be checked, or saved.
	Problem string
	// FileName is the file that was checked, empty before one is.
	FileName string
	Checks   []check
	// Ready is true when every check passed, and Pending is then the
	// id the file is kept under until it is saved.
	Ready   bool
	Pending string
	// Site is the card of the site's sizes.
	Site []labelled
	// The preview of the day, as the Replay page shows a day.
	Tiles []tile
	Chart sunChart
	Note  string
}

// pendingUpload is a file that passed its checks, kept until it is saved.
type pendingUpload struct {
	name, content string
	at            time.Time
	view          uploadPage
}

// _uploadExample is the format box of the page: rows of a made-up site.
const (
	_uploadExample     = "time,solar_kw\n2025-03-01 07:30:00,1.20\n2025-03-01 07:31:00,1.26\n2025-03-01 07:32:00,1.31"
	_uploadLoadExample = "time,charger_kw\n2025-03-01 17:00:00,2.10\n2025-03-01 18:00:00,3.40\n2025-03-01 19:00:00,2.85"
)

// _savedUse is the source an uploaded day of charger load is listed
// under.
const _savedUse = "your data"

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request, sess session) {
	s.renderUpload(w, r, sess, http.StatusOK, uploadPage{})
}

// renderUpload writes "Bring your own data" with what was found.
func (s *Server) renderUpload(w http.ResponseWriter, r *http.Request, sess session, status int, view uploadPage) {
	ctx := r.Context()
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	p := s.newPage(r, sess, "replay", "Upload your own data", &f)
	p.Parent, p.ParentURL = "Replay", "/replay"
	view.Example = _uploadExample
	if st := siteOf(p.settings); p.settings != nil && st.Grid() {
		view.Load, view.Example = true, _uploadLoadExample
		gpus := "None found yet"
		if f.GPUs > 0 {
			gpus = fmt.Sprintf("%d found on %s", f.GPUs, plural(len(f.Servers), "server", "servers"))
		}
		view.Site = []labelled{{"Grid connection", kw(st.ConnectionLimitW)}, {"Charger peak", kw(st.OtherLoadPeakW)}, {"GPUs", gpus}}
	} else if site, err := s.siteSizes(ctx); err == nil {
		view.Site = siteCard(site, f)
	} else {
		s.cfg.Logger.Printf("console: %v", err)
	}
	p.Upload = &view
	s.render(w, r, status, s.pages["upload"], "layout", p)
}

// siteCard is the card of the sizes a file's readings are replayed on.
func siteCard(site simSite, f fleet) []labelled {
	gpus := "None found yet"
	if f.GPUs > 0 {
		gpus = fmt.Sprintf("%d found on %s", f.GPUs, plural(len(f.Servers), "server", "servers"))
	}
	return []labelled{
		{"Solar", kw(site.PVPeakW)},
		{"Inverter", kw(site.RatedACW)},
		{"Battery", fmt.Sprintf("%s kWh, %s%% reserve", trim(site.Battery.CapacityWh/1000, 1), trim(site.Battery.ReservePct, 1))},
		{"GPUs", gpus},
	}
}

// handleUploadPost checks a file of readings. It reads the form itself,
// so that a file that is too large gets its own line rather than a form
// that is out of date.
func (s *Server) handleUploadPost(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auth.session(r)
	if !ok {
		http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, _uploadForm)
	err := r.ParseMultipartForm(_uploadForm)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		s.renderUpload(w, r, sess, http.StatusRequestEntityTooLarge, uploadPage{Problem: "The file is larger than 5 MB."})
		return
	case err != nil:
		s.renderUpload(w, r, sess, http.StatusBadRequest, uploadPage{Problem: "The file could not be read. Choose it again."})
		return
	case !s.auth.goodToken(r, sess):
		http.Error(w, "This form is out of date. Go back, reload the page and try again.", http.StatusForbidden)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		s.renderUpload(w, r, sess, http.StatusUnprocessableEntity, uploadPage{Problem: "Choose a file of readings first."})
		return
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, _uploadMax+1))
	switch {
	case err != nil:
		s.renderUpload(w, r, sess, http.StatusBadRequest, uploadPage{Problem: "The file could not be read. Choose it again."})
		return
	case len(data) > _uploadMax:
		s.renderUpload(w, r, sess, http.StatusRequestEntityTooLarge, uploadPage{Problem: "The file is larger than 5 MB."})
		return
	}
	view, status := s.checkUpload(r.Context(), uploadName(header.Filename), data)
	s.renderUpload(w, r, sess, status, view)
}

// checkUpload checks a file and, when it passes, keeps it to be saved and
// previews its day.
func (s *Server) checkUpload(ctx context.Context, name string, data []byte) (uploadPage, int) {
	view := uploadPage{FileName: name}
	if settings, err := s.settings(ctx); err == nil && siteOf(settings).Grid() {
		return s.checkLoadUpload(ctx, name, data, siteOf(settings))
	}
	site, err := s.siteSizes(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
		view.Problem = "The simulator is not answering, so the site's sizes are not known. Try again in a moment."
		return view, http.StatusBadGateway
	}
	r, problem := readReadings(data, "solar")
	if problem != "" {
		view.Problem = problem
		return view, http.StatusUnprocessableEntity
	}
	checks, fd := checkReadings(r, site.PVPeakW, false)
	view.Checks = checks
	if fd == nil {
		return view, http.StatusUnprocessableEntity
	}
	zone, err := s.siteZone(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: the site's time zone: %v", err)
		view.Problem = "The site controller is not answering, so the site's time zone is not known. Try again in a moment."
		return view, http.StatusBadGateway
	}
	content := traceContent(name, *fd, site.PVPeakW, zone, s.cfg.Now())
	d, fractions, err := traceDay(name, content)
	if err != nil {
		s.cfg.Logger.Printf("console: an uploaded day: %v", err)
		view.Problem = "The file could not be turned into a day to replay."
		return view, http.StatusUnprocessableEntity
	}
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	pl := planOf(sun{day: d, fractions: fractions}, f, site)
	view.Ready = true
	view.Tiles, view.Chart, view.Note = dayTiles(pl), newSunChart(pl), realSize(d, site.PVPeakW, true)
	// The chart of the upload page is a little lower, as the design has it.
	view.Chart.Height = 260
	view.Legend = []legendItem{{Name: "Solar power in your file", Colour: _colourSun}}
	view.Pending = s.keepUpload(pendingUpload{name: name, content: content, view: view})
	return view, http.StatusOK
}

// checkLoadUpload checks a file of charger load for an EV charging site
// and, when it passes, keeps it to be saved and previews its day.
func (s *Server) checkLoadUpload(ctx context.Context, name string, data []byte, st siteSettings) (uploadPage, int) {
	view := uploadPage{FileName: name, Load: true}
	r, problem := readReadings(data, "charger")
	if problem != "" {
		view.Problem = problem
		return view, http.StatusUnprocessableEntity
	}
	checks, fd := checkReadings(r, st.OtherLoadPeakW, true)
	view.Checks = checks
	if fd == nil {
		return view, http.StatusUnprocessableEntity
	}
	zone, err := s.siteZone(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: the site's time zone: %v", err)
		view.Problem = "The site controller is not answering, so the site's time zone is not known. Try again in a moment."
		return view, http.StatusBadGateway
	}
	content := loadTraceContent(name, *fd, st.OtherLoadPeakW, zone, s.cfg.Now())
	d, fractions, err := traceDay(name, content)
	if err != nil {
		s.cfg.Logger.Printf("console: an uploaded day: %v", err)
		view.Problem = "The file could not be turned into a day to replay."
		return view, http.StatusUnprocessableEntity
	}
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	shape := &choosePage{}
	fillLoadShape(shape, st, f, sun{day: d, fractions: fractions})
	view.Ready = true
	view.Tiles, view.Chart, view.Note, view.Legend = shape.Tiles, shape.Chart, shape.Note, shape.Legend
	view.Chart.Height = 260
	view.Pending = s.keepUpload(pendingUpload{name: name, content: content, view: view})
	return view, http.StatusOK
}

// keepUpload keeps a file that passed until it is saved, and returns the
// id it is kept by. The oldest goes when too many are kept.
func (s *Server) keepUpload(p pendingUpload) string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	id := hex.EncodeToString(raw)
	p.view.Pending = id
	now := s.cfg.Now()
	p.at = now
	s.mu.Lock()
	defer s.mu.Unlock()
	oldest := ""
	for key, kept := range s.uploads {
		if now.Sub(kept.at) > _pendingFor {
			delete(s.uploads, key)
		} else if oldest == "" || kept.at.Before(s.uploads[oldest].at) {
			oldest = key
		}
	}
	if len(s.uploads) >= _pendingMax {
		delete(s.uploads, oldest)
	}
	s.uploads[id] = p
	return id
}

// handleUploadSave saves a file that passed its checks and opens the
// Replay page with its day chosen.
func (s *Server) handleUploadSave(w http.ResponseWriter, r *http.Request, sess session) {
	id := r.PostFormValue("upload")
	s.mu.Lock()
	p, ok := s.uploads[id]
	if ok && s.cfg.Now().Sub(p.at) > _pendingFor {
		delete(s.uploads, id)
		ok = false
	}
	s.mu.Unlock()
	if !ok {
		s.renderUpload(w, r, sess, http.StatusNotFound, uploadPage{Problem: "That file is no longer here to save. Upload it again."})
		return
	}
	ctx, cancel := contextWithTimeout(r, s.cfg.Timeout)
	resp, err := s.inv.SaveTrace(ctx, &inventoryv1.SaveTraceRequest{Trace: &inventoryv1.SavedTrace{Name: p.name, Content: p.content}})
	cancel()
	if err != nil {
		s.cfg.Logger.Printf("console: save %s: %v", p.name, err)
		view := p.view
		view.Problem = "The data could not be saved. Check that the inventory manager is running, then try again."
		s.renderUpload(w, r, sess, http.StatusBadGateway, view)
		return
	}
	s.mu.Lock()
	delete(s.uploads, id)
	s.mu.Unlock()
	file := savedFile(resp.GetTrace().GetId())
	if p.view.Load {
		http.Redirect(w, r, "/replay?"+url.Values{"use": {_savedUse}, "day": {file}}.Encode(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/replay?"+url.Values{"region": {_savedRegion}, "day": {file}}.Encode(), http.StatusSeeOther)
}
