// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// _testPeakW is the fake simulator's solar peak.
const _testPeakW = 8000.0

// readingsFile writes a file of readings: a header, then a row for each
// time from start, step seconds apart, for the given number of rows. kw
// gives each row's power as written; a row it returns "skip" for is left
// out.
func readingsFile(start string, step, rows int, kw func(at time.Time, secs int) string) string {
	from, err := time.Parse(_readingTime, start)
	if err != nil {
		panic(err)
	}
	var b strings.Builder
	b.WriteString("time,solar_kw\n")
	for i := range rows {
		at := from.Add(time.Duration(i*step) * time.Second)
		secs := at.Hour()*3600 + at.Minute()*60 + at.Second()
		v := kw(at, secs)
		if v == "skip" {
			continue
		}
		fmt.Fprintf(&b, "%s,%s\n", at.Format(_readingTime), v)
	}
	return b.String()
}

// testDayKW is the test day's sun on a site of peak kW, as a file writes
// it.
func testDayKW(peakKW float64) func(time.Time, int) string {
	return func(_ time.Time, secs int) string {
		return trim(testFraction(secs)*peakKW, 4)
	}
}

// _testDayFile is the test day as a file of readings at the fake
// simulator's peak.
var _testDayFile = readingsFile(_testDate+" 00:00:00", _testStep, _daySeconds/_testStep, testDayKW(_testPeakW/1000))

// checkTexts is the lines of a file's checks, each with "ok", "failed"
// or "skipped" in front.
func checkTexts(data string, peakW float64) ([]string, *fileDay, string) {
	r, problem := readReadings([]byte(data), "solar")
	if problem != "" {
		return nil, nil, problem
	}
	checks, fd := checkReadings(r, peakW, false)
	var out []string
	for _, c := range checks {
		state := "failed"
		switch {
		case c.OK:
			state = "ok"
		case c.Skipped:
			state = "skipped"
		}
		out = append(out, state+": "+c.Text)
	}
	return out, fd, ""
}

func TestAFileOfReadingsPassesItsFourChecks(t *testing.T) {
	got, fd, problem := checkTexts(_testDayFile, _testPeakW)
	want := []string{
		"ok: 288 readings, one every 5 minutes", "ok: One full day, midnight to midnight",
		"ok: No gaps in the readings", "ok: Highest reading 8 kW, within your 8 kW peak",
	}
	if problem != "" || strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("checks = %q %q, want %q", got, problem, want)
	}
	if fd == nil || fd.Step != _testStep || fd.Date.Format("2006-01-02") != _testDate || len(fd.KW) != _daySeconds/_testStep {
		t.Fatalf("the day = %+v", fd)
	}

	// Two and a half days at 4 seconds: the first full day is used, and
	// a time of day before it does not count.
	file := readingsFile("2024-02-28 12:00:00", 4, 2*21600+10800, func(time.Time, int) string { return "1" })
	got, fd, _ = checkTexts(file, _testPeakW)
	if got[0] != "ok: 54,000 readings, one every 4 seconds" || got[1] != "ok: 2 full days, midnight to midnight. The first, 29 February 2024, is used" {
		t.Errorf("checks of 2.5 days = %q", got)
	}
	if fd == nil || fd.Date.Format("2006-01-02") != "2024-02-29" {
		t.Errorf("the day used = %+v, want 29 February", fd)
	}
}

