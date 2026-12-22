// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

// result is a finished run with the rows the inventory manager stored for
// it. It is worked out once and never changed.
type result struct {
	run *inventoryv1.Run
	// data is the rows of the replay itself, points its good readings
	// and summary its numbers: the ones wattplane-ctl report prints for
	// an export from the run's first reading to its last.
	data    *report.Run
	points  []report.Point
	summary report.Summary
	// sun is the run's trace. hasSun is false when the simulator no
	// longer has it.
	sun    sun
	hasSun bool
	// atLeastW is a power the scale of the run's graph reaches whatever
	// the run drew: the Compare page sets it on its own copy of each of
	// its two runs, so that both graphs are drawn on one scale. Zero
	// leaves the scale to the run.
	atLeastW float64
}

// ofReplay cuts the rows stored during a run down to the replay's own. A
// reading without a site time is of the scenario the simulator served
// just before the replay began or just after it ended, so it is dropped.
// The other rows are kept from the time the first of the remaining
// readings was read on, and with tail also only up to the time the last
// was read. Each kind of row is cut by the time the inventory manager
// lists it by: readings by read_at, decisions by decided_at, samples and
// node power by recorded_at. The run then holds exactly what an export
// from its first reading's read_at to its last's holds.
func ofReplay(data *report.Run, tail bool) {
	kept := data.Readings[:0]
	for _, r := range data.Readings {
		if !r.SiteTime.IsZero() || r.Error != "" {
			kept = append(kept, r)
		}
	}
	data.Readings = kept
	var first, last time.Time
	for _, r := range data.Readings {
		if r.Error != "" {
			continue
		}
		if first.IsZero() {
			first = r.ReadAt
		}
		last = r.ReadAt
	}
	if first.IsZero() {
		return
	}
	in := func(at time.Time) bool {
		return !at.Before(first) && (!tail || !at.After(last))
	}
	readings := data.Readings[:0]
	for _, r := range data.Readings {
		if in(r.ReadAt) {
			readings = append(readings, r)
		}
	}
	data.Readings = readings
	decisions := data.Decisions[:0]
	for _, d := range data.Decisions {
		if in(d.DecidedAt) {
			decisions = append(decisions, d)
		}
	}
	data.Decisions = decisions
	samples := data.Samples[:0]
	for _, sm := range data.Samples {
		if in(sm.RecordedAt) {
			samples = append(samples, sm)
		}
	}
	data.Samples = samples
	power := data.NodePower[:0]
	for _, p := range data.NodePower {
		if in(p.RecordedAt) {
			power = append(power, p)
		}
	}
	data.NodePower = power
	if tail {
		data.Meta.From, data.Meta.To = first, last
	}
}

// lastResult returns the last finished run with its rows, or nil when no
// run has finished. The rows are read once for each run.
func (s *Server) lastResult(ctx context.Context) (*result, error) {
	res, _, err := s.lastResults(ctx)
	return res, err
}

// lastResults is lastResult, and whether the open site has a finished
// run before that one: two to compare.
func (s *Server) lastResults(ctx context.Context) (*result, bool, error) {
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	resp, err := s.inv.ListRuns(cctx, &inventoryv1.ListRunsRequest{
		Outcomes: []inventoryv1.RunOutcome{inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED}, PageSize: 2,
		SiteId: s.openSiteID(ctx),
	})
	cancel()
	if err != nil {
		return nil, false, fmt.Errorf("list runs: %w", err)
	}
	if len(resp.GetRuns()) == 0 {
		return nil, false, nil
	}
	run, two := resp.GetRuns()[0], len(resp.GetRuns()) > 1

	s.resultMu.Lock()
	defer s.resultMu.Unlock()
	if comparedWithFixed(run) && (run.GetFullPower() == nil || run.GetBestFixed() == nil) {
		// The simulator did not answer when the run finished: ask again,
		// though not on every page.
		if now := s.cfg.Now(); now.Sub(s.comparedAt) >= _compareEvery {
			s.comparedAt = now
			compared, err := s.compare(ctx, run)
			if err != nil {
				s.cfg.Logger.Printf("console: run %d: the fixed limits: %v", run.GetId(), err)
			}
			run = compared
		}
	}
	if res := s.result; res != nil && res.run.GetId() == run.GetId() {
		if res.hasSun && res.run.GetFullPower() != nil == (run.GetFullPower() != nil) &&
			res.run.GetBestFixed() != nil == (run.GetBestFixed() != nil) {
			return res, two, nil
		}
		// The rows are the same; what has changed is beside them.
		next := *res
		next.run = run
		s.loadSun(ctx, &next)
		s.result = &next
		s.keep(&next)
		return &next, two, nil
	}

	res, err := s.resultOf(ctx, run)
	if err != nil {
		return nil, false, err
	}
	s.result = res
	return res, two, nil
}

