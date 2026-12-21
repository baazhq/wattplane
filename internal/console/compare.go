package console

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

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
	Figures  []compareFigure
	RunA     *compareRun
	RunB     *compareRun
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

// compareFigure is one figure of both replays: Run A's value, then Run
// B's. Note is left out when empty.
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
		s.render(w, http.StatusOK, s.pages["compare"], "layout", p)
		return
	}

	runs := resp.GetRuns()
	if len(runs) < 2 {
		p.Compare = &comparePage{Empty: true}
		s.render(w, http.StatusOK, s.pages["compare"], "layout", p)
		return
	}

	// A side that names no replay of the list takes the latest one the
	// other side does not have.
	runA, runB := pickRun(runs, r.URL.Query().Get("a")), pickRun(runs, r.URL.Query().Get("b"))
	if runA == nil {
		runA = firstOther(runs, runB)
	}
	if runB == nil {
		runB = firstOther(runs, runA)
	}
	clocks := s.clocks(r.Context())
	p.Compare = &comparePage{
		OptionsA: compareOptions(runs, runA.GetId(), clocks),
		OptionsB: compareOptions(runs, runB.GetId(), clocks),
	}
	if runA.GetId() == runB.GetId() {
		p.Compare.Same = true
		s.render(w, http.StatusOK, s.pages["compare"], "layout", p)
		return
	}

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
	for _, failed := range []struct {
		run *inventoryv1.Run
		err error
	}{{runA, errA}, {runB, errB}} {
		if failed.err == nil {
			continue
		}
		s.cfg.Logger.Printf("console: compare run %d: %v", failed.run.GetId(), failed.err)
		p.Compare = nil
		p.Problem = "Could not load the replays' readings. Reload the page to try again."
		s.render(w, http.StatusOK, s.pages["compare"], "layout", p)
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
	p.Compare.Figures = compareFigures(resA, resB)
	p.Compare.RunA = buildCompareRun("Run A", resA, newResultPage(resA, s.cfg.SimulatedGPUs))
	p.Compare.RunB = buildCompareRun("Run B", resB, newResultPage(resB, s.cfg.SimulatedGPUs))
	s.render(w, http.StatusOK, s.pages["compare"], "layout", p)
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

// firstOther is the first run of a list that is not the given one.
func firstOther(runs []*inventoryv1.Run, not *inventoryv1.Run) *inventoryv1.Run {
	for _, r := range runs {
		if not == nil || r.GetId() != not.GetId() {
			return r
		}
	}
	return runs[0]
}

// compareOptions is the list of one side. A replay's day is dated on
// its own day's clock; its start is written in UTC, which the page's
// script changes to the browser's own time.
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
			opt.Label += " · " + opt.StartedText
		}
		for _, tag := range optionTags(r) {
			opt.Label += " · " + tag
		}
		opts = append(opts, opt)
	}
	return opts
}

// optionTags are the options a replay was started with, as its list
// entry and its card name them.
func optionTags(r *inventoryv1.Run) []string {
	var tags []string
	if tag := idleTag(r); tag != "" {
		tags = append(tags, tag)
	}
	if b := r.GetOutsideBudget(); b != nil && b.GetBudgetMw() > 0 {
		tags = append(tags, "Cap "+kw(float64(b.GetBudgetMw())/1000))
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

func buildCompareRun(side string, res *result, view *resultPage) *compareRun {
	cr := &compareRun{
		Side:     side,
		Title:    view.Day,
		Verdict:  view.Verdict,
		Headline: view.Headline,
		Tags:     optionTags(res.run),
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
		if c.Key == "gpu" || c.Key == "battery" {
			cr.Plots = append(cr.Plots, comparePlot{Title: c.Name, Plot: c.Plot})
		}
	}
	return cr
}

func compareFigures(resA, resB *result) []compareFigure {
	eA, eB := resA.summary.GPUEnergyKWh, resB.summary.GPUEnergyKWh
	energy := compareFigure{
		Label: "GPU energy",
		Value: fmt.Sprintf("%.1f vs %.1f kWh", eA, eB),
		Note:  "The same in both",
	}
	// The one that got more, by how much, and as a share of the other's.
	if more, less, ahead, behind := math.Max(eA, eB), math.Min(eA, eB), "Run A", "Run B"; more-less >= 0.05 {
		if eB > eA {
			ahead, behind = behind, ahead
		}
		energy.Note = fmt.Sprintf("%s: %.1f kWh more than %s", ahead, more-less, behind)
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
