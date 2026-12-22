// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

// series is one line of a chart.
type series struct {
	// Key names the series' color in the page's style sheet, and its
	// value in a chart's points.
	Key   string
	Label string
}

// The lines a chart can have. Each keeps its color in every chart.
var (
	_firm     = series{"firm", "GPU power, firm"}
	_flexible = series{"flexible", "GPU power, flexible"}
	_budget   = series{"budget", "Budget"}
	_pv       = series{"pv", "PV"}
	_noClass  = series{"noclass", "GPU power, no class"}
	_charge   = series{"charge", "Charge"}
	_other    = series{"other", "Other load"}
	_limit    = series{"limit", "Connection limit"}
)

// chartPoint is one good reading as the charts show it. Powers are in
// watts.
type chartPoint struct {
	// T is the site time, in milliseconds since 1970.
	T int64 `json:"t"`
	// Clock is T as the site's clock shows it.
	Clock    string   `json:"clock"`
	PV       float64  `json:"pv"`
	Budget   *float64 `json:"budget"`
	Charge   float64  `json:"charge"`
	Firm     float64  `json:"firm"`
	Flexible float64  `json:"flexible"`
	NoClass  float64  `json:"noclass"`
	Dark     bool     `json:"dark"`
	// Other and Limit are the other load and the connection limit of a
	// reading of a meter: nil on any other reading, and Limit where none
	// was stored.
	Other *float64 `json:"other"`
	Limit *float64 `json:"limit"`
}

func (p *chartPoint) value(key string) (float64, bool) {
	switch key {
	case _firm.Key:
		return p.Firm, true
	case _flexible.Key:
		return p.Flexible, true
	case _noClass.Key:
		return p.NoClass, true
	case _pv.Key:
		return p.PV, true
	case _charge.Key:
		return p.Charge, true
	case _budget.Key:
		if p.Budget == nil {
			return 0, false
		}
		return *p.Budget, true
	case _other.Key:
		if p.Other == nil {
			return 0, false
		}
		return *p.Other, true
	case _limit.Key:
		if p.Limit == nil {
			return 0, false
		}
		return *p.Limit, true
	}
	return 0, false
}

// chartPoints returns the run's good readings with what the GPUs drew at
// each, by class. A dark site delivers nothing to the GPUs.
func chartPoints(run *Run, zone *time.Location) []chartPoint {
	tl := Timeline(run)
	points := make([]chartPoint, len(tl))
	for i, p := range tl {
		cp := chartPoint{
			T: p.SiteTime.UnixMilli(), Clock: p.SiteTime.In(zone).Format("15:04"),
			PV: float64(p.Reading.PVMW) / 1000, Charge: p.Reading.MinSoCPct, Dark: p.Dark,
		}
		if p.Reading.BudgetMW != nil {
			w := float64(*p.Reading.BudgetMW) / 1000
			cp.Budget = &w
		}
		if p.Reading.OtherLoadMW != nil {
			w := float64(*p.Reading.OtherLoadMW) / 1000
			cp.Other = &w
		}
		if p.Reading.ConnectionLimitMW != nil {
			w := float64(*p.Reading.ConnectionLimitMW) / 1000
			cp.Limit = &w
		}
		if !p.Dark {
			for _, sm := range p.GPUs {
				w := float64(sm.PowerDrawMW) / 1000
				switch sm.Class {
				case "firm":
					cp.Firm += w
				case "flexible":
					cp.Flexible += w
				default:
					cp.NoClass += w
				}
			}
		}
		points[i] = cp
	}
	return points
}

// has reports whether any point has a value of the series that is not zero.
func has(points []chartPoint, s series) bool {
	for i := range points {
		if v, ok := points[i].value(s.Key); ok && v != 0 {
			return true
		}
	}
	return false
}

// chart is one drawn chart: an SVG and the data behind it.
type chart struct {
	Title  string
	Unit   string
	Series []series
	// HasDark is true if the chart marks dark periods.
	HasDark bool
	SVG     template.HTML
	// Data is the chart's points and series as JSON, for the hover layer.
	Data template.JS
}

