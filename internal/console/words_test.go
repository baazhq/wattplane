// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// _oldWords are the words the console no longer says, on any page, in any
// letter case.
var _oldWords = []string{
	"other load", "left for compute", "at that moment", "readings over", "spell", "budget from outside", "spare power",
	"without power", "dark for", "where are your gpus", "shared connection", "connection limit",
	"gpus are simulated", "coming soon", "data centre rack", "room or venue", "went over its", "was over its",
}

var _anyTagRE = regexp.MustCompile(`<(/?)([a-zA-Z0-9]+)([^>]*)>`)

// pageWords is the words of a page outside its side menu, its charts and
// its tables: what a person reads on it. What the page holds hidden, such
// as the fields of another site type, is not read.
func pageWords(body string) []string {
	if i := strings.Index(body, "<main"); i >= 0 {
		body = body[i:]
	}
	var out strings.Builder
	skip, depth, last := "", 0, 0
	for _, m := range _anyTagRE.FindAllStringSubmatchIndex(body, -1) {
		closing, name, attrs := body[m[2]:m[3]] == "/", strings.ToLower(body[m[4]:m[5]]), body[m[6]:m[7]]
		if skip == "" {
			out.WriteString(body[last:m[0]])
			out.WriteString(" ")
		}
		last = m[1]
		switch {
		case skip != "" && name == skip && closing:
			if depth--; depth == 0 {
				skip = ""
			}
		case skip != "" && name == skip && !strings.HasSuffix(attrs, "/"):
			depth++
		case skip == "" && !closing && (name == "table" || name == "svg" || name == "script" || name == "style" || name == "pre" ||
			strings.Contains(attrs, "data-chart") || strings.Contains(attrs, " hidden ") || strings.HasSuffix(attrs, " hidden")):
			if name != "input" {
				skip, depth = name, 1
			}
		}
	}
	out.WriteString(body[last:])
	var words []string
	for _, w := range strings.Fields(strings.NewReplacer("&#39;", "'", "&#43;", "+", "&amp;", "&").Replace(out.String())) {
		// The "/" between the parts of the path at the top is no word.
		if strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			words = append(words, w)
		}
	}
	return words
}