// _keptResults is how many finished runs' rows the console keeps: the
// two of the Compare page and a few to change either of them to.
const _keptResults = 6

// resultOf returns a finished run with its rows. A finished run's rows
// do not change, so they are read once and kept for the last few runs
// asked for: the Compare page reads no run again when one of its two is
// changed.
func (s *Server) resultOf(ctx context.Context, run *inventoryv1.Run) (*result, error) {
	s.keptMu.Lock()
	res := s.kept[run.GetId()]
	s.keptMu.Unlock()
	switch {
	case res == nil:
		var err error
		if res, err = s.loadResult(ctx, run); err != nil {
			return nil, err
		}
	case res.hasSun && res.run.GetFullPower() != nil == (run.GetFullPower() != nil) &&
		res.run.GetBestFixed() != nil == (run.GetBestFixed() != nil):
		return res, nil
	default:
		// The rows are the same; what has changed is beside them.
		next := *res
		next.run = run
		s.loadSun(ctx, &next)
		res = &next
	}
	s.keep(res)
	return res, nil
}

// keep puts a run with its rows among the kept ones, and drops the one
// kept longest when there are too many.
func (s *Server) keep(res *result) {
	s.keptMu.Lock()
	defer s.keptMu.Unlock()
	id := res.run.GetId()
	if s.kept == nil {
		s.kept = map[int64]*result{}
	}
	if _, ok := s.kept[id]; !ok {
		s.keptIDs = append(s.keptIDs, id)
	}
	s.kept[id] = res
	for len(s.keptIDs) > _keptResults {
		delete(s.kept, s.keptIDs[0])
		s.keptIDs = s.keptIDs[1:]
	}
}

// loadResult reads a finished run's rows, timeline, summary and trace.
func (s *Server) loadResult(ctx context.Context, run *inventoryv1.Run) (*result, error) {
	fctx, cancel := context.WithTimeout(ctx, 6*s.cfg.Timeout)
	defer cancel()
	// The end is the inventory manager's clock at the call that ended the
	// run: a row stored in that same instant still belongs.
	data, err := report.Fetch(fctx, s.inv, run.GetStartedAt().AsTime(), run.GetEndedAt().AsTime().Add(time.Microsecond))
	if err != nil {
		return nil, fmt.Errorf("read the run's rows: %w", err)
	}
	data.Meta.Label = run.GetTitle()
	ofReplay(data, true)
	res := &result{run: run, data: data, points: report.Timeline(data), summary: report.Summarize(data)}
	s.loadSun(ctx, res)
	return res, nil
}

// _compareEvery is how often the Overview asks the simulator again for
// the fixed limits of a run that has none.
const _compareEvery = 30 * time.Second

// loadSun reads the run's trace from the simulator, if it still has it.
func (s *Server) loadSun(ctx context.Context, res *result) {
	if res.hasSun {
		return
	}
	if isGrid(res.run) {
		// A grid run has no trace: its clock is all the pages need.
		at := res.run.GetStartedAt().AsTime()
		if len(res.points) > 0 {
			at = res.points[0].SiteTime
		}
		res.sun, res.hasSun = s.gridSun(ctx, res.run.GetTrace(), at), true
		return
	}
	d, err := s.dayByFile(ctx, res.run.GetTrace())
	if err != nil {
		s.cfg.Logger.Printf("console: run %d: its trace %s: %v", res.run.GetId(), res.run.GetTrace(), err)
		// The clock of the readings is all that is left to show times
		// on.
		if len(res.points) > 0 {
			res.sun.day.Date = res.points[0].SiteTime
		}
		return
	}
	// The run's own days and scales, should the file have changed.
	d.Days, d.Scales = int(res.run.GetDays()), res.run.GetDayScalePct()
	fractions, err := s.fractions(ctx, d)
	if err != nil {
		s.cfg.Logger.Printf("console: run %d: its trace %s: %v", res.run.GetId(), res.run.GetTrace(), err)
		res.sun.day = d
		return
	}
	res.sun, res.hasSun = sun{day: d, fractions: fractions}, true
}