// The size of a chart, in the SVG's own units.
const (
	_chartW      = 960.0
	_plotLeft    = 64.0
	_plotRight   = 16.0
	_plotTop     = 12.0
	_plotBottom  = 28.0
	_powerChartH = 300.0
	_smallChartH = 180.0
)

// niceMax returns a round number at or above v, and a step that divides it
// into three to five parts.
func niceMax(v float64) (top, step float64) {
	if v <= 0 {
		return 1, 0.25
	}
	mag := math.Pow(10, math.Floor(math.Log10(v)))
	for _, m := range []struct{ top, step float64 }{
		{1, 0.2}, {2, 0.5}, {2.5, 0.5}, {3, 1}, {4, 1}, {5, 1}, {6, 2}, {8, 2}, {10, 2},
	} {
		if m.top*mag >= v {
			return m.top * mag, m.step * mag
		}
	}
	return 10 * mag, 2 * mag
}

func number(v float64) string {
	s := fmt.Sprintf("%.0f", v)
	if len(s) > 3 && v >= 0 {
		// A thin gap between thousands.
		return s[:len(s)-3] + "," + s[len(s)-3:]
	}
	return s
}

// draw makes a line chart of the series over the points. top is the
// highest value of the y axis, or zero to fit the data.
func draw(title, unit string, points []chartPoint, lines []series, height, top float64, zone *time.Location) chart {
	c := chart{Title: title, Unit: unit, Series: lines}
	if len(points) == 0 {
		return c
	}
	if top == 0 {
		for i := range points {
			for _, s := range lines {
				if v, ok := points[i].value(s.Key); ok && v > top {
					top = v
				}
			}
		}
	}
	top, step := niceMax(top)
	t0, t1 := points[0].T, points[len(points)-1].T
	if t1 == t0 {
		t1 = t0 + 1
	}
	plotW, plotH := _chartW-_plotLeft-_plotRight, height-_plotTop-_plotBottom
	x := func(t int64) float64 { return _plotLeft + float64(t-t0)/float64(t1-t0)*plotW }
	y := func(v float64) float64 { return _plotTop + plotH - v/top*plotH }

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="plot" viewBox="0 0 %.0f %.0f" role="img" aria-label="%s" tabindex="0">`,
		_chartW, height, template.HTMLEscapeString(title))

	// Dark periods, behind everything: each dark reading until the next.
	for i := 0; i < len(points); i++ {
		if !points[i].Dark {
			continue
		}
		j := i
		for j+1 < len(points) && points[j+1].Dark {
			j++
		}
		end := points[j].T
		if j+1 < len(points) {
			end = points[j+1].T
		}
		c.HasDark = true
		fmt.Fprintf(&b, `<rect class="dark" x="%.1f" y="%.1f" width="%.1f" height="%.1f"/>`,
			x(points[i].T), _plotTop, math.Max(x(end)-x(points[i].T), 1), plotH)
		i = j
	}

	// Grid and the y axis.
	for v := 0.0; v <= top+step/2; v += step {
		fmt.Fprintf(&b, `<line class="grid" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, _plotLeft, _chartW-_plotRight, y(v), y(v))
		fmt.Fprintf(&b, `<text class="tick" x="%.1f" y="%.1f" text-anchor="end">%s</text>`, _plotLeft-8, y(v)+4, number(v))
	}
	// The x axis: the site's clock, every two hours on the hour.
	first := time.UnixMilli(t0).In(zone).Truncate(time.Hour)
	for at := first; at.UnixMilli() <= t1; at = at.Add(time.Hour) {
		if at.UnixMilli() < t0 || at.Hour()%2 != 0 {
			continue
		}
		fmt.Fprintf(&b, `<text class="tick" x="%.1f" y="%.1f" text-anchor="middle">%s</text>`,
			x(at.UnixMilli()), height-8, at.Format("15:04"))
	}

	for _, s := range lines {
		var d strings.Builder
		pen := "M"
		for i := range points {
			v, ok := points[i].value(s.Key)
			if !ok {
				pen = "M"
				continue
			}
			fmt.Fprintf(&d, "%s%.1f %.1f", pen, x(points[i].T), y(math.Min(v, top)))
			pen = "L"
		}
		fmt.Fprintf(&b, `<path class="line s-%s" d="%s"/>`, s.Key, d.String())
	}
	fmt.Fprintf(&b, `<line class="cross" y1="%.1f" y2="%.1f" visibility="hidden"/>`, _plotTop, _plotTop+plotH)
	b.WriteString(`</svg>`)
	c.SVG = template.HTML(b.String()) //nolint:gosec // built above from numbers and an escaped title

	data, _ := json.Marshal(map[string]any{
		"points": points, "series": lines, "unit": unit,
		"x0": _plotLeft, "x1": _chartW - _plotRight, "t0": t0, "t1": t1,
	})
	c.Data = template.JS(data) //nolint:gosec // JSON of this program's own numbers and labels
	return c
}