func TestAFileThatBreaksARuleFailsWithThatRulesLine(t *testing.T) {
	day := func(step int, kw func(time.Time, int) string) string {
		return readingsFile(_testDate+" 00:00:00", step, _daySeconds/step, kw)
	}
	sun := testDayKW(_testPeakW / 1000)
	for name, c := range map[string]struct {
		file string
		// rule is the check that fails, from 1, and line its text.
		rule int
		line string
	}{
		"too close": {day(2, sun), 1, "One reading every 2 seconds. Use one every 4 seconds to 5 minutes."},
		"too far":   {day(600, sun), 1, "One reading every 10 minutes. Use one every 4 seconds to 5 minutes."},
		"not a day": {day(7, sun), 1, "One reading every 7 seconds, which does not divide a day evenly."},
		"uneven": {strings.Replace(_testDayFile, _testDate+" 12:00:00", _testDate+" 12:01:00", 1), 1,
			"The readings are not evenly spaced: line 146 is off the spacing of one every 5 minutes."},
		"out of order": {strings.Replace(_testDayFile, _testDate+" 12:00:00", _testDate+" 11:00:00", 1), 1,
			"The readings are not in time order: line 146 is not later than the line before."},
		"no full day": {readingsFile(_testDate+" 06:00:00", 300, 144, sun), 2,
			"No full day, midnight to midnight: the readings run from 10 Jun 2001 06:00 to 10 Jun 2001 17:55."},
		"not on midnight": {readingsFile(_testDate+" 00:01:00", 300, 600, sun), 2,
			"No full day, midnight to midnight: no reading falls on midnight."},
		"a gap": {day(300, func(at time.Time, secs int) string {
			if secs >= 12*3600 && secs < 12*3600+900 {
				return "skip"
			}
			return sun(at, secs)
		}), 3, "3 readings missing on 10 June 2001, the first at 12:00:00."},
		"an empty reading": {strings.Replace(_testDayFile, _testDate+" 00:05:00,0", _testDate+" 00:05:00,", 1), 3,
			"1 reading missing on 10 June 2001, the first at 00:05:00."},
		"below zero": {strings.Replace(_testDayFile, _testDate+" 00:05:00,0", _testDate+" 00:05:00,-0.02", 1), 4,
			"A reading is below zero: -0.02 kW on line 3."},
		"above the peak": {day(300, testDayKW(9.5)), 4,
			"Highest reading 9.5 kW, above your 8 kW peak. Change Solar on the Site page, or check the file."},
	} {
		t.Run(name, func(t *testing.T) {
			got, fd, problem := checkTexts(c.file, _testPeakW)
			if problem != "" || len(got) != 4 {
				t.Fatalf("checks = %q, problem %q", got, problem)
			}
			if fd != nil {
				t.Error("a day to use, from a file that fails")
			}
			if want := "failed: " + c.line; got[c.rule-1] != want {
				t.Errorf("rule %d: %q, want %q", c.rule, got[c.rule-1], want)
			}
			// The rules before it pass, and the ones after it are not
			// checked, except the last, which every reading is held to.
			for i, line := range got {
				switch {
				case i == c.rule-1:
				case i < c.rule-1 || i == 3:
					if !strings.HasPrefix(line, "ok: ") {
						t.Errorf("rule %d: %q, want it passed", i+1, line)
					}
				case !strings.HasPrefix(line, "skipped: "):
					t.Errorf("rule %d: %q, want it not checked", i+1, line)
				}
			}
		})
	}
}

func TestAFileThatCannotBeReadSaysWhy(t *testing.T) {
	for file, want := range map[string]string{
		"":                              "The file is empty.",
		"time,power\n":                  "The first line must be the header time,solar_kw.",
		"time,solar_kw\n2001-06-10,1\n": "Line 2: want a time and a number of kW, such as 2025-03-01 12:00:00,4.2.",
		"time,solar_kw\n2001-06-10 00:00:00,1,2\n":  "Line 2: want a time and a number of kW, such as 2025-03-01 12:00:00,4.2.",
		"time,solar_kw\n2001-06-10 00:00:00,lots\n": `Line 2: "lots" is not a number of kW.`,
		"time,solar_kw\n2001-06-10 00:00:00,1\n":    "The file has fewer than two readings.",
		"time,solar_kw\n\xff\n":                     "The file is not a text file. Save it as CSV and try again.",
	} {
		if _, problem := readReadings([]byte(file), "solar"); problem != want {
			t.Errorf("%q: %q, want %q", file, problem, want)
		}
	}
	// A header written another way, with Windows line ends and a byte
	// order mark, is read.
	if _, problem := readReadings([]byte("\xef\xbb\xbfTime, Solar_kW\r\n2001-06-10 00:00:00,1\r\n2001-06-10 00:05:00,1\r\n"), "solar"); problem != "" {
		t.Errorf("a file from a spreadsheet: %q", problem)
	}
}

