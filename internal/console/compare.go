// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

// comparePage is the Compare page: two finished replays of the open
// site beside each other.
type comparePage struct {
	// Empty is true when the site has fewer than two finished replays.
	Empty bool
	// Same is true when one replay was chosen for both sides: the page
	// then says so and shows the two lists only.
	Same     bool
	OptionsA []compareOption
	OptionsB []compareOption
	// Differs is the line under the two lists: whether the two replays
	// are like for like, and what differs. Empty when one replay is on
	// both sides.
	Differs string
	Figures []compareFigure
	RunA    *compareRun
	RunB    *compareRun
	// Foot is the page's last line when both replays have the same one:
	// the data's caption, its real size and whether the GPUs are
	// simulated. SourceURL is the page it links to, empty with none.
	// When the two differ each card has its own.
	Foot, SourceURL string
}

// compareOption is one replay in a list. Label names it by its day,
// when it was started and its options. Started is that start as the
// script reads it and StartedText the part of Label it rewrites in the
// browser's own time.
type compareOption struct {
	ID          string
	Label       string
	Started     string
	StartedText string
	Selected    bool
}

// compareFigure is one figure of both replays: Replay A's value, then
// Replay B's. Note is left out when empty.
type compareFigure struct {
	Label string
	Value string
	Note  string
}

// compareRun is one replay's card.
type compareRun struct {
	Side     string
	Title    string
	Verdict  string
	Headline string
	Tags     []string
	Legend   []legendItem
	Plots    []comparePlot
	// RunTag and RunLine are the line under the card's title that says
	// what the replay ran on, as its Results page has it.
	RunTag, RunLine string
	// Foot is the card's own last line, with the page SourceURL it
	// links to: set only when the two replays' lines differ.
	Foot, SourceURL string
}

// comparePlot is one graph of a card. Title is empty for a card's only
// graph.
type comparePlot struct {
	Title string
	Plot  plot
}

func (s *Server) handleCompare(w http.ResponseWriter, r *http.Request, sess session) {
	p := s.newPage(r, sess, "overview", "Compare", nil)
	p.Parent, p.ParentURL = "Results", "/results"

	cctx, cancel := context.WithTimeout(r.Context(), s.cfg.Timeout)
	resp, err := s.inv.ListRuns(cctx, &inventoryv1.ListRunsRequest{
		Outcomes: []inventoryv1.RunOutcome{inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED},
		PageSize: 20,
		SiteId:   s.openSiteID(r.Context()),
	})
	cancel()
	if err != nil {
		s.cfg.Logger.Printf("console: compare runs: %v", err)
		p.Problem = "The inventory manager did not answer, so replays cannot be compared. Reload the page to try again."
		s.render(w, r, http.StatusOK, s.pages["compare"], "layout", p)
		return
	}

	runs := resp.GetRuns()
	if len(runs) < 2 {
		p.Compare = &comparePage{Empty: true}
		s.render(w, r, http.StatusOK, s.pages["compare"], "layout", p)
		return
	}

	// Replay A is the latest replay. A side that names no replay of the
	// list takes the first other replay that is like for like with the
	// other side, and with none the first other replay.
	runA, runB := pickRun(runs, r.URL.Query().Get("a")), pickRun(runs, r.URL.Query().Get("b"))
	if runA == nil && runB == nil {
		runA = runs[0]
	}
	if runA == nil {
		runA = partner(runs, runB)
	}
	if runB == nil {
		runB = partner(runs, runA)
	}
	clocks := s.clocks(r.Context())
	p.Compare = &comparePage{
		OptionsA: compareOptions(runs, runA.GetId(), clocks),
		OptionsB: compareOptions(runs, runB.GetId(), clocks),
	}
	if runA.GetId() == runB.GetId() {
		p.Compare.Same = true
		s.render(w, r, http.StatusOK, s.pages["compare"], "layout", p)
		return
	}
	like := likenessOf(runA, runB)
	p.Compare.Differs = like.line(runA, runB)

	// The two are read at the same time, and neither again while the
	// console keeps it.
	var (
		resA, resB *result
		errA, errB error
		wg         sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		resB, errB = s.resultOf(r.Context(), runB)
	}()
	resA, errA = s.resultOf(r.Context(), runA)
	wg.Wait()
	if errA != nil {
		s.cfg.Logger.Printf("console: compare run %d: %v", runA.GetId(), errA)
	}
	if errB != nil {
		s.cfg.Logger.Printf("console: compare run %d: %v", runB.GetId(), errB)
	}
	if errA != nil || errB != nil {
		// The two lists and the button stay: another replay can be
		// chosen for the side that failed.
		whose := "Replay A's"
		switch {
		case errA != nil && errB != nil:
			whose = "Replay A's and Replay B's"
		case errB != nil:
			whose = "Replay B's"
		}
		p.Problem = "Could not load " + whose + " readings. Choose another replay, or reload the page."
		s.render(w, r, http.StatusOK, s.pages["compare"], "layout", p)
		return
	}

	// One scale for both graphs: each is drawn up to the larger of the
	// two, on a copy, since the kept runs are never changed.
	if isGrid(resA.run) == isGrid(resB.run) {
		top := math.Max(resA.graphTopW(), resB.graphTopW())
		a, b := *resA, *resB
		a.atLeastW, b.atLeastW = top, top
		resA, resB = &a, &b
	}
	p.Compare.Figures = compareFigures(resA, resB, like)
	cardA := buildCompareRun(_replayA, resA, newResultPage(resA))
	cardB := buildCompareRun(_replayB, resB, newResultPage(resB))
	if cardA.Foot == cardB.Foot && cardA.SourceURL == cardB.SourceURL {
		// One line under both cards.
		p.Compare.Foot, p.Compare.SourceURL = cardA.Foot, cardA.SourceURL
		cardA.Foot, cardA.SourceURL, cardB.Foot, cardB.SourceURL = "", "", "", ""
	}
	p.Compare.RunA, p.Compare.RunB = cardA, cardB
	s.render(w, r, http.StatusOK, s.pages["compare"], "layout", p)
}