// runView is one run on the page.
type runView struct {
	Summary Summary
	Zone    string
	Start   string
	End     string
	Classes []classEnergy
	// Budgets is the run's budgets from outside, ready to show.
	Budgets []budgetRow
	Lowest  string
	// Dark is the run's dark time. Empty, as Lowest is, for a run on a
	// grid connection, which has neither.
	Dark string
	// Grid is the run's numbers about its connection limit: nil for a
	// run that is not on a grid connection.
	Grid   *gridView
	Charts []chart
	Points []chartPoint
	Sim    string
}

// budgetRow is one budget from outside as the page shows it.
type budgetRow struct {
	Name, Received, Ended, Watts, Met, Over string
	FirmKWh, FlexibleKWh                    float64
	FirmShare, FlexibleShare                string
}

// gridView is a run's GridSummary as the page shows it.
type gridView struct {
	Limit, Over, Spare, Compute, Other, Share string
	NoLimit                                   int
	Spells                                    []spellRow
}

// spellRow is one spell over the connection limit.
type spellRow struct{ Start, End, Lasted, Readings, Peak string }

func newGridView(g *GridSummary, zone *time.Location) *gridView {
	v := &gridView{
		Limit: "none stored", Over: fmt.Sprintf("%d of %d", g.Over, g.Readings-g.NoLimit),
		Spare: fmt.Sprintf("%.2f", g.SpareKWh), Compute: fmt.Sprintf("%.2f", g.ComputeKWh),
		Other: fmt.Sprintf("%.2f", g.OtherKWh), Share: shareText(g.SharePct()), NoLimit: g.NoLimit,
	}
	if g.ConnectionLimitMW > 0 {
		v.Limit = number(float64(g.ConnectionLimitMW)/1000) + " W"
	}
	for _, o := range g.Spells {
		v.Spells = append(v.Spells, spellRow{
			Start: o.Start.In(zone).Format("2006-01-02 15:04"), End: o.End.In(zone).Format("2006-01-02 15:04"),
			Lasted: spellText(o.Duration()), Readings: strconv.Itoa(o.Readings), Peak: number(float64(o.PeakOverMW) / 1000),
		})
	}
	return v
}

// spellText writes how long a spell over the limit lasted, in site
// minutes.
func spellText(d time.Duration) string {
	return strconv.FormatFloat(d.Minutes(), 'f', 1, 64) + " min"
}

type classEnergy struct {
	Class string
	KWh   float64
}