// resultPage is what the Overview shows of the last finished run.
type resultPage struct {
	// Headline and Line open the page.
	Headline, Line string
	// Verdict colours the band the headline sits on: "good", "bad", or
	// "plain" for a run with nothing to hold. Day names the run on it:
	// "Busiest day, 8 Oct 2019". FixedCap is the second tag of a
	// fixed-cap replay, "Fixed cap 200 W", empty for any other.
	Verdict, Day, FixedCap string
	// Figures are the four figures under the verdict. The fourth, "Firm
	// work", is left out when the GPUs are of one class only.
	Figures []figure
	// Grid is the chart and the overshoots of a run on a grid
	// connection, in place of the three charts and the three ways. Nil
	// for a run on a solar site.
	Grid *gridResult

	// ChartTitle is "Through the day" or "Through the three days",
	// WaysTitle "Same day, three ways".
	ChartTitle, WaysTitle string
	Charts                []resultChart
	Axis                  []axisLabel
	Spread                bool
	// Legend is the legend of the charts, for a run with an external
	// cap. Empty otherwise: each chart has one series and names its
	// dashed line at its end.
	Legend []legendItem
	// HasBest is false when there is no best fixed limit to draw.
	HasBest bool

	Ways []way
	// Foot is the last line of the page.
	Foot string
	// RunTag and RunLine are the line above it that says what the run
	// was replayed on: "Simulation" or "Real GPUs, recorded day", then
	// the fleet and the speed. RunTag is empty for a run that kept none.
	RunTag, RunLine string
	// SourceURL is the page of the dataset the run's trace was made
	// from, which the last line links to. Empty for a trace with none.
	SourceURL string

	// HadIdle is true when the run had idle GPUs. The fixed limits are
	// worked out for GPUs that work all the time, so the comparison with
	// them is then left out and NoCompare says why. The page shows the
	// sentence for a fixed-cap replay only, in the comparison's place.
	HadIdle   bool
	NoCompare string
	// Compared is false when there is no fixed-limit comparison to show:
	// the panel beside the chart is left out and the chart takes the full
	// width. The Energy card says why.
	Compared bool
	// Budget is the card "Budget from outside" and BudgetBands the hours
	// each budget was in force, on the charts. Nil and empty for a run
	// that had none.
	Budget      *budgetCard
	BudgetBands []budgetBand
	// Workloads is the card "Where the energy went": each workload's
	// energy, largest first. IdleGPUHours is the figure above the list
	// and IdleNote the line under it.
	Workloads    []workloadRow
	IdleGPUHours string
	IdleNote     string
}

// workloadRow is one workload of "Where the energy went".
type workloadRow struct {
	// Name is the pod as "namespace/name", or "No workload" for the GPUs
	// with none. Class is "Firm", "Flexible" or empty.
	Name, Class string
	Firm        bool
	// Energy is the energy its GPUs drew, such as "12.4 kWh", Share that
	// as a share of all GPU energy and Bar the same against the largest
	// workload's, in percent.
	Energy, Share string
	Bar           float64
	// Held and Idle are the GPU-hours it held a GPU and of those the
	// ones it did no work in, such as "71.8 h".
	Held, Idle string
}

// _noCompare is why a run with idle GPUs has no comparison with the fixed
// limits. The page leaves the comparison out; its Energy card says why in
// a line.
const _noCompare = "This run had idle GPUs, so it is not compared with fixed caps."

// _noCompareFixed is said in place of the comparison with the fixed caps
// on the Results page of a solar run that held a fixed cap.
const _noCompareFixed = "This run held a fixed cap itself. Use Compare to set it beside another replay."

// _idleShown is the idle GPU-hours from which a run counts as one with
// idle GPUs: the least the page's figure shows as more than none.
const _idleShown = 0.05

// workloadRows makes the rows of "Where the energy went".
func workloadRows(sum report.Summary) []workloadRow {
	var most float64
	for _, w := range sum.Workloads {
		most = math.Max(most, w.EnergyKWh)
	}
	var rows []workloadRow
	for _, w := range sum.Workloads {
		row := workloadRow{
			Name: w.Name(), Energy: kwh(w.EnergyKWh * 1000), Share: fmt.Sprintf("%.0f%%", w.SharePct),
			Held: trim(w.HeldHours, 1) + " h", Idle: trim(w.IdleHours, 1) + " h",
		}
		if w.Pod == "" {
			row.Name = "No workload"
		} else if w.Class == _classFirm {
			row.Class, row.Firm = "Firm", true
		} else {
			row.Class = "Flexible"
		}
		if most > 0 {
			row.Bar = round1(w.EnergyKWh / most * 100)
		}
		rows = append(rows, row)
	}
	return rows
}

// resultChart is one of the three charts: GPU power, Battery or Sun.
type resultChart struct {
	// Key names the chart to the script: gpu, battery or sun.
	Key, Name   string
	Description string
	YLabels     []axisLabel
	Line, Area  string
	// Flat is the height of the chart's dashed line, in the chart's 240
	// units: the best fixed limit, or the reserve. HasFlat is false with
	// none.
	Flat    float64
	HasFlat bool
	// Legend names the chart's line and its dashed line.
	Legend, FlatLegend string
	// Colour is the line's.
	Colour string
	// Top is the value at the top of the axis and Unit what follows a
	// value: the script places the pointer's dot with them.
	Top  float64
	Unit string
	// FlatValue is the dashed line's value as the pointer shows it.
	FlatValue string
	// Plot is the chart as the template "plot" draws it.
	Plot plot
}