// pickRun is the run of a list with the id a query names, or nil.
func pickRun(runs []*inventoryv1.Run, rawID string) *inventoryv1.Run {
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil {
		return nil
	}
	for _, r := range runs {
		if r.GetId() == id {
			return r
		}
	}
	return nil
}

// The two sides as the page names them.
const _replayA, _replayB = "Replay A", "Replay B"

// partner is the run a side that names none takes: the first run of the
// list other than the given one that is like for like with it, and with
// none the first other run.
func partner(runs []*inventoryv1.Run, of *inventoryv1.Run) *inventoryv1.Run {
	var other *inventoryv1.Run
	for _, r := range runs {
		if r.GetId() == of.GetId() {
			continue
		}
		if likenessOf(of, r).all() {
			return r
		}
		if other == nil {
			other = r
		}
	}
	if other == nil {
		return runs[0]
	}
	return other
}

// likeness says in what two replays are like for like: the same day, the
// same site and the same GPUs. How fast each was played is not part of
// it.
type likeness struct{ day, site, gpus bool }

func (l likeness) all() bool { return l.day && l.site && l.gpus }

// likenessOf compares two runs by what each keeps: the day by its trace,
// its days and their scales; the site by every field kept of it; the
// GPUs by their number and their range of limits.
func likenessOf(a, b *inventoryv1.Run) likeness {
	fa, fb := a.GetFleet(), b.GetFleet()
	return likeness{
		day:  a.GetTrace() == b.GetTrace() && a.GetDays() == b.GetDays() && slices.Equal(a.GetDayScalePct(), b.GetDayScalePct()),
		site: proto.Equal(siteKept(a), siteKept(b)),
		gpus: fa.GetGpus() == fb.GetGpus() && fa.GetGpuMinW() == fb.GetGpuMinW() && fa.GetGpuMaxW() == fb.GetGpuMaxW(),
	}
}

// siteKept is the site a run keeps, never nil.
func siteKept(run *inventoryv1.Run) *inventoryv1.RunSite {
	if st := run.GetSite(); st != nil {
		return st
	}
	return &inventoryv1.RunSite{}
}

// notCompared is the note under "GPU energy" when the two replays are
// not like for like: the first of the three that differs. Empty when
// they are.
func (l likeness) notCompared() string {
	switch {
	case !l.day:
		return "Not compared: different days"
	case !l.site:
		return "Not compared: different site"
	case !l.gpus:
		return "Not compared: different GPUs"
	}
	return ""
}