// WriteHTML writes one HTML page about the runs: the numbers of each, the
// charts of the first over the site's time of day, and the GPU power and
// dark periods of each other one. The page loads nothing from the network.
func WriteHTML(w io.Writer, runs []*Run) error {
	views := make([]runView, len(runs))
	// One power scale for every run, so the charts compare by eye.
	var top float64
	// solar and grid say whether any run has readings of inverters, and
	// of a meter.
	var solar, grid bool
	all := make([][]chartPoint, len(runs))
	for i, run := range runs {
		all[i] = chartPoints(run, run.Meta.Zone())
		for j := range all[i] {
			p := &all[i][j]
			top = math.Max(top, math.Max(p.PV, math.Max(p.Firm, math.Max(p.Flexible, p.NoClass))))
			if i == 0 && p.Budget != nil {
				top = math.Max(top, *p.Budget)
			}
			if p.Limit != nil {
				top = math.Max(top, *p.Limit)
			}
			if p.Other != nil {
				top = math.Max(top, *p.Other)
			}
		}
	}
	for i, run := range runs {
		zone, points := run.Meta.Zone(), all[i]
		s := Summarize(run)
		v := runView{Summary: s, Zone: zone.String(), Points: points, Sim: string(run.Meta.Sim)}
		if zone != time.UTC {
			v.Zone = "UTC" + time.Unix(0, 0).In(zone).Format("-07:00")
		}
		if s.Readings > 0 {
			v.Start, v.End = s.SiteStart.In(zone).Format("2006-01-02 15:04"), s.SiteEnd.In(zone).Format("2006-01-02 15:04")
			if s.Grid == nil || s.Grid.Readings < s.Readings {
				v.Dark = fmt.Sprintf("%.2f", s.DarkHours)
				v.Lowest = fmt.Sprintf("%.1f%% at %s", s.LowestChargePct, s.LowestChargeAt.In(zone).Format("15:04"))
				solar = true
			}
		}
		if s.Grid != nil {
			v.Grid = newGridView(s.Grid, zone)
			grid = true
		}
		for _, class := range classes(s) {
			v.Classes = append(v.Classes, classEnergy{class, s.EnergyByClassKWh[class]})
		}
		for _, b := range s.Budgets {
			v.Budgets = append(v.Budgets, budgetRow{
				Name: b.Name(), Received: b.ReceivedSite.In(zone).Format("2006-01-02 15:04"), Ended: b.EndedText(zone, "2006-01-02 15:04"),
				Watts: number(float64(b.BudgetMW) / 1000), Met: b.MetText(), Over: fmt.Sprintf("%d of %d", b.Over, b.Readings),
				FirmKWh: b.FirmKWh, FlexibleKWh: b.FlexibleKWh,
				FirmShare: shareText(b.FirmSharePct()), FlexibleShare: shareText(b.FlexibleSharePct()),
			})
		}

		var gpu []series
		for _, g := range []series{_firm, _flexible, _noClass} {
			if has(points, g) {
				gpu = append(gpu, g)
			}
		}
		switch {
		case len(points) == 0:
		case v.Grid != nil && v.Dark == "":
			// A grid connection has no sun and no battery to draw.
			lines := gpu
			for _, l := range []series{_other, _budget, _limit} {
				if has(points, l) {
					lines = append(lines, l)
				}
			}
			v.Charts = append(v.Charts, draw("Power on the connection over the site's day, in watts", "W", points, lines, _powerChartH, top, zone))
		default:
			if i == 0 {
				lines := gpu
				if has(points, _budget) {
					lines = append(lines, _budget)
				}
				lines = append(lines, _pv)
				v.Charts = append(v.Charts,
					draw("Power over the site's day, in watts", "W", points, lines, _powerChartH, top, zone),
					draw("Battery charge, in percent", "%", points, []series{_charge}, _smallChartH, 100, zone))
			} else {
				v.Charts = append(v.Charts, draw("GPU power over the site's day, in watts", "W", points, gpu, _smallChartH, top, zone))
			}
		}
		views[i] = v
	}
	return _page.Execute(w, map[string]any{"Runs": views, "Solar": solar, "Grid": grid})
}