// way is one row of "Same day, three ways": what set the GPUs' power,
// the energy they got and how long the site was down.
type way struct {
	Name, Energy, Down string
	// Bad marks downtime, Strong the run itself.
	Bad, Strong bool
}

// timeText writes a site time as the pages show it: "02:00", or with the
// day for a run of several, "Day 2, 10:15".
func (res *result) timeText(site time.Time) string {
	d := res.sun.day
	hhmm := site.In(d.Zone()).Format("15:04")
	if res.run.GetDays() > 1 {
		return fmt.Sprintf("Day %d, %s", d.DayOf(site), hhmm)
	}
	return hhmm
}

// atText writes a site time inside a sentence: "07:30", or "07:30 on day
// 3" for a run of several days.
func (res *result) atText(site time.Time) string {
	d := res.sun.day
	hhmm := site.In(d.Zone()).Format("15:04")
	if res.run.GetDays() > 1 {
		return fmt.Sprintf("%s on day %d", hhmm, d.DayOf(site))
	}
	return hhmm
}

// kwh writes watt-hours as the result shows energy: "86.0 kWh".
func kwh(wh float64) string { return fmt.Sprintf("%.1f kWh", wh/1000) }

// lowerFirst writes a title inside a sentence: "Sunny day" as "sunny
// day".
func lowerFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToLower(r)) + s[size:]
}

// daysWord is "day" for a run of one day and "three days" for one of
// three.
func daysWord(days int) string {
	if days <= 1 {
		return "day"
	}
	return word(days) + " days"
}

// newResultPage works the Overview out from a finished run.
func newResultPage(res *result) *resultPage {
	view := buildResultPage(res)
	view.RunTag, view.RunLine = runLineOf(res.run)
	return view
}