// line is the line under the two lists. Like for like, it names the
// options the two were started with where they differ; otherwise what
// differs, in the order day, site, GPUs.
func (l likeness) line(a, b *inventoryv1.Run) string {
	if l.all() {
		options := optionSentences(a, b)
		if len(options) == 0 {
			return "Same day, same site, same options."
		}
		return "Same day, same site. " + strings.Join(options, " ")
	}
	var parts []string
	if !l.day {
		parts = append(parts, "Different days.")
	}
	if !l.site {
		parts = append(parts, siteDiffers(a, b))
	}
	if !l.gpus {
		fa, fb := a.GetFleet(), b.GetFleet()
		if fa.GetGpus() != fb.GetGpus() {
			parts = append(parts, fmt.Sprintf("Different GPUs: %d in A, %d in B.", fa.GetGpus(), fb.GetGpus()))
		} else {
			parts = append(parts, fmt.Sprintf("Different GPUs: %s to %s W in A, %s to %s W in B.",
				trim(fa.GetGpuMinW(), 0), trim(fa.GetGpuMaxW(), 0), trim(fb.GetGpuMinW(), 0), trim(fb.GetGpuMaxW(), 0)))
		}
	}
	return strings.Join(parts, " ")
}

// siteDiffers names the numbers of the site that differ between two
// runs, each as its page names it: "Different site: grid connection 5 kW
// in A, 8 kW in B."
func siteDiffers(a, b *inventoryv1.Run) string {
	sa, sb := siteKept(a), siteKept(b)
	pl := runPlace(a)
	if sa.GetKind() != sb.GetKind() || pl.Value != runPlace(b).Value {
		return "Different site."
	}
	kilowatts := func(w float64) string {
		if w <= 0 {
			return "none"
		}
		return kw(w)
	}
	var parts []string
	differs := func(name, inA, inB string) {
		if inA != inB {
			parts = append(parts, fmt.Sprintf("%s %s in A, %s in B", name, inA, inB))
		}
	}
	peak := "charger peak"
	if !pl.Shared() {
		_, others := pl.others()
		peak = "peak of " + others
	}
	differs(pl.limitNoun, kilowatts(sa.GetConnectionLimitW()), kilowatts(sb.GetConnectionLimitW()))
	differs(peak, kilowatts(sa.GetOtherLoadPeakW()), kilowatts(sb.GetOtherLoadPeakW()))
	differs("solar", kilowatts(sa.GetPvPeakW()), kilowatts(sb.GetPvPeakW()))
	differs("inverter", kilowatts(sa.GetRatedAcW()), kilowatts(sb.GetRatedAcW()))
	differs("battery", trim(sa.GetBatteryCapacityWh()/1000, 1)+" kWh", trim(sb.GetBatteryCapacityWh()/1000, 1)+" kWh")
	differs("reserve", trim(sa.GetBatteryReservePct(), 1)+"%", trim(sb.GetBatteryReservePct(), 1)+"%")
	if len(parts) == 0 {
		// A number that rounds to the same on the page.
		return "Different site."
	}
	if len(parts) > 2 {
		return "Different site: " + strings.Join(parts[:len(parts)-1], ", ") + ", and " + parts[len(parts)-1] + "."
	}
	return "Different site: " + strings.Join(parts, " and ") + "."
}

// optionSentences says how the options two replays were started with
// differ: a fixed cap, then reclaiming power from idle GPUs, then an
// external cap. Each
// names first the replay that had the option. Empty when the options
// are the same.
func optionSentences(a, b *inventoryv1.Run) []string {
	var out []string
	held := func(w float64) string { return "held every GPU at " + trim(w, 0) + " W." }
	wa, fa := fixedCap(a)
	wb, fb := fixedCap(b)
	switch {
	case fa && fb && wa != wb:
		out = append(out, fmt.Sprintf("%s %s %s %s", _replayA, held(wa), _replayB, held(wb)))
	case fa && !fb:
		out = append(out, fmt.Sprintf("%s %s %s followed the site.", _replayA, held(wa), _replayB))
	case fb && !fa:
		out = append(out, fmt.Sprintf("%s %s %s followed the site.", _replayB, held(wb), _replayA))
	}
	if ra, rb := reclaimed(a), reclaimed(b); ra != rb {
		with, without := _replayA, _replayB
		if rb {
			with, without = without, with
		}
		out = append(out, fmt.Sprintf("%s reclaimed power from idle GPUs. %s did not.", with, without))
	}
	ca, cb := a.GetOutsideBudget(), b.GetOutsideBudget()
	capOf := func(c *inventoryv1.RunBudget) string { return kw(float64(c.GetBudgetMw()) / 1000) }
	hoursOf := func(c *inventoryv1.RunBudget) string {
		return clock(int(c.GetFromSeconds())) + " to " + clock(int(c.GetToSeconds()))
	}
	switch {
	case ca != nil && cb == nil:
		out = append(out, fmt.Sprintf("%s had an external cap of %s. %s had none.", _replayA, capOf(ca), _replayB))
	case ca == nil && cb != nil:
		out = append(out, fmt.Sprintf("%s had an external cap of %s. %s had none.", _replayB, capOf(cb), _replayA))
	case ca != nil && ca.GetBudgetMw() != cb.GetBudgetMw():
		out = append(out, fmt.Sprintf("%s had an external cap of %s. %s had one of %s.", _replayA, capOf(ca), _replayB, capOf(cb)))
	case ca != nil && (ca.GetFromSeconds() != cb.GetFromSeconds() || ca.GetToSeconds() != cb.GetToSeconds()):
		// Caps of one size at different hours.
		out = append(out, fmt.Sprintf("%s had an external cap of %s from %s. %s had one from %s.",
			_replayA, capOf(ca), hoursOf(ca), _replayB, hoursOf(cb)))
	}
	return out
}