func TestTraceOfAFileIsTheReadingsOverThePeak(t *testing.T) {
	_, fd, _ := checkTexts(_testDayFile, _testPeakW)
	zone := time.FixedZone("", -(9*3600 + 30*60))
	content := traceContent("site, west.csv", *fd, _testPeakW, zone, time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC))
	for _, line := range []string{
		"# source: Readings uploaded from the file site, west.csv on 14 December 2026\n",
		"# name: site, west.csv\n# region: Your data\n# kind: recorded\n# date: 2001-06-10\n# clock: -09:30\n# step_seconds: 300\n# peak_mw: 0.008\n",
		"t_seconds,pv_fraction\n0,0\n300,0\n",
		"\n43200,1\n",
	} {
		if !strings.Contains(content, line) {
			t.Errorf("the trace has no %q:\n%s", line, content[:400])
		}
	}
	d, fractions, err := traceDay("saved:3", content)
	if err != nil {
		t.Fatal(err)
	}
	if d.File != "saved:3" || d.Name != "site, west.csv" || d.Region != _savedRegion || !d.saved() || d.tag() != "Recorded" ||
		d.Zone().String() == "UTC" || len(fractions) != _daySeconds/_testStep {
		t.Fatalf("the day = %+v", d)
	}
	for i, v := range fractions {
		if want := testFraction(i * _testStep); abs(v-want) > 1e-4 {
			t.Fatalf("row %d: %v, want %v", i, v, want)
		}
	}
}