func buildResultPage(res *result) *resultPage {
	if isGrid(res.run) {
		return newEVResultPage(res)
	}
	run, sum := res.run, res.summary
	days := int(run.GetDays())
	view := &resultPage{
		Day:        runName(run, res.sun.day.Zone()),
		ChartTitle: "Through the " + daysWord(days),
		WaysTitle:  "Same " + daysWord(days) + ", three ways",
		Verdict:    "good",
	}
	if sum.DarkHours > 0 {
		view.Verdict = "bad"
	}
	full, best := run.GetFullPower(), run.GetBestFixed()
	view.IdleGPUHours = trim(sum.IdleGPUHours, 1) + " h"
	view.IdleNote = fmt.Sprintf("Idle below %s%% use.", trim(sum.IdleBelowPct, 1))
	if sum.IdleGPUHours >= _idleShown {
		// The fixed limits are worked out for GPUs that work all the
		// time: nothing of them is shown beside a run with idle GPUs.
		view.HadIdle, view.NoCompare = true, _noCompare
		full, best = nil, nil
		view.IdleNote = fmt.Sprintf("Idle below %s%% use. Idle GPUs drew %s.", trim(sum.IdleBelowPct, 1), kwh(sum.IdleEnergyKWh*1000))
	}
	if len(sum.Budgets) > 0 {
		// Nor beside a run that followed a budget from outside, which the
		// fixed limits know nothing of.
		view.NoCompare = _noCompareBudget
		full, best = nil, nil
		view.Budget = newBudgetCard(sum.Budgets, res.timeText)
	}
	heldW, fixed := fixedCap(run)
	if fixed {
		// A run that held a fixed cap is not set beside calculated ones.
		view.FixedCap, view.NoCompare = fixedTag(run), _noCompareFixed
		full, best = nil, nil
	}
	if view.HadIdle || reclaimed(run) {
		view.Workloads = workloadRows(sum)
	}
	view.Compared = view.NoCompare == ""
	hasFull, hasBest := full.GetFound(), best.GetFound()
	gpuWh := sum.GPUEnergyKWh * 1000

	// The verdict: a headline of two or three words and one sentence.
	lowest := ""
	if !sum.LowestChargeAt.IsZero() {
		lowest = fmt.Sprintf(" Lowest charge %.0f%% at %s.", sum.LowestChargePct, res.atText(sum.LowestChargeAt))
	}
	switch {
	case sum.DarkHours == 0 && days == 2:
		view.Headline = "No downtime"
		view.Line = "The site ran through both nights on its battery." + lowest
	case sum.DarkHours == 0 && days > 2:
		view.Headline = "No downtime"
		view.Line = fmt.Sprintf("The site ran through all %s nights on its battery.", word(days)) + lowest
	case sum.DarkHours == 0:
		view.Headline = "No downtime"
		view.Line = "The site ran through the night on its battery." + lowest
	default:
		view.Headline = "Down for " + trim(sum.DarkHours, 1) + " h"
		for _, p := range res.points {
			if p.Dark {
				view.Line = fmt.Sprintf("The battery reached its reserve at %s.", res.atText(p.SiteTime))
				break
			}
		}
	}

	// The four figures.
	energy := figure{Key: "energy", Label: "GPU energy", Value: kwh(gpuWh), Exact: fmt.Sprintf("%.2f", sum.GPUEnergyKWh)}
	switch {
	case fixed:
		energy.Note = fmt.Sprintf("Fixed cap, %s W per GPU", trim(heldW, 0))
	case hasBest && best.GetGpuEnergyWh() > 0:
		pct := (gpuWh/best.GetGpuEnergyWh() - 1) * 100
		energy.Note = fmt.Sprintf("%.0f%% more than the best fixed cap", pct)
		if math.Round(pct) < 0 {
			energy.Note = fmt.Sprintf("%.0f%% less than the best fixed cap", -pct)
		} else if math.Round(pct) == 0 {
			energy.Note = "As much as the best fixed cap"
		}
	case best != nil:
		energy.Note = "No fixed cap keeps this site up"
	case len(sum.Budgets) > 0:
		energy.Note = "Not compared: the run followed an external cap"
	case view.HadIdle:
		energy.Note = "Not compared: the run had idle GPUs"
	default:
		energy.Note = "The best fixed cap is not worked out yet"
	}
	dark := figure{Key: "dark", Label: "Downtime", Value: trim(sum.DarkHours, 1) + " h", Exact: fmt.Sprintf("%.2f", sum.DarkHours)}
	switch {
	case hasFull && full.GetDarkSeconds() > 0:
		dark.Note = fmt.Sprintf("At full power: %s h down", trim(full.GetDarkSeconds()/3600, 1))
	case hasFull:
		dark.Note = "At full power: no downtime"
	}
	reserve := run.GetSite().GetBatteryReservePct()
	charge := figure{Key: "charge", Label: "Lowest battery", Value: fmt.Sprintf("%.0f%%", sum.LowestChargePct), Exact: fmt.Sprintf("%.1f", sum.LowestChargePct)}
	if !sum.LowestChargeAt.IsZero() {
		charge.Note = fmt.Sprintf("At %s. Reserve %s%%", res.atText(sum.LowestChargeAt), trim(reserve, 1))
		charge.At = sum.LowestChargeAt.UTC().Format("2006-01-02 15:04")
	}
	view.Figures = []figure{energy, dark, charge}
	if firm, ok := firmFigure(res); ok {
		view.Figures = append(view.Figures, firm)
	}

	hours := float64(days) * 24
	var origin time.Time
	if len(res.points) > 0 {
		origin = res.points[0].SiteTime
	}
	at := func(t time.Time) float64 { return t.Sub(origin).Hours() / hours }

	// The small lines and the charts.
	gpuTop := math.Max(res.gpuTopKW(), math.Ceil(res.atLeastW/1000-1e-9))
	sunTop := math.Max(math.Ceil(run.GetSite().GetPvPeakW()/1000-1e-9), 1)
	gpuKW := func(p report.Point) float64 { return float64(p.GPUPowerMW()) / 1e6 }
	chargeOf := func(p report.Point) float64 { return p.Reading.MinSoCPct }

	gpu := resultChart{
		Key: "gpu", Name: "GPU power", Legend: "GPUs", Colour: _colourGPUs, Top: gpuTop, Unit: " kW",
		YLabels: yLabels(gpuTop, " kW"),
	}
	gpu.Line, gpu.Area = chartPath(res.points, at, gpuKW, gpuTop)
	gpu.Description = fmt.Sprintf("GPU power over the %s of the run: %s.", daysWord(days), rangeText(res.points, gpuKW, "kilowatts", 2))
	if hasBest {
		bestKW := best.GetLimitW() * float64(run.GetFleet().GetGpus()) / 1000
		view.HasBest = true
		gpu.HasFlat, gpu.Flat = true, round1(_chartH-bestKW/gpuTop*_chartH)
		gpu.FlatLegend, gpu.FlatValue = fmt.Sprintf("Best fixed cap, %s W per GPU", trim(best.GetLimitW(), 0)), trim(bestKW, 1)+" kW"
		gpu.Description += fmt.Sprintf(" The best fixed cap holds %s kilowatts throughout.", trim(bestKW, 2))
	}
	view.BudgetBands = budgetBands(sum.Budgets, at, run.GetFleet().GetBaseW(), gpuTop)
	if len(view.BudgetBands) > 0 {
		gpu.Description += " The hours of an external cap are shaded, with a dotted line at what it left for the GPUs."
	}
	battery := resultChart{
		Key: "battery", Name: "Battery", Legend: "Battery", Colour: _colourSun, Top: 100, Unit: "%",
		YLabels: []axisLabel{{Text: "100%", At: 0}, {Text: "50%", At: 50}, {Text: "0", At: 100}},
		HasFlat: true, Flat: round1(_chartH - reserve/100*_chartH), FlatLegend: "Reserve " + trim(reserve, 1) + "%", FlatValue: trim(reserve, 1) + "%",
	}
	battery.Line, battery.Area = chartPath(res.points, at, chargeOf, 100)
	battery.Description = fmt.Sprintf("The battery's charge over the %s of the run: %s. The reserve is %s percent.",
		daysWord(days), rangeText(res.points, chargeOf, "percent", 0), trim(reserve, 1))
	view.Charts = []resultChart{gpu, battery}

	d := res.sun.day
	end := origin.Add(time.Duration(hours * float64(time.Hour)))
	sunKW := func(t time.Time) float64 { return res.sun.At(t) * run.GetSite().GetPvPeakW() / 1000 }
	if res.hasSun {
		c := resultChart{
			Key: "sun", Name: "Solar", Legend: "Solar", Colour: _colourSun, Top: sunTop, Unit: " kW", YLabels: yLabels(sunTop, " kW"),
		}
		// The trace itself, a step every few chart units, not only where
		// a reading fell.
		var b strings.Builder
		highest := 0.0
		const steps = 500
		for i := 0; i <= steps; i++ {
			t := origin.Add(time.Duration(float64(i) / steps * hours * float64(time.Hour)))
			v := sunKW(t)
			highest = math.Max(highest, v)
			cmd := "L"
			if i == 0 {
				cmd = "M"
			}
			fmt.Fprintf(&b, "%s%s,%s", cmd, trim(float64(i)/steps*_chartW, 1), trim(_chartH-v/sunTop*_chartH, 1))
		}
		c.Line = b.String()
		c.Area = c.Line + fmt.Sprintf("L%s,%sL0,%sZ", trim(_chartW, 0), trim(_chartH, 0), trim(_chartH, 0))
		c.Description = fmt.Sprintf("The sun over the %s of the run, on the site's solar panels: up to %s kilowatts.", daysWord(days), trim(highest, 2))
		view.Charts = append(view.Charts, c)
	}

	// The axis.
	if len(res.points) > 0 {
		if days > 1 {
			view.Axis = []axisLabel{{Text: fmt.Sprintf("Day %d", d.DayOf(origin))}}
			for day := d.DayOf(origin) + 1; ; day++ {
				midnight := d.Date.AddDate(0, 0, day-1)
				if !midnight.Before(end) {
					break
				}
				view.Axis = append(view.Axis, axisLabel{Text: fmt.Sprintf("Day %d", day), At: round2(at(midnight) * 100)})
			}
		} else {
			view.Spread = true
			for i := 0; i <= 4; i++ {
				t := origin.Add(time.Duration(float64(i) * hours / 4 * float64(time.Hour)))
				view.Axis = append(view.Axis, axisLabel{Text: t.In(d.Zone()).Format("15:04")})
			}
		}
	}

	// The hours on battery: the readings at which the sun gave less than
	// the site drew.
	var bands []plotBand
	for i := 0; i < len(res.points); i++ {
		if r := res.points[i].Reading; r.PVMW >= r.LoadMW {
			continue
		}
		j := i
		for j+1 < len(res.points) && res.points[j+1].Reading.PVMW < res.points[j+1].Reading.LoadMW {
			j++
		}
		from, to := at(res.points[i].SiteTime), 1.0
		if j+1 < len(res.points) {
			to = at(res.points[j+1].SiteTime)
		}
		name := ""
		if len(bands) == 0 {
			name = "On battery"
		}
		bands = append(bands, plotBand{band: band{Left: round2(from * 100), Width: round2((math.Min(to, 1) - from) * 100)}, Name: name})
		i = j
	}
	for _, b := range view.BudgetBands {
		bands = append(bands, plotBand{band: b.band, Cap: true})
	}

	// What the pointer shows: the readings, thinned to what a chart of
	// this width can tell apart, with every series at each.
	every := max(len(res.points)/_hoverPoints, 1)
	rows := []readoutRow{{Name: "GPUs", Colour: _colourGPUs}, {Name: "Battery", Colour: _colourSun}}
	if res.hasSun {
		rows = append(rows, readoutRow{Name: "Solar", Colour: _colourSun})
	}
	for n := range view.Charts {
		c := &view.Charts[n]
		out := readout{Rows: rows}
		for i, p := range res.points {
			if i%every != 0 && i != len(res.points)-1 {
				continue
			}
			h := readoutPoint{
				X: math.Round(math.Min(at(p.SiteTime), 1)*1e4) / 1e4, T: res.timeText(p.SiteTime),
				V: []string{kw(gpuKW(p) * 1000), fmt.Sprintf("%.0f%%", chargeOf(p))}, Y: []*float64{nil, nil},
			}
			if res.hasSun {
				h.V, h.Y = append(h.V, kw(sunKW(p.SiteTime)*1000)), append(h.Y, nil)
			}
			switch c.Key {
			case "gpu":
				h.Y[0] = fromTop(gpuKW(p), c.Top)
			case "battery":
				h.Y[1] = fromTop(chargeOf(p), c.Top)
			case "sun":
				h.Y[2] = fromTop(sunKW(p.SiteTime), c.Top)
			}
			out.Points = append(out.Points, h)
		}
		c.Plot = plot{
			Description: c.Description, Height: 280, YLabels: c.YLabels, Axis: view.Axis, Spread: view.Spread,
			Bands: bands, Series: []plotSeries{{Colour: c.Colour, Line: c.Line, Area: c.Area}}, Readout: out.String(),
		}
		if c.HasFlat {
			c.Plot.Limits = []plotLimit{{Y: c.Flat, At: round1(c.Flat / _chartH * 100), Label: c.FlatLegend}}
		}
		if c.Key == "gpu" {
			c.Plot.Caps = view.BudgetBands
		}
	}
	if len(view.BudgetBands) > 0 {
		view.Legend = []legendItem{{Name: "External cap", Kind: "cap"}, {Name: "Left for the GPUs", Colour: "#0B7A4B", Kind: "dotted"}}
	}

	// The same days, three ways.
	down := func(darkHours float64) (string, bool) { return trim(darkHours, 1) + " h", darkHours > 0 }
	if view.NoCompare == "" {
		w := way{Name: "WattPlane", Energy: kwh(gpuWh), Strong: true}
		w.Down, w.Bad = down(sum.DarkHours)
		view.Ways = append(view.Ways, w)
	}
	switch {
	case hasBest:
		w := way{Name: fmt.Sprintf("Best fixed cap, %s W per GPU", trim(best.GetLimitW(), 0)), Energy: kwh(best.GetGpuEnergyWh())}
		w.Down, w.Bad = down(best.GetDarkSeconds() / 3600)
		view.Ways = append(view.Ways, w)
	case best != nil:
		view.Ways = append(view.Ways, way{Name: "Best fixed cap: none keeps the site up", Energy: "–", Down: "–"})
	}
	if hasFull {
		w := way{Name: "Full power", Energy: kwh(full.GetGpuEnergyWh())}
		w.Down, w.Bad = down(full.GetDarkSeconds() / 3600)
		view.Ways = append(view.Ways, w)
	}

	if len(view.Ways) == 1 {
		// Nothing to set the run beside yet.
		view.Ways = nil
	}

	view.Foot = solarFoot(d, res.hasSun, run.GetSite().GetPvPeakW(), full != nil || best != nil)
	if res.hasSun {
		view.SourceURL = d.SourceURL
	}
	return view
}