// compareOptions is the list of one side. An entry is sentences:
// "Busiest day, 8 Oct 2019. Started 21 Dec 15:04 UTC. Idle reclaimed." A
// replay's day is dated on its own day's clock; its start is written in
// UTC, which the page's script changes to the browser's own time.
func compareOptions(runs []*inventoryv1.Run, selectedID int64, clocks map[string]*time.Location) []compareOption {
	opts := make([]compareOption, 0, len(runs))
	for _, r := range runs {
		opt := compareOption{
			ID:       strconv.FormatInt(r.GetId(), 10),
			Label:    runName(r, clocks[r.GetTrace()]),
			Selected: r.GetId() == selectedID,
		}
		if t := r.GetStartedAt(); t != nil && t.IsValid() {
			at := t.AsTime().UTC()
			opt.Started, opt.StartedText = at.Format(time.RFC3339), at.Format("2 Jan 15:04")+" UTC"
			opt.Label += ". Started " + opt.StartedText
		}
		for _, tag := range optionTags(r) {
			opt.Label += ". " + tag
		}
		opt.Label += "."
		opts = append(opts, opt)
	}
	return opts
}

// optionTags are the options a replay was started with, as its list
// entry and its card name them.
func optionTags(r *inventoryv1.Run) []string {
	var tags []string
	if tag := fixedTag(r); tag != "" {
		// A held limit is one limit on every GPU: no idle tag.
		tags = append(tags, tag)
	} else if tag := idleTag(r); tag != "" {
		tags = append(tags, tag)
	}
	if b := r.GetOutsideBudget(); b != nil {
		tags = append(tags, "External cap "+kw(float64(b.GetBudgetMw())/1000))
	}
	return tags
}

func idleTag(r *inventoryv1.Run) string {
	for _, c := range r.GetSettingsDuring() {
		if c.GetKey() != _keyIdleRelease {
			continue
		}
		switch c.GetValue() {
		case _on:
			return "Idle reclaimed"
		case "off":
			return "Idle kept"
		}
	}
	return ""
}

func speedTag(speed float64) string {
	switch int(math.Round(speed)) {
	case _realTime:
		return "Real-time replay"
	case 288:
		return "5 min replay"
	case 144:
		return "10 min replay"
	case 72:
		return "20 min replay"
	default:
		return ""
	}
}

// buildCompareRun is one replay's card. Its last line is the one its
// Results page ends with, built by the same functions, without "Fixed
// caps are calculated, not run.": the page shows no calculated cap.
func buildCompareRun(side string, res *result, view *resultPage) *compareRun {
	cr := &compareRun{
		Side:      side,
		Title:     view.Day,
		Verdict:   view.Verdict,
		Headline:  view.Headline,
		Tags:      optionTags(res.run),
		Foot:      view.Foot,
		SourceURL: view.SourceURL,
		// The run's own, kept when it started.
		RunTag:  view.RunTag,
		RunLine: view.RunLine,
	}
	if !isGrid(res.run) {
		cr.Foot = solarFoot(res.sun.day, res.hasSun, res.run.GetSite().GetPvPeakW(), false)
	}
	if st := speedTag(res.run.GetSpeed()); st != "" {
		cr.Tags = append(cr.Tags, st)
	}
	if view.Grid != nil {
		cr.Legend = view.Grid.Legend
		cr.Plots = []comparePlot{{Plot: view.Grid.Plot}}
		return cr
	}
	// A solar site: the GPUs' power and the battery, each a graph of
	// one series named by its title.
	cr.Legend = view.Legend
	for _, c := range view.Charts {
		if c.Key != "gpu" && c.Key != "battery" {
			continue
		}
		p := c.Plot
		if c.Key == "gpu" {
			// The best fixed cap is calculated, not run: this page
			// shows the two replays only.
			p.Limits = nil
			p.Description, _, _ = strings.Cut(p.Description, " The best fixed cap")
		}
		cr.Plots = append(cr.Plots, comparePlot{Title: c.Name, Plot: p})
	}
	return cr
}