var _page = template.Must(template.New("report").Funcs(template.FuncMap{
	"f2": func(v float64) string { return fmt.Sprintf("%.2f", v) },
	"f0": func(v float64) string { return number(v) },
	"f1": func(v float64) string { return fmt.Sprintf("%.1f", v) },
	// g writes a number with only the decimals it has.
	"g": func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) },
	"budget": func(v *float64) string {
		if v == nil {
			return ""
		}
		return number(*v)
	},
}).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>WattPlane run report</title>
<style>
:root {
  color-scheme: light;
  --surface: #ffffff; --surface-2: #f6f6f6; --text: #191919; --text-2: #666666; --rule: #e3e3e3;
  --dark-band: #d9d9d9;
  --firm: #257de0; --flexible: #f47230; --budget: #00b894; --pv: #f2a600; --noclass: #ee7fac; --charge: #257de0; --other: #7a6fd6; --limit: #c0392b;
}
@media (prefers-color-scheme: dark) {
  :root {
    color-scheme: dark;
    --surface: #191919; --surface-2: #232323; --text: #efefef; --text-2: #9c9c9c; --rule: #383838;
    --dark-band: #3d3d3d;
    --firm: #338ced; --flexible: #e76624; --budget: #00a888; --pv: #d28e05; --noclass: #e24d8b; --charge: #338ced; --other: #9186e8; --limit: #e05a4b;
  }
}
body { margin: 0; background: var(--surface); color: var(--text); font: 15px/1.5 system-ui, -apple-system, "Segoe UI", sans-serif; }
main { max-width: 1040px; margin: 0 auto; padding: 24px 20px 64px; }
h1 { font-size: 24px; margin: 0 0 4px; }
h2 { font-size: 19px; margin: 40px 0 4px; }
h3 { font-size: 15px; margin: 20px 0 6px; font-weight: 600; }
p.note { color: var(--text-2); margin: 0 0 12px; }
table { border-collapse: collapse; width: 100%; font-variant-numeric: tabular-nums; }
th, td { text-align: right; padding: 6px 10px; border-bottom: 1px solid var(--rule); white-space: nowrap; }
th:first-child, td:first-child { text-align: left; }
th { color: var(--text-2); font-weight: 500; font-size: 13px; vertical-align: bottom; white-space: normal; }
.wide { overflow-x: auto; }
.figure { position: relative; margin: 0 0 8px; }
svg.plot { display: block; width: 100%; height: auto; outline-offset: 2px; }
.grid { stroke: var(--rule); stroke-width: 1; }
.tick { fill: var(--text-2); font-size: 12px; }
.line { fill: none; stroke-width: 2; stroke-linejoin: round; stroke-linecap: round; }
.dark { fill: var(--dark-band); }
.cross { stroke: var(--text-2); stroke-width: 1; }
.s-firm { stroke: var(--firm); } .s-flexible { stroke: var(--flexible); } .s-budget { stroke: var(--budget); }
.s-pv { stroke: var(--pv); } .s-noclass { stroke: var(--noclass); } .s-charge { stroke: var(--charge); }
.s-other { stroke: var(--other); } .s-limit { stroke: var(--limit); stroke-dasharray: 6 4; }
.legend { display: flex; flex-wrap: wrap; gap: 4px 18px; margin: 0 0 4px; padding: 0; list-style: none; font-size: 13px; color: var(--text); }
.key { display: inline-block; width: 18px; height: 0; border-top: 2px solid; vertical-align: middle; margin-right: 6px; }
.key.band { height: 10px; border: 0; background: var(--dark-band); }
.k-firm { border-color: var(--firm); } .k-flexible { border-color: var(--flexible); } .k-budget { border-color: var(--budget); }
.k-pv { border-color: var(--pv); } .k-noclass { border-color: var(--noclass); } .k-charge { border-color: var(--charge); }
.k-other { border-color: var(--other); } .k-limit { border-color: var(--limit); }
.tip { position: absolute; top: 8px; pointer-events: none; background: var(--surface); border: 1px solid var(--rule); border-radius: 6px;
  padding: 6px 10px; font-size: 13px; box-shadow: 0 2px 8px rgba(0,0,0,.12); white-space: nowrap; display: none; }