// gpuTopKW is the top of the scale of a solar run's GPU power chart, in
// whole kilowatts: what the GPUs take at full power, or the most they
// drew if that was more.
func (res *result) gpuTopKW() float64 {
	fl := res.run.GetFleet()
	top := math.Max(math.Ceil(fl.GetGpuMaxW()*float64(fl.GetGpus())/1000-1e-9), 1)
	for _, p := range res.points {
		top = math.Max(top, math.Ceil(float64(p.GPUPowerMW())/1e6-1e-9))
	}
	return top
}

// graphTopW is the power the run's graph has to reach on its own, in
// watts: the Compare page draws two runs on the larger of their two.
func (res *result) graphTopW() float64 {
	if isGrid(res.run) {
		return evRunOf(res).highestW(0)
	}
	return res.gpuTopKW() * 1000
}

// solarFoot is the last line of a solar run's Results page: the solar
// data's caption and its real size, and that the fixed caps are
// calculated.
func solarFoot(d day, hasSun bool, shownW float64, compared bool) string {
	var parts []string
	if hasSun {
		switch {
		case d.saved():
			parts = append(parts, "Solar data: uploaded.")
		default:
			// One sentence, as the charger data's line is.
			var bits []string
			for _, bit := range strings.Split(strings.TrimSuffix(d.caption(), "."), ". ") {
				if bit != d.Licence {
					bit = lowerFirst(bit)
				}
				bits = append(bits, bit)
			}
			parts = append(parts, "Solar data: "+strings.Join(bits, ", ")+".")
		}
		if d.PeakW > 0 && shownW > 0 && !d.saved() {
			parts = append(parts, fmt.Sprintf("Recorded peak %s, shown at %s.", power(d.PeakW), power(shownW)))
		}
	}
	if compared {
		parts = append(parts, "Fixed caps are calculated, not run.")
	}
	return strings.Join(parts, " ")
}