func TestUploadNameIsTheFilesOwnOnOneLine(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Users\me\day.csv`:    "day.csv",
		"../../day.csv":          "day.csv",
		"a\nb.csv":               "ab.csv",
		"":                       "readings.csv",
		strings.Repeat("é", 200): strings.Repeat("é", _uploadName),
	} {
		if got := uploadName(in); got != want {
			t.Errorf("uploadName(%q) = %q, want %q", in, got, want)
		}
	}
	if thousands(21600) != "21,600" || thousands(288) != "288" || thousands(1234567) != "1,234,567" {
		t.Error("thousands")
	}
}

// upload posts a file to "Upload your own data".
func (b *browser) upload(name, content string) answer {
	b.t.Helper()
	page := b.get("/replay/upload")
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("token", b.token(page))
	part, err := w.CreateFormFile("file", name)
	if err != nil {
		b.t.Fatal(err)
	}
	_, _ = part.Write([]byte(content))
	_ = w.Close()
	req, err := http.NewRequest(http.MethodPost, b.base+"/replay/upload", &body)
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	return b.do(req)
}

var (
	_tilesRE   = regexp.MustCompile(`font-size: 22px[^>]*>([^<]+)<`)
	_pendingRE = regexp.MustCompile(`name="upload" value="([0-9a-f]+)"`)
)

func TestBringYourOwnData(t *testing.T) {
	tc, b := newReplayConsole(t)

	page := b.get("/replay/upload")
	if page.status != http.StatusOK {
		t.Fatalf("GET /replay/upload = %d", page.status)
	}
	says(t, page.body, "Upload your own data", `enctype="multipart/form-data"`, "Check the file",
		"<span>8 kW</span>", "<span>5 kW</span>", "<span>20 kWh, 15% reserve</span>", "<span>4 found on 2 servers</span>",
		`href="/site"`, "Choose a file and WattPlane checks it here.")

	// The test day as a file: it passes, and previews the facts of the
	// simulator's own day.
	page = b.upload("my site.csv", _testDayFile)
	if page.status != http.StatusOK {
		t.Fatalf("an upload = %d: %s", page.status, page.body)
	}
	says(t, page.body, "Ready to replay", "my site.csv", "Uploaded just now", `href="/replay/upload"`,
		"288 readings, one every 5 minutes", "One full day, midnight to midnight", "No gaps in the readings",
		"Highest reading 8 kW, within your 8 kW peak", "Solar power in your file", "GPUs at full power 2 kW",
		"Save and use this data")
	builtIn := b.get("/replay?day=" + _testDay)
	got := _tilesRE.FindAllStringSubmatch(page.body, -1)
	if len(got) != 3 {
		t.Fatalf("the preview's facts %q, want three", got)
	}
	for _, m := range got {
		if !strings.Contains(builtIn.body, ">"+m[1]+"<") {
			t.Errorf("the preview says %q, the built-in day does not", m[1])
		}
	}

	// Save and use this data: kept behind the inventory manager, and the
	// Replay page opens with it chosen under "Your data".
	m := _pendingRE.FindStringSubmatch(page.body)
	if m == nil {
		t.Fatal("no file to save on the page")
	}
	saved := b.post("/replay/upload/save", url.Values{"token": {b.token(page)}, "upload": {m[1]}})
	if saved.status != http.StatusSeeOther || len(tc.inv.traces) != 1 {
		t.Fatalf("Save = %d to %q, %d saved", saved.status, saved.location, len(tc.inv.traces))
	}
	file := savedFile(tc.inv.traces[0].GetId())
	if want := "/replay?" + (url.Values{"day": {file}, "region": {"Your data"}}).Encode(); saved.location != want {
		t.Errorf("Save leads to %q, want %q", saved.location, want)
	}
	if !strings.Contains(tc.inv.traces[0].GetContent(), "# source: Readings uploaded from the file my site.csv on ") {
		t.Errorf("the saved trace: %.300s", tc.inv.traces[0].GetContent())
	}
	// Saved once only.
	if again := b.post("/replay/upload/save", url.Values{"token": {b.token(page)}, "upload": {m[1]}}); again.status != http.StatusNotFound ||
		!strings.Contains(again.body, "That file is no longer here to save. Upload it again.") || len(tc.inv.traces) != 1 {
		t.Errorf("a second save = %d, %d saved", again.status, len(tc.inv.traces))
	}

	page = b.get(saved.location)
	says(t, page.body, `aria-label="Solar data"`, ">North<", ">Your data<", ">my site.csv<", "Sun 10 Jun 2001",
		">Uploaded.<", `data-day="`+file+`" aria-current="true"`)
	for _, m := range got {
		if !strings.Contains(page.body, ">"+m[1]+"<") {
			t.Errorf("the preview said %q, the saved day does not", m[1])
		}
	}

	// It replays from its content, by its own name.
	if got := b.startReplay(file, "288"); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	r := tc.sim.get().replay
	if r == nil || r.Trace != "" || r.TraceName != file || r.TraceContent != tc.inv.traces[0].GetContent() || r.name() != file {
		t.Fatalf("POST /replay = %+v", r)
	}
	if run := tc.inv.lastRun(); run.GetTrace() != file || run.GetTitle() != "my site.csv" {
		t.Errorf("the run as kept = %v", run)
	}
	// The run goes on while the simulator replays it.
	tc.step(tick{site: siteTime(t, 1, "14:00"), limitW: 400, pvW: 4000, chargePct: 100})
	if got := b.get("/replay/run"); got.status != http.StatusOK || strings.Contains(got.body, "stopped replaying") {
		t.Errorf("the running page = %d", got.status)
	}
	// A saved day is read from the inventory manager once.
	if tc.inv.gets != 1 {
		t.Errorf("GetTrace called %d times, want 1", tc.inv.gets)
	}
}

func TestBringYourOwnDataSaysWhatIsWrong(t *testing.T) {
	tc, b := newReplayConsole(t)

	// A file that fails a check: no Save, and the checks say why.
	page := b.upload("short.csv", readingsFile(_testDate+" 06:00:00", 300, 144, testDayKW(8)))
	if page.status != http.StatusUnprocessableEntity {
		t.Errorf("a file that fails = %d", page.status)
	}
	says(t, page.body, "Not ready", "No full day, midnight to midnight", "Not checked until the file has a full day")
	saysNot(t, page.body, "Save and use this data", "Ready to replay")

	// A file that is not readings.
	page = b.upload("notes.txt", "hello\n")
	says(t, page.body, "The first line must be the header time,solar_kw.", "notes.txt", ">Replace<")

	// No file, and a file over 5 MB.
	page = b.upload("", "")
	says(t, page.body, "Choose a file of readings first.")
	page = b.upload("big.csv", "time,solar_kw\n"+strings.Repeat("2001-06-10 00:00:00,0.000\n", _uploadMax/26+1))
	if page.status != http.StatusRequestEntityTooLarge || !strings.Contains(page.body, "The file is larger than 5 MB.") {
		t.Errorf("a file over 5 MB = %d", page.status)
	}

	// The form needs its token.
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, _ := w.CreateFormFile("file", "day.csv")
	_, _ = part.Write([]byte(_testDayFile))
	_ = w.Close()
	req, _ := http.NewRequest(http.MethodPost, b.base+"/replay/upload", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	if got := b.do(req); got.status != http.StatusForbidden {
		t.Errorf("an upload without the token = %d, want 403", got.status)
	}
	// And a session.
	req, _ = http.NewRequest(http.MethodPost, b.base+"/replay/upload", strings.NewReader(""))
	if got := tc.browser().do(req); got.status != http.StatusSeeOther || got.location != "/sign-in" {
		t.Errorf("an upload without a session = %d to %q", got.status, got.location)
	}

	// The site controller gives the clock: without it nothing is kept.
	tc.set(false, false)
	page = b.upload("day.csv", _testDayFile)
	says(t, page.body, "The site controller is not answering, so the site&#39;s time zone is not known.")
	saysNot(t, page.body, "Save and use this data")
	tc.set(true, false)

	// The inventory manager refuses the save: the preview stays.
	page = b.upload("day.csv", _testDayFile)
	tc.inv.mu.Lock()
	tc.inv.tracesErr = status.Error(codes.Unavailable, "down")
	tc.inv.mu.Unlock()
	m := _pendingRE.FindStringSubmatch(page.body)
	got := b.post("/replay/upload/save", url.Values{"token": {b.token(page)}, "upload": {m[1]}})
	if got.status != http.StatusBadGateway {
		t.Errorf("a save that fails = %d", got.status)
	}
	says(t, got.body, "The data could not be saved.", "Ready to replay", "Save and use this data")

	// While it is down the simulator's days are still listed.
	page = b.get("/replay")
	says(t, page.body, ">Clear day<")
	saysNot(t, page.body, "Your data")
}

// An EV charging site takes a day of charger load: hourly readings in
// kW or W, kept at its real size, and replayed like a recorded day.
func TestUploadADayOfChargerLoad(t *testing.T) {
	tc, b := newReplayConsole(t)
	tc.sharedSite("6000", "4000")

	page := b.get("/replay")
	says(t, page.body, `href="/replay/upload"`, "Upload your own data")
	page = b.get("/replay/upload")
	says(t, page.body, "the charger load in kW or W", "time,charger_kw", "One reading every 4 seconds to 1 hour",
		">Grid connection<", ">6 kW<", ">Charger peak<", ">4 kW<")
	saysNot(t, page.body, "solar", "Solar", "Battery")

	// A file of solar power is not one of charger load.
	wrong := b.upload("sun.csv", _testDayFile)
	if wrong.status != http.StatusUnprocessableEntity {
		t.Fatalf("a solar file = %d", wrong.status)
	}
	says(t, wrong.body, "The first line must be the header time,charger_kw.")

	// A day of hourly readings in watts: 500 W, and 2,000 W from 17:00 to
	// 20:00.
	var file strings.Builder
	file.WriteString("time,charger_w\n")
	for h := 0; h < 24; h++ {
		w := 500
		if h >= 17 && h < 20 {
			w = 2000
		}
		fmt.Fprintf(&file, "2024-03-05 %02d:00:00,%d\n", h, w)
	}
	page = b.upload("garage.csv", file.String())
	if page.status != http.StatusOK {
		t.Fatalf("an upload = %d: %s", page.status, page.body)
	}
	says(t, page.body, "Ready to replay", "garage.csv", "24 readings, one every hour", "One full day, midnight to midnight",
		"No gaps in the readings", "Highest reading 2 kW, within your 4 kW charger peak",
		">Highest charger load<", ">2 kW<", ">Charger energy<", ">Chargers<", ">GPUs at full power<",
		"Your file. Shown at its real size.", "Save and use this data")

	m := _pendingRE.FindStringSubmatch(page.body)
	if m == nil {
		t.Fatal("no file to save on the page")
	}
	saved := b.post("/replay/upload/save", url.Values{"token": {b.token(page)}, "upload": {m[1]}})
	if saved.status != http.StatusSeeOther || len(tc.inv.traces) != 1 {
		t.Fatalf("Save = %d to %q, %d saved", saved.status, saved.location, len(tc.inv.traces))
	}
	content := tc.inv.traces[0].GetContent()
	for _, want := range []string{"# use: your data", "# peak_w: 4000", "t_seconds,load_fraction", "\n0,0.125\n", "\n61200,0.5\n",
		"# note: each reading is divided by the site's charger peak when the file was saved"} {
		if !strings.Contains(content, want) {
			t.Errorf("the saved trace has no %q: %.400s", want, content)
		}
	}
	file1 := savedFile(tc.inv.traces[0].GetId())

	// It is listed under "Your data", named by its file and captioned
	// "Uploaded."
	page = b.get(saved.location)
	says(t, page.body, ">Your data<", ">garage.csv<", "Tue 5 Mar 2024", ">Uploaded.<", `data-day="`+file1+`" aria-current="true"`)

	// The charger peak is changed after the file was saved: the day
	// follows it as any day does, and the line says so.
	tc.sharedSite("9000", "6000")
	says(t, b.get(saved.location).body,
		"Your file was saved at a 4 kW charger peak. This site&#39;s chargers peak at 6 kW, so the day is shown 1.5 times larger. Only the size is changed.",
		">Highest charger load<", ">3 kW<")

	// A file with a reading above the site's charger peak is not taken.
	high := b.upload("high.csv", strings.ReplaceAll(file.String(), ",2000\n", ",6500\n"))
	if high.status != http.StatusUnprocessableEntity {
		t.Errorf("a file above the charger peak = %d, want it refused", high.status)
	}
	says(t, high.body, "Highest reading 6.5 kW, above your 6 kW charger peak. Change Charger peak on the Site page, or check the file.")
	saysNot(t, high.body, "Save and use this data")
	tc.sharedSite("6000", "4000")

	// It replays from its content.
	if got := b.post("/replay/start", url.Values{"token": {b.token(page)}, "day": {file1}, "speed": {"144"}}); got.status != http.StatusSeeOther {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	r := tc.sim.get().replay
	if r == nil || r.Kind != _kindGrid || r.Trace != "" || r.TraceName != file1 || !strings.Contains(r.TraceContent, "t_seconds,load_fraction") {
		t.Fatalf("the simulator's replay = %+v", r)
	}
	says(t, b.get("/replay/run").body, "Replaying garage.csv")

	// The saved day is one of charger load: a solar site's list leaves
	// it out.
	if days := tc.srv.savedDays(context.Background(), false); len(days) != 0 {
		t.Errorf("%d saved days of solar power, want none", len(days))
	}
}