// compareFigures is the figures of the two replays. The note under "GPU
// energy" is worked out from the two values as the figure shows them,
// each rounded to a tenth of a kilowatt-hour, and says which got more
// only when the two replays are like for like.
func compareFigures(resA, resB *result, like likeness) []compareFigure {
	tenthsA, tenthsB := math.Round(resA.summary.GPUEnergyKWh*10), math.Round(resB.summary.GPUEnergyKWh*10)
	energy := compareFigure{
		Label: "GPU energy",
		Value: fmt.Sprintf("%.1f vs %.1f kWh", tenthsA/10, tenthsB/10),
		Note:  "The same in both",
	}
	switch more, less, ahead, behind := math.Max(tenthsA, tenthsB), math.Min(tenthsA, tenthsB), _replayA, _replayB; {
	case !like.all():
		energy.Note = like.notCompared()
	case more != less:
		// The one that got more, by how much, and as a share of the
		// other's.
		if tenthsB > tenthsA {
			ahead, behind = behind, ahead
		}
		energy.Note = fmt.Sprintf("%s: %.1f kWh more than %s", ahead, (more-less)/10, behind)
		if less > 0 {
			energy.Note += fmt.Sprintf(" (%.0f%%)", (more-less)/less*100)
		}
	}
	figs := []compareFigure{energy}

	if isGrid(resA.run) && isGrid(resB.run) {
		over := compareFigure{
			Label: "Overshoots",
			Value: fmt.Sprintf("%s vs %s", overshootsCount(resA.summary.Grid), overshootsCount(resB.summary.Grid)),
		}
		if overshot(resA.summary.Grid) || overshot(resB.summary.Grid) {
			over.Note = fmt.Sprintf("Longest %s vs %s", longestOvershoot(resA.summary.Grid), longestOvershoot(resB.summary.Grid))
		}
		figs = append(figs,
			compareFigure{
				Label: "Spare capacity used",
				Value: fmt.Sprintf("%s vs %s", gridShareText(resA.summary.Grid), gridShareText(resB.summary.Grid)),
			},
			over,
		)
	} else {
		figs = append(figs,
			compareFigure{
				Label: "Downtime",
				Value: fmt.Sprintf("%s vs %s", downHoursText(resA.summary.DarkHours), downHoursText(resB.summary.DarkHours)),
			},
			compareFigure{
				Label: "Lowest battery",
				Value: fmt.Sprintf("%.0f%% vs %.0f%%", resA.summary.LowestChargePct, resB.summary.LowestChargePct),
			},
		)
	}

	return append(figs, compareFigure{
		Label: "Idle GPU-hours",
		Value: fmt.Sprintf("%s vs %s", trim(resA.summary.IdleGPUHours, 1)+" h", trim(resB.summary.IdleGPUHours, 1)+" h"),
	})
}

func gridShareText(g *report.GridSummary) string {
	if g == nil {
		return "–"
	}
	if pct, ok := g.SharePct(); ok {
		return fmt.Sprintf("%.0f%%", pct)
	}
	return "–"
}

func overshot(g *report.GridSummary) bool { return g != nil && len(g.Spells) > 0 }

func overshootsCount(g *report.GridSummary) string {
	if g == nil || g.Readings-g.NoLimit == 0 {
		return "–"
	}
	return fmt.Sprintf("%d", len(g.Spells))
}

func longestOvershoot(g *report.GridSummary) string {
	if !overshot(g) {
		return "none"
	}
	return wallText(g.LongestWall())
}

func downHoursText(h float64) string {
	if h <= 0 {
		return "0 h"
	}
	return trim(h, 1) + " h"
}