// With one site of each type and one finished replay each, no page says
// an old word, and each page stays under its number of words.
func TestPagesKeepToTheirWords(t *testing.T) {
	tc, _ := newReplayConsole(t)
	tc.inv.mu.Lock()
	tc.inv.sites = nil
	tc.inv.mu.Unlock()
	tc.seed = true
	tc.start()
	b := tc.browser()
	b.signIn(_testEmail, _testPassword)

	limits := map[string]int{"Sites": 80, "New site": 132, "Replay": 181, "Running": 190, "Results": 136, "Site": 70}
	look := func(kind, path string) string {
		t.Helper()
		page := b.get(path)
		if page.status != 200 {
			t.Fatalf("GET %s = %d", path, page.status)
		}
		lower := strings.ToLower(page.body)
		for _, old := range _oldWords {
			if strings.Contains(lower, old) {
				t.Errorf("%s says %q", path, old)
			}
		}
		if most, ok := limits[kind]; ok {
			if words := pageWords(page.body); len(words) >= most {
				t.Errorf("%s has %d words, want under %d: %s", path, len(words), most, strings.Join(words, " "))
			} else {
				t.Logf("%s (%s): %d words of %d", path, kind, len(words), most)
			}
		}
		return page.body
	}

	// The garage: an EV charging site, and a replay of a charging day.
	look("Sites", "/sites")
	look("New site", "/sites/new")
	look("New site", "/sites/new?type=shared")
	look("New site", "/sites/new?type=solar")
	replay := b.get("/replay")
	look("Replay", "/replay")
	if got := b.post("/replay/start", map[string][]string{"token": {b.token(replay)}, "day": {_testLoadDay}, "speed": {"144"}}); got.status != 303 {
		t.Fatalf("Start replay = %d: %s", got.status, got.body)
	}
	step := func(n int, hhmm string, otherW float64, flexW int64) {
		tc.step(tick{site: loadTime(n, hhmm), meter: true, otherW: otherW, ceilingW: 5000, firmW: 400, limitW: flexW, rule: "supply"})
	}
	step(1, "00:00", 1000, 400)
	step(1, "08:00", 2000, 400)
	step(1, "18:00", 3500, 400)
	step(1, "18:01", 3500, 200)
	step(1, "20:00", 1000, 400)
	look("Running", "/replay/run")
	step(2, "00:00", 1000, 400)
	if run := tc.inv.lastRun(); tc.srv.live() != nil || run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatalf("the garage's replay ended %v", run.GetOutcome())
	}
	says(t, look("Results", "/results"), "Limit held", "data-overshoots")
	says(t, look("", "/results/compare"), "Two finished replays needed")
	// Compare with two replays on it. It has no number of words to keep
	// to: its two lists grow with the number of replays.
	tc.clock.Advance(7 * time.Minute)
	if got := b.post("/replay/start", map[string][]string{"token": {b.token(b.get("/replay"))}, "day": {_testLoadDay}, "speed": {"144"}}); got.status != 303 {
		t.Fatalf("Start a second replay = %d: %s", got.status, got.body)
	}
	step(1, "00:00", 1000, 400)
	step(1, "18:00", 3500, 200)
	step(2, "00:00", 1000, 400)
	if run := tc.inv.lastRun(); tc.srv.live() != nil || run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatalf("the garage's second replay ended %v", run.GetOutcome())
	}
	compare := look("", "/results/compare")
	says(t, compare, "Replay A vs Replay B", "data-compare-differs", "data-compare-foot")
	saysNot(t, compare, "Run A", "Run B", "·")
	look("Site", "/site")
	look("", "/gpus")
	look("", "/gpus/add")
	look("", "/settings")
	look("", "/replay/upload")
	look("", "/site/delete")

	// The rooftop: a solar site, and a replay of a clear day.
	var rooftop string
	for _, st := range tc.inv.sites {
		if !st.GetOpen() {
			rooftop = number(float64(st.GetId()))
		}
	}
	if a := b.post("/sites/open", map[string][]string{"token": {b.token(b.get("/sites"))}, "site": {rooftop}}); a.status != 303 {
		t.Fatalf("Open the rooftop = %d", a.status)
	}
	look("Replay", "/replay")
	b.startReplay(_testDay, "144")
	tc.step(tick{site: siteTime(t, 1, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
	tc.step(tick{site: siteTime(t, 1, "18:00"), loadW: 1140, chargePct: 93, limitW: 120, firmW: 250, rule: "battery_paced"})
	tc.step(tick{site: siteTime(t, 2, "02:00"), loadW: 1140, chargePct: 40, limitW: 120, firmW: 250, rule: "battery_paced"})
	tc.step(tick{site: siteTime(t, 2, "07:35"), pvW: 2100, loadW: 2000, chargePct: 30, limitW: 400, rule: "supply"})
	look("Running", "/replay/run")
	tc.step(tick{site: siteTime(t, 2, "14:00"), pvW: 2100, loadW: 2000, chargePct: 100, limitW: 400, rule: "supply"})
	if run := tc.inv.lastRun(); tc.srv.live() != nil || run.GetOutcome() != inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED {
		t.Fatalf("the rooftop's replay ended %v", run.GetOutcome())
	}
	says(t, look("Results", "/results"), "No downtime", "data-ways")
	look("Site", "/site")
	look("Sites", "/sites")
	look("", "/replay/upload")
	// Signed out.
	if page := tc.browser().get("/sign-in"); page.status != 200 {
		t.Fatalf("GET /sign-in = %d", page.status)
	} else {
		for _, old := range _oldWords {
			if strings.Contains(strings.ToLower(page.body), old) {
				t.Errorf("/sign-in says %q", old)
			}
		}
	}
}

// The colours of the dark console are gone from the templates, the
// stylesheet, the scripts and the Go that draws the graphs. The colours
// the side menu keeps (white text, the accent, the green dot, the faint
// marks) are not in this list.
func TestNoColourOfTheOldLookIsLeft(t *testing.T) {
	old := []string{
		"#0A0E15", "#0B1019", "#0E131C", "#1D2532", "#1B2230", "#151C29", "#E9EDF3", "#A3ACB9", "#8690A2", "#7D8694", "#6B7587",
		"#C9D0DB", "#D6DCE6", "#2E3644", "#9DB8FF", "#FF8F8F", "#FFB938", "#FFCB6B", "#FFD27A", "#080B11",
		"255,122,122", "255,143,143", "255,185,56", "255, 122, 122", "255, 143, 143", "255, 185, 56",
	}
	var files []string
	for _, pattern := range []string{"templates/*.html", "static/*.css", "static/*.js", "static/*.svg", "*.go"} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, found...)
	}
	if len(files) < 20 {
		t.Fatalf("%d files found", len(files))
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		content, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		upper := strings.ToUpper(string(content))
		for _, c := range old {
			if strings.Contains(upper, c) {
				t.Errorf("%s still has the colour %s", f, c)
			}
		}
	}
}