.tip b { font-variant-numeric: tabular-nums; }
.tip .when { color: var(--text-2); }
details { margin: 4px 0 0; }
summary { cursor: pointer; color: var(--text-2); font-size: 13px; }
details .wide { max-height: 360px; overflow: auto; margin-top: 6px; }
details th { position: sticky; top: 0; background: var(--surface); }
pre { background: var(--surface-2); padding: 10px 12px; border-radius: 6px; overflow-x: auto; font-size: 12px; }
</style>
</head>
<body>
<main>
<h1>WattPlane run report</h1>
{{if .Solar}}<p class="note">The sun is a recorded or made-up trace. The battery and the inverter are simulated. Each run says what its GPUs were. Times are the site's own clock.</p>{{end}}
{{if .Grid}}<p class="note">On a grid connection the meter is simulated. The other load is what the meter reported. Each run says what its GPUs were. Times are the site's own clock.</p>{{end}}

<h2>The numbers</h2>
<div class="wide">
<table>
<thead><tr>
  <th>Run</th><th>Site hours covered</th>{{if .Solar}}<th>Dark time, site hours</th>{{end}}<th>GPU energy delivered, kWh</th>
  <th>By class, kWh</th>{{if .Solar}}<th>Lowest charge</th>{{end}}{{if .Grid}}<th>Readings over the connection limit</th>{{end}}<th>Limit changes</th><th>Readings over budget</th>
</tr></thead>
<tbody>
{{$solar := .Solar}}{{$grid := .Grid}}{{range .Runs}}<tr>
  <td>{{.Summary.Label}}</td>
  <td>{{f2 .Summary.SiteHours}}</td>
  {{if $solar}}<td>{{.Dark}}</td>{{end}}
  <td>{{f2 .Summary.GPUEnergyKWh}}</td>
  <td>{{range $i, $c := .Classes}}{{if $i}}, {{end}}{{$c.Class}} {{f2 $c.KWh}}{{end}}</td>
  {{if $solar}}<td>{{.Lowest}}</td>{{end}}
  {{if $grid}}<td>{{with .Grid}}{{.Over}}{{end}}</td>{{end}}
  <td>{{.Summary.LimitChanges}}</td>
  <td>{{.Summary.OverBudget}} of {{.Summary.BudgetReadings}}</td>
</tr>
{{end}}</tbody>
</table>
</div>
<p class="note">GPU energy is what the GPUs drew over site time, counting nothing while the site was dark. A reading is over budget when the nodes' base power plus the sum of the GPUs' limits was above the budget the controller worked out for it.</p>