// firmFigure is the figure "Firm work": each class's energy as a share
// of what its GPUs take at full power for the whole run. It is left out
// when the GPUs are of one class only.
func firmFigure(res *result) (figure, bool) {
	run, sum := res.run, res.summary
	firmWh := sum.EnergyByClassKWh[_classFirm] * 1000
	flexWh := (sum.EnergyByClassKWh[_classFlexible] + sum.EnergyByClassKWh[report.ClassUnspecified]) * 1000
	firmGPUs, flexGPUs := res.classes()
	most := run.GetFleet().GetGpuMaxW() * sum.SiteHours
	if firmGPUs == 0 || flexGPUs == 0 || most <= 0 {
		return figure{}, false
	}
	return figure{
		Key: "firm", Label: "Firm work", Exact: fmt.Sprintf("%.2f", sum.EnergyByClassKWh[_classFirm]),
		Value: fmt.Sprintf("%.0f%%", math.Min(firmWh/(most*float64(firmGPUs)), 1)*100),
		Note:  fmt.Sprintf("Flexible work %.0f%%", math.Min(flexWh/(most*float64(flexGPUs)), 1)*100),
	}, true
}

// _hoverPoints is about how many readings the pointer can show.
const _hoverPoints = 400

// classes counts the GPUs with firm work and the others, at the run's
// last reading that has samples.
func (res *result) classes() (firm, flexible int) {
	for i := len(res.points) - 1; i >= 0; i-- {
		if len(res.points[i].GPUs) == 0 {
			continue
		}
		for _, sm := range res.points[i].GPUs {
			if sm.Class == _classFirm {
				firm++
			} else {
				flexible++
			}
		}
		break
	}
	return firm, flexible
}

// gpuKey names a GPU of a server across the run's samples and the fleet.
func gpuKey(server, uuid string) string { return server + "\x00" + uuid }

// lowestLimits is each GPU's lowest enforced limit of the run, in
// milliwatts, by gpuKey.
func (res *result) lowestLimits() map[string]int64 {
	out := map[string]int64{}
	for _, sm := range res.data.Samples {
		if sm.EnforcedLimitMW <= 0 {
			continue
		}
		key := gpuKey(sm.Node, sm.GPU)
		if have, ok := out[key]; !ok || sm.EnforcedLimitMW < have {
			out[key] = sm.EnforcedLimitMW
		}
	}
	return out
}

// chartPath draws a chart's line through every reading, and the area
// under it.
func chartPath(points []report.Point, at func(time.Time) float64, value func(report.Point) float64, top float64) (line, area string) {
	if len(points) < 2 {
		return "", ""
	}
	var b strings.Builder
	var x, first float64
	for i, p := range points {
		x = math.Min(at(p.SiteTime), 1) * _chartW
		y := _chartH - math.Min(value(p)/top, 1)*_chartH
		cmd := "L"
		if i == 0 {
			cmd, first = "M", x
		}
		fmt.Fprintf(&b, "%s%s,%s", cmd, trim(x, 1), trim(y, 1))
	}
	line = b.String()
	return line, fmt.Sprintf("%sL%s,%sL%s,%sZ", line, trim(x, 1), trim(_chartH, 0), trim(first, 1), trim(_chartH, 0))
}

// yLabels names an axis from top down to zero in at most four steps.
func yLabels(top float64, unit string) []axisLabel {
	step := math.Max(math.Ceil(top/4), 1)
	var out []axisLabel
	for v := top; v > 0; v -= step {
		out = append(out, axisLabel{Text: trim(v, 0) + unit, At: round1((1 - v/top) * 100)})
	}
	return append(out, axisLabel{Text: "0", At: 100})
}

// rangeText says between what values a line runs: "between 0.8 and 2.8
// kilowatts".
func rangeText(points []report.Point, value func(report.Point) float64, unit string, decimals int) string {
	if len(points) == 0 {
		return "no reading"
	}
	lo, hi := value(points[0]), value(points[0])
	for _, p := range points {
		lo, hi = math.Min(lo, value(p)), math.Max(hi, value(p))
	}
	return fmt.Sprintf("between %s and %s %s", trim(lo, decimals), trim(hi, decimals), unit)
}