{{range $n, $run := .Runs}}
<h2>{{.Summary.Label}}</h2>
{{with .Summary.RunLine}}<p class="note runline">{{.}}</p>{{end}}
{{if .Start}}<p class="note">{{.Start}} to {{.End}} at the site ({{.Zone}}), {{.Summary.Readings}} readings.</p>{{else}}<p class="note">No readings.</p>{{end}}
{{if .Summary.Workloads}}
<h3>Where the energy went</h3>
<div class="wide">
<table>
<thead><tr><th>Workload</th><th>Class</th><th>Energy, kWh</th><th>Share of GPU energy</th><th>Held a GPU, hours</th><th>Of those idle, hours</th></tr></thead>
<tbody>
{{range .Summary.Workloads}}<tr><td>{{.Name}}</td><td>{{.Class}}</td><td>{{f2 .EnergyKWh}}</td><td>{{f1 .SharePct}}%</td><td>{{f2 .HeldHours}}</td><td>{{f2 .IdleHours}}</td></tr>
{{end}}</tbody>
</table>
</div>
<p class="note">Idle GPU-hours: {{f2 .Summary.IdleGPUHours}}. The GPUs drew {{f2 .Summary.IdleEnergyKWh}} kWh while idle. A GPU is idle while its use is below {{g .Summary.IdleBelowPct}}%. An idle GPU draws its idle power whatever its limit is.</p>
{{end}}
{{with .Grid}}
<h3>The connection</h3>
<div class="wide">
<table>
<thead><tr><th>Connection limit</th><th>Readings over it</th><th>Other load, kWh</th><th>Spare energy, kWh</th><th>Compute used, kWh</th><th>Share of the spare energy</th></tr></thead>
<tbody><tr><td>{{.Limit}}</td><td>{{.Over}}</td><td>{{.Other}}</td><td>{{.Spare}}</td><td>{{.Compute}}</td><td>{{.Share}}</td></tr></tbody>
</table>
</div>
{{if .Spells}}
<div class="wide">
<table>
<thead><tr><th>Over the limit from</th><th>Until</th><th>Lasted</th><th>Readings</th><th>Most over it, W</th></tr></thead>
<tbody>
{{range .Spells}}<tr><td>{{.Start}}</td><td>{{.End}}</td><td>{{.Lasted}}</td><td>{{.Readings}}</td><td>{{.Peak}}</td></tr>
{{end}}</tbody>
</table>
</div>
{{end}}
<p class="note">A reading is over the connection limit when the other load, the servers' base power and the limits the GPUs enforced were together above it. A spell is the readings in a row that were, from the first of them to the next reading that was not. Spare energy is the connection limit less the other load, over the site's time. Compute is the GPUs and their servers' base power.{{if .NoLimit}} {{.NoLimit}} readings had no connection limit stored and count in none of these.{{end}}</p>
{{end}}
{{if .Budgets}}
<h3>Budgets from outside</h3>
<div class="wide">
<table>
<thead><tr><th>Budget</th><th>Received</th><th>Ended</th><th>Watts</th><th>Met after</th><th>Readings over it</th><th>Firm GPUs, kWh</th><th>Of full power</th><th>Flexible GPUs, kWh</th><th>Of full power</th></tr></thead>
<tbody>
{{range .Budgets}}<tr><td>{{.Name}}</td><td>{{.Received}}</td><td>{{.Ended}}</td><td>{{.Watts}}</td><td>{{.Met}}</td><td>{{.Over}}</td><td>{{f2 .FirmKWh}}</td><td>{{.FirmShare}}</td><td>{{f2 .FlexibleKWh}}</td><td>{{.FlexibleShare}}</td></tr>
{{end}}</tbody>
</table>
</div>
<p class="note">A budget from outside is what another system said all of compute may use, the servers' base power plus the GPUs, until a time. It is a cap on top of the site's own supply: the lower number wins. Received and ended are on the site's clock. "Met after" is real time, from when the budget was received to when base power plus the limits the GPUs enforce was first at or under it. A reading is over it when base power plus the sum of the GPUs' limits was above it. The energy is what the GPUs drew while it was in force, and the share is of what the same GPUs would have drawn at their highest limits.</p>
{{end}}
{{range .Charts}}
<h3>{{.Title}}</h3>
<ul class="legend">
  {{range .Series}}<li><span class="key k-{{.Key}}"></span>{{.Label}}</li>{{end}}
  {{if .HasDark}}<li><span class="key band"></span>Site dark</li>{{end}}
</ul>
<div class="figure">{{.SVG}}<div class="tip"></div><script type="application/json">{{.Data}}</script></div>
{{end}}
{{if .Points}}
<details>
<summary>The readings behind the charts, as a table</summary>
<div class="wide"><table>
{{if and .Grid (not .Dark)}}<thead><tr><th>Site time</th><th>Connection limit, W</th><th>Other load, W</th><th>Budget, W</th><th>GPU firm, W</th><th>GPU flexible, W</th><th>GPU no class, W</th></tr></thead>
<tbody>
{{range .Points}}<tr><td>{{.Clock}}</td><td>{{budget .Limit}}</td><td>{{budget .Other}}</td><td>{{budget .Budget}}</td><td>{{f0 .Firm}}</td><td>{{f0 .Flexible}}</td><td>{{f0 .NoClass}}</td></tr>
{{end}}</tbody>{{else}}<thead><tr><th>Site time</th><th>PV, W</th><th>Budget, W</th><th>GPU firm, W</th><th>GPU flexible, W</th><th>GPU no class, W</th><th>Charge, %</th><th>Dark</th></tr></thead>
<tbody>
{{range .Points}}<tr><td>{{.Clock}}</td><td>{{f0 .PV}}</td><td>{{budget .Budget}}</td><td>{{f0 .Firm}}</td><td>{{f0 .Flexible}}</td><td>{{f0 .NoClass}}</td><td>{{f1 .Charge}}</td><td>{{if .Dark}}dark{{end}}</td></tr>
{{end}}</tbody>{{end}}
</table></div>
</details>
{{end}}
{{if .Sim}}<details><summary>The simulator's state when the run was exported</summary><pre>{{.Sim}}</pre></details>{{end}}
{{end}}
</main>
<script>
// The hover layer: a crosshair that snaps to the nearest reading, and one
// tooltip with every series at that reading. Arrow keys move it too.
for (const fig of document.querySelectorAll('.figure')) {
  const svg = fig.querySelector('svg'), tip = fig.querySelector('.tip'), cross = svg.querySelector('.cross');
  const d = JSON.parse(fig.querySelector('script').textContent);
  let at = -1;
  const show = (i) => {
    at = Math.max(0, Math.min(d.points.length - 1, i));
    const p = d.points[at];
    const x = d.x0 + (p.t - d.t0) / (d.t1 - d.t0) * (d.x1 - d.x0);
    cross.setAttribute('x1', x); cross.setAttribute('x2', x); cross.setAttribute('visibility', 'visible');
    tip.replaceChildren();
    const when = document.createElement('div');
    when.className = 'when';
    when.textContent = p.clock + (p.dark ? ', site dark' : '');
    tip.append(when);
    for (const s of d.series) {
      if (p[s.Key] === null || p[s.Key] === undefined) continue;
      const row = document.createElement('div'), key = document.createElement('span'), val = document.createElement('b');
      key.className = 'key k-' + s.Key;
      val.textContent = (d.unit === '%' ? p[s.Key].toFixed(1) : Math.round(p[s.Key]).toLocaleString('en-US')) + ' ' + d.unit;
      row.append(key, val, ' ' + s.Label);
      tip.append(row);
    }
    tip.style.display = 'block';
    const px = x / svg.viewBox.baseVal.width * svg.clientWidth;
    tip.style.left = (px + 12 + tip.offsetWidth > svg.clientWidth ? px - 12 - tip.offsetWidth : px + 12) + 'px';
  };
  const hide = () => { tip.style.display = 'none'; cross.setAttribute('visibility', 'hidden'); at = -1; };
  svg.addEventListener('pointermove', (e) => {
    const box = svg.getBoundingClientRect();
    const x = (e.clientX - box.left) / box.width * svg.viewBox.baseVal.width;
    const t = d.t0 + (x - d.x0) / (d.x1 - d.x0) * (d.t1 - d.t0);
    let best = 0;
    for (let i = 1; i < d.points.length; i++) if (Math.abs(d.points[i].t - t) < Math.abs(d.points[best].t - t)) best = i;
    show(best);
  });
  svg.addEventListener('pointerleave', hide);
  svg.addEventListener('blur', hide);
  svg.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowRight') { show(at + 1); e.preventDefault(); }
    if (e.key === 'ArrowLeft') { show(at < 0 ? d.points.length - 1 : at - 1); e.preventDefault(); }
    if (e.key === 'Escape') hide();
  });
}
</script>
</body>
</html>
`))
