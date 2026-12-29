// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

// The Running and Results pages of an EV charging site: the chargers and
// the GPUs under the grid connection.

const (
	// _heldWithin is the longest an overshoot may last, on the wall
	// clock, for the result to say the limit held.
	_heldWithin = 10 * time.Second
	// _chargerStep is the least change of the charger load that the
	// events name.
	_chargerStep = 100.0
	// _eventsShown is the most events the Running page lists.
	_eventsShown = 30
)

// wallText writes a time on the wall clock: "4 s", and from two minutes
// on "3 min".
func wallText(d time.Duration) string {
	if d < 2*time.Minute {
		return fmt.Sprintf("%d s", int(math.Round(d.Seconds())))
	}
	return fmt.Sprintf("%d min", int(math.Round(d.Minutes())))
}

// evRun is what the two pages read of a run's readings: watts by reading.
type evRun struct {
	points []report.Point
	// limitW is the grid connection, zero with none. baseW is what the
	// servers draw without their GPUs and fullW what they draw with
	// every GPU at full power.
	limitW, baseW, fullW float64
	// minW and maxW are a GPU's lowest and highest limit.
	minW, maxW float64
}

func (e evRun) other(p report.Point) float64 {
	if p.Reading.OtherLoadMW == nil {
		return 0
	}
	return math.Max(float64(*p.Reading.OtherLoadMW)/1000, 0)
}

// compute is what the servers and their GPUs draw at a reading.
func (e evRun) compute(p report.Point) float64 { return e.baseW + float64(p.GPUPowerMW())/1000 }

func (e evRun) total(p report.Point) float64 { return e.other(p) + e.compute(p) }

// classLimits is the lowest limit the GPUs of each class enforce at a
// reading, in watts: firm, and flexible with the GPUs of no class. ok is
// false for a class with no GPU.
func classLimits(p report.Point) (firm, flexible float64, hasFirm, hasFlexible bool) {
	for _, sm := range p.GPUs {
		w := float64(sm.EnforcedLimitMW) / 1000
		if sm.Class == _classFirm {
			if !hasFirm || w < firm {
				firm, hasFirm = w, true
			}
			continue
		}
		if !hasFlexible || w < flexible {
			flexible, hasFlexible = w, true
		}
	}
	return firm, flexible, hasFirm, hasFlexible
}

// atFull reports whether every GPU enforces its highest limit at a
// reading, and atLowest whether every one enforces its lowest.
func (e evRun) atFull(p report.Point) bool {
	for _, sm := range p.GPUs {
		if float64(sm.EnforcedLimitMW)/1000 < e.maxW-0.5 {
			return false
		}
	}
	return len(p.GPUs) > 0
}

func (e evRun) atLowest(p report.Point) bool {
	for _, sm := range p.GPUs {
		if float64(sm.EnforcedLimitMW)/1000 > e.minW+0.5 {
			return false
		}
	}
	return len(p.GPUs) > 0
}

// newEVRun reads a run's readings. limitW is the connection the run was
// started with, which the last reading that has one replaces.
func newEVRun(points []report.Point, limitW, baseW, minW, maxW float64, gpus int) evRun {
	e := evRun{points: points, limitW: limitW, baseW: baseW, minW: minW, maxW: maxW}
	e.fullW = baseW + maxW*float64(gpus)
	for i := len(points) - 1; i >= 0; i-- {
		if l := points[i].Reading.ConnectionLimitMW; l != nil {
			e.limitW = float64(*l) / 1000
			break
		}
	}
	return e
}

func liveEVRun(lr *liveRun) evRun {
	fl := lr.run.GetFleet()
	return newEVRun(lr.points, lr.run.GetSite().GetConnectionLimitW(), fl.GetBaseW(), fl.GetGpuMinW(), fl.GetGpuMaxW(), int(fl.GetGpus()))
}

// evHead is the Running page's title and the line under it: "Replaying
// the busiest day", and "Tue 8 Oct 2019, apartment garage in Norway".
func evHead(lr *liveRun) (title, sub string) {
	d := lr.sun.day
	if !lr.loaded || !d.Load {
		return "Replaying", runPlace(lr.run).Name
	}
	title = "Replaying " + lowerFirst(d.Name)
	sub = d.dates()
	if d.Use != "" && d.Place != "" {
		sub += ", " + d.Use + " in " + d.Place
	}
	return title, sub
}

// evFigures is the Running page's four figures, from the run's last
// reading: the charger load, what the grid connection has left for the
// GPUs, what the servers and GPUs draw, and the overshoots so far.
func evFigures(lr *liveRun, f fleet) []tile {
	e := liveEVRun(lr)
	pl := runPlace(lr.run)
	chargers, _ := pl.others()
	out := []tile{
		{Label: chargers, Value: "–", Note: "No meter reading yet"},
		{Label: "Available to GPUs", Value: "–"},
		{Label: "GPU power", Value: kw(float64(f.BaseMW+f.GPUDrawMW) / 1000)},
		{Label: "Overshoots", Value: "0", Note: "None so far"},
	}
	if e.limitW > 0 {
		out[1].Note = "Of the " + kw(e.limitW) + " " + pl.limitNoun
	} else {
		out[1].Note = "No " + pl.limitNoun + " is stored"
	}
	if full := float64(f.FullDrawMW()) / 1000; full > 0 {
		out[2].Note = fmt.Sprintf("%.0f%% of full power", float64(f.BaseMW+f.GPUDrawMW)/1000/full*100)
	}
	n := len(e.points)
	if n == 0 {
		return out
	}
	last := e.points[n-1]
	now := e.other(last)
	out[0].Value, out[0].Note = kw(now), "Steady since the start"
	for i := n - 2; i >= 0; i-- {
		before := e.other(e.points[i])
		if math.Abs(before-now) < _chargerStep {
			continue
		}
		word := "Up"
		if before > now {
			word = "Down"
		}
		out[0].Note = fmt.Sprintf("%s from %s at %s", word, kw(before), lr.timeText(e.points[i+1].SiteTime))
		break
	}
	if e.limitW > 0 {
		out[1].Value = kw(math.Max(e.limitW-now, 0))
	}
	out[2].Value = kw(e.compute(last))
	if e.fullW > 0 {
		out[2].Note = fmt.Sprintf("%.0f%% of full power", e.compute(last)/e.fullW*100)
	}
	if g := lr.summary.Grid; g != nil && len(g.Spells) > 0 {
		out[3].Value, out[3].Note = fmt.Sprintf("%d", len(g.Spells)), "Longest "+wallText(g.LongestWall())
	}
	return out
}

// highestW is the most power a run's plot has to show: its limit, the
// most that was drawn, and later, a power of the hours ahead or one a plot
// beside this one reaches.
func (e evRun) highestW(later float64) float64 {
	highest := math.Max(e.limitW, later)
	for _, p := range e.points {
		highest = math.Max(highest, e.total(p))
	}
	if highest <= 0 {
		highest = math.Max(e.fullW, 1000)
	}
	return highest
}

// evRunOf is a finished run on a grid connection as its plot draws it.
func evRunOf(res *result) evRun {
	run, fl := res.run, res.run.GetFleet()
	e := newEVRun(res.points, run.GetSite().GetConnectionLimitW(), fl.GetBaseW(), fl.GetGpuMinW(), fl.GetGpuMaxW(), int(fl.GetGpus()))
	if g := res.summary.Grid; g != nil && g.ConnectionLimitMW > 0 {
		e.limitW = float64(g.ConnectionLimitMW) / 1000
	}
	return e
}

// evPlot draws a run's readings: the chargers and, on top of them, the
// servers and GPUs, under the grid connection. at places a site time
// along the plot from 0 to 1 and text writes a site time for the
// readout. It returns the plot without its axis under it, and the scale
// it is drawn on.
func evPlot(e evRun, pl place, at func(time.Time) float64, text func(time.Time) string, later float64) (plot, scale) {
	sc := newScale(e.highestW(later))
	_, others := pl.others()
	chargers := chargersName(pl)
	p := plot{Height: 280, YLabels: sc.labels(func(v float64) string { return kw(v) })}
	p.Description = "Power on the connection: no reading yet."
	if e.limitW > 0 {
		limitAt := round1((1 - e.limitW/sc.Top) * 100)
		p.Limits = []plotLimit{{Y: round1(sc.y(e.limitW)), At: limitAt, Label: pl.LimitName + " " + kw(e.limitW), Below: limitAt < 10}}
	}
	if len(e.points) == 0 {
		return p, sc
	}
	x := func(pt report.Point) float64 { return math.Min(math.Max(at(pt.SiteTime), 0), 1) * _chartW }
	var low, up, back strings.Builder
	for i, pt := range e.points {
		cmd := "L"
		if i == 0 {
			cmd = "M"
		}
		fmt.Fprintf(&low, "%s%s,%s", cmd, trim(x(pt), 1), trim(sc.y(e.other(pt)), 1))
		fmt.Fprintf(&up, "%s%s,%s", cmd, trim(x(pt), 1), trim(sc.y(e.total(pt)), 1))
	}
	for i := len(e.points) - 1; i >= 0; i-- {
		pt := e.points[i]
		fmt.Fprintf(&back, "L%s,%s", trim(x(pt), 1), trim(sc.y(e.other(pt)), 1))
	}
	first, last := e.points[0], e.points[len(e.points)-1]
	if len(e.points) > 1 {
		p.Series = []plotSeries{
			{Colour: _colourChargers, Line: low.String(), Area: fmt.Sprintf("%sL%s,240L%s,240Z", low.String(), trim(x(last), 1), trim(x(first), 1))},
			{Colour: _colourGPUs, Line: up.String(), Area: up.String() + back.String() + "Z"},
		}
	}
	out := readout{Rows: []readoutRow{{Name: "GPUs", Colour: _colourGPUs}, {Name: chargers, Colour: _colourChargers}, {Name: "Total", Colour: "#475467"}}}
	thin := max(len(e.points)/_hoverPoints, 1)
	for i, pt := range e.points {
		if i%thin != 0 && i != len(e.points)-1 {
			continue
		}
		out.Points = append(out.Points, readoutPoint{
			X: math.Round(x(pt)/_chartW*1e4) / 1e4, T: text(pt.SiteTime),
			V: []string{kw(e.compute(pt)), kw(e.other(pt)), kw(e.total(pt))},
			Y: []*float64{fromTop(e.total(pt), sc.Top), fromTop(e.other(pt), sc.Top), nil},
		})
	}
	p.Readout = out.String()
	p.Description = fmt.Sprintf("Power on the connection from %s to %s. %s: %s. With the servers and their GPUs on top: %s.",
		text(first.SiteTime), text(last.SiteTime), upperFirst(others),
		rangeText(e.points, func(pt report.Point) float64 { return e.other(pt) / 1000 }, "kilowatts", 2),
		rangeText(e.points, func(pt report.Point) float64 { return e.total(pt) / 1000 }, "kilowatts", 2))
	if e.limitW > 0 {
		p.Description += fmt.Sprintf(" %s is %s kilowatts.", upperFirst(pl.limit), trim(e.limitW/1000, 2))
	}
	return p, sc
}

// chargersName is what a graph's legend calls what else draws on the
// connection: "Chargers" on an EV charging site.
func chargersName(pl place) string {
	if pl.Shared() {
		return "Chargers"
	}
	name, _ := pl.others()
	return name
}

// evAxis is the labels under a plot of a run's hours from origin: every
// three hours of a day, or the days of a run of several.
func evAxis(d day, origin time.Time, days int) (axis []axisLabel, spread bool) {
	if days > 1 {
		for n := 0; n < days; n++ {
			axis = append(axis, axisLabel{Text: origin.AddDate(0, 0, n).In(d.Zone()).Format("Mon"), At: round2(float64(n) / float64(days) * 100)})
		}
		return axis, false
	}
	for h := 0; h <= 24; h += 3 {
		text := origin.Add(time.Duration(h) * time.Hour).In(d.Zone()).Format("15:04")
		if h == 24 && text == "00:00" {
			text = "24:00"
		}
		axis = append(axis, axisLabel{Text: text})
	}
	return axis, true
}

// evLiveChart is the Running page's chart "Power": the readings so far,
// a hairline at the site's time, and the charger load of the hours ahead as a
// dotted line.
func evLiveChart(lr *liveRun, first time.Time, started bool) (plot, []legendItem) {
	d := lr.sun.day
	e := liveEVRun(lr)
	pl := runPlace(lr.run)
	chargers := chargersName(pl)
	hours := lr.hours()
	origin := d.Date
	if !d.Load {
		origin = d.Date.Add(_replayStartSeconds * time.Second)
		if started {
			origin = first
		}
	}
	at := func(t time.Time) float64 { return t.Sub(origin).Hours() / hours }
	peakW := lr.run.GetSite().GetOtherLoadPeakW()

	// The charger load of the hours ahead: the day's rows from now on.
	var later string
	var laterTop float64
	legend := []legendItem{{Name: "GPUs", Colour: _colourGPUs}, {Name: chargers, Colour: _colourChargers}}
	rows := lr.sun.fractions
	if d.Load && len(rows) > 0 && peakW > 0 {
		for _, v := range rows {
			laterTop = math.Max(laterTop, v*peakW)
		}
	}
	p, sc := evPlot(e, pl, at, lr.timeText, laterTop)
	p.Axis, p.Spread = evAxis(d, origin, int(lr.run.GetDays()))
	if !started {
		return p, legend
	}
	last := e.points[len(e.points)-1]
	now := math.Min(math.Max(at(last.SiteTime), 0), 1)
	if d.Load && len(rows) > 0 && peakW > 0 && now < 1 {
		var b strings.Builder
		n := len(rows)
		fmt.Fprintf(&b, "M%s,%s", trim(now*_chartW, 1), trim(sc.y(e.other(last)), 1))
		for i := int(now * float64(n)); i < n; i++ {
			x0, x1 := math.Max(float64(i)/float64(n), now)*_chartW, float64(i+1)/float64(n)*_chartW
			fmt.Fprintf(&b, "L%s,%s L%s,%s", trim(x0, 1), trim(sc.y(rows[i]*peakW), 1), trim(x1, 1), trim(sc.y(rows[i]*peakW), 1))
		}
		later = b.String()
	}
	if later != "" {
		p.Series = append(p.Series, plotSeries{Colour: _colourChargers, Line: later, Dotted: true})
		legend = append(legend, legendItem{Name: chargers + ", later today", Colour: _colourChargers, Kind: "dotted"})
	}
	left := round2(now * 100)
	p.Now = &plotNow{
		Left: left, Label: last.SiteTime.In(d.Zone()).Format("15:04"), LabelRight: left <= 80,
		Dots: []plotMarker{
			{Left: left, Top: *fromTop(e.total(last), sc.Top), Colour: _colourGPUs},
			{Left: left, Top: *fromTop(e.other(last), sc.Top), Colour: _colourChargers},
		},
	}
	return p, legend
}

// evMoments lists what has happened in a run on an EV charging site,
// newest first: one short line each. The charger load is named when it
// changes what the GPUs may draw, the GPUs' limits when they have
// settled, and each overshoot when the site is under its limit again.
func evMoments(lr *liveRun, f fleet) []moment {
	e := liveEVRun(lr)
	pl := runPlace(lr.run)
	chargers, _ := pl.others()
	var out []moment
	add := func(at time.Time, line string) {
		m := moment{Time: at.In(lr.sun.day.Zone()).Format("15:04"), Title: line, at: at}
		if lr.run.GetDays() > 1 {
			m.Day = at.In(lr.sun.day.Zone()).Format("Mon")
		}
		out = append(out, m)
	}
	if len(e.points) == 0 {
		return nil
	}
	// A fixed-cap replay has one line for its hold, and none that says
	// a limit was lowered or raised.
	heldW, fixed := fixedCap(lr.run)
	if fixed {
		add(e.points[0].SiteTime, fmt.Sprintf("Every GPU held at %s W", trim(heldW, 0)))
	}
	// held reports whether a charger load leaves the GPUs less than
	// their full power.
	held := func(otherW float64) bool { return e.limitW > 0 && e.limitW-otherW < e.fullW }
	named := e.other(e.points[0])
	firm, flexible, _, _ := classLimits(e.points[0])
	full := e.atFull(e.points[0])
	// fell is the place in out of the last line about a charger load
	// that fell, -1 once something else has happened since.
	fell := -1
	for i := 1; i < len(e.points); i++ {
		p := e.points[i]
		if now := e.other(p); math.Abs(now-named) >= _chargerStep {
			switch {
			case !held(now) && !held(named):
			case now > named:
				add(p.SiteTime, fmt.Sprintf("%s rose to %s", chargers, kw(now)))
				fell = -1
			default:
				add(p.SiteTime, fmt.Sprintf("%s fell to %s", chargers, kw(now)))
				fell = len(out) - 1
			}
			named = now
		}
		// The limits, once they stand: at the run's last reading, or
		// when the next reading has the same.
		if fixed {
			continue
		}
		fw, xw, hasFirm, hasFlexible := classLimits(p)
		if i+1 < len(e.points) {
			if nf, nx, _, _ := classLimits(e.points[i+1]); nf != fw || nx != xw {
				continue
			}
		}
		switch nowFull := e.atFull(p); {
		case nowFull && !full && fell >= 0:
			out[fell].Title = chargers + " fell. GPUs back to full power"
			fell = -1
		case nowFull && !full:
			add(p.SiteTime, "GPUs back to full power")
		case !nowFull:
			if hasFlexible && xw != flexible {
				add(p.SiteTime, fmt.Sprintf("Flexible GPUs %s to %s", turned(xw, flexible), watts(int64(xw*1000))))
				fell = -1
			}
			if hasFirm && fw != firm {
				add(p.SiteTime, fmt.Sprintf("Firm GPUs %s to %s", turned(fw, firm), watts(int64(fw*1000))))
				fell = -1
			}
		}
		firm, flexible, full = fw, xw, e.atFull(p)
	}
	if g := lr.summary.Grid; g != nil {
		last := e.points[len(e.points)-1]
		for _, o := range g.Spells {
			if o.End.Equal(last.SiteTime) && e.limitW > 0 && e.other(last)+e.baseW+enforcedW(last) > e.limitW {
				// Still over the limit.
				continue
			}
			add(o.End, "Under the limit again after "+wallText(o.Wall()))
		}
	}
	for _, im := range idleMoments(lr, f) {
		add(im.point.SiteTime, im.title)
	}
	for _, bm := range budgetMoments(lr) {
		add(bm.at, bm.title)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	// Newest first, and of one time the last to happen first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if len(out) > _eventsShown {
		out = out[:_eventsShown]
	}
	return out
}

// turned says which way a limit went: "lowered" or "raised".
func turned(now, before float64) string {
	if now < before {
		return "lowered"
	}
	return "raised"
}

// enforcedW is the limits the GPUs enforce at a reading, together.
func enforcedW(p report.Point) float64 {
	var sum int64
	for _, sm := range p.GPUs {
		sum += sm.EnforcedLimitMW
	}
	return float64(sum) / 1000
}

// evVerdict is the Results page's headline and sentence for a run on an
// EV charging site. good is false when the site was over its limit for
// longer than WattPlane takes to bring it back. fixed says that the run
// held a fixed cap: the rules are the same.
func evVerdict(g *report.GridSummary, e evRun, pl place, days int, fixed bool) (headline, line string, good bool) {
	withLimit := g.Readings - g.NoLimit
	limit := kw(float64(g.ConnectionLimitMW) / 1000)
	switch {
	case withLimit == 0:
		return "No limit set", "Every GPU was held at its safe limit " + allRun(days) + ".", false
	case len(g.Spells) == 0:
		return "Limit held", fmt.Sprintf("The site stayed under its %s %s %s.", limit, pl.limitNoun, allRun(days)), true
	case g.LongestWall() <= _heldWithin:
		// An overshoot is counted on the limits the GPUs enforce, not on
		// what the site drew, so the sentence is about the limits. A
		// fixed-cap replay held its limits itself: its sentence does not
		// credit WattPlane.
		if fixed {
			return "Limit held", fmt.Sprintf("The fixed cap let the site draw more than its %s %s %s, for %s at the longest.",
				limit, pl.limitNoun, times(len(g.Spells)), wallText(g.LongestWall())), true
		}
		return "Limit held", fmt.Sprintf("The limits let the site draw more than its %s %s %s. WattPlane lowered them within %s.",
			limit, pl.limitNoun, times(len(g.Spells)), wallText(g.LongestWall())), true
	}
	let := "The limits let"
	if fixed {
		let = "The fixed cap let"
	}
	line = fmt.Sprintf("%s the site draw more than its %s %s for %s in all.", let, limit, pl.limitNoun, wallText(g.TotalWall()))
	// A site that stayed over with nothing left to lower.
	for _, o := range g.Spells {
		if o.Wall() <= _heldWithin {
			continue
		}
		for _, p := range e.points {
			if p.SiteTime.After(o.Start) && p.SiteTime.Before(o.End) && e.atLowest(p) {
				return "Over the limit", line + " The GPUs were already at their lowest.", false
			}
		}
	}
	return "Over the limit", line, false
}

// loadRange writes the charger load before an overshoot and during it,
// such as "1.6 to 2.5 kW": one value, "1.5 kW", when the two print the
// same.
func loadRange(beforeW, duringW float64) string {
	before, during := trim(beforeW/1000, 1), trim(duringW/1000, 1)
	if before == during {
		return during + " kW"
	}
	return before + " to " + during + " kW"
}

// overBy writes the most a site was over its limit: in whole watts below
// 100 W, such as "43 W", and in kW from there, such as "0.3 kW". An
// overshoot is never written as nothing: under a watt it reads "1 W".
func overBy(w float64) string {
	if w < 99.5 {
		return fmt.Sprintf("%d W", max(int(math.Round(w)), 1))
	}
	return kw(w)
}

// evFoot is the Results page's last line: the charger data's caption and
// its real size.
func evFoot(d day, shownW float64) string {
	var parts []string
	if d.Load {
		if d.saved() || d.Caption == "" {
			parts = append(parts, "Charger data: uploaded.")
		} else {
			line := "Charger data: " + lowerFirst(d.Caption) + ", " + lowerFirst(stepWord(d.StepSeconds))
			if d.Licence != "" {
				line += ", " + d.Licence
			}
			parts = append(parts, line+".")
		}
		if d.PeakW > 0 && shownW > 0 {
			parts = append(parts, shortSize(d, shownW))
		}
	}
	return strings.Join(parts, " ")
}

// figure is one of the four figures of a result.
type figure struct {
	// Key names the figure for the checks, and Exact is its number as
	// they read it. At is the site time the number was read at, in UTC,
	// for the figures that have one.
	Key, Exact, At     string
	Label, Value, Note string
}

// overshootRow is one overshoot as the Results page lists it: when it
// began, the charger load before it and during it, the most the site was
// over its limit, and how long it took to come back under, on the wall
// clock.
type overshootRow struct {
	Time, Load, Over, Back string
}

// newEVResultPage works the Results page out from a finished run on a
// grid connection.
func newEVResultPage(res *result) *resultPage {
	run, sum := res.run, res.summary
	g := sum.Grid
	if g == nil {
		g = &report.GridSummary{}
	}
	pl := runPlace(run)
	fl := run.GetFleet()
	e := evRunOf(res)
	days := int(max(run.GetDays(), 1))
	view := &resultPage{Day: runName(run, res.sun.day.Zone()), ChartTitle: "Power through the day", Grid: &gridResult{}, Verdict: "bad"}
	if days > 1 {
		view.ChartTitle = "Power through the " + word(days) + " days"
	}
	var good bool
	view.FixedCap = fixedTag(run)
	view.Headline, view.Line, good = evVerdict(g, e, pl, days, view.FixedCap != "")
	plain := g.Readings-g.NoLimit == 0
	switch {
	case plain:
		view.Verdict = "plain"
	case good:
		view.Verdict = "good"
	}

	// The four figures.
	gpuWh := sum.GPUEnergyKWh * 1000
	energy := figure{Key: "energy", Label: "GPU energy", Value: kwh(gpuWh), Exact: fmt.Sprintf("%.2f", sum.GPUEnergyKWh)}
	if fullWh := fl.GetGpuMaxW() * float64(fl.GetGpus()) * sum.SiteHours; fullWh > 0 {
		energy.Note = fmt.Sprintf("%.0f%% of full power", gpuWh/fullWh*100)
	}
	share := figure{Key: "share", Label: "Spare capacity used", Value: "–", Note: "No spare capacity on this run"}
	if pct, ok := g.SharePct(); ok {
		share.Value, share.Exact = fmt.Sprintf("%.0f%%", pct), fmt.Sprintf("%.1f", pct)
		share.Note = fmt.Sprintf("%s of %s, servers included", trim(g.ComputeKWh, 1), kwh(g.SpareKWh*1000))
	}
	over := figure{Key: "over", Label: "Overshoots", Value: fmt.Sprintf("%d", len(g.Spells)), Exact: fmt.Sprintf("%d", g.Over), Note: "None"}
	switch {
	case plain:
		over.Value, over.Note = "–", fmt.Sprintf("No %s was stored", pl.limitNoun)
	case len(g.Spells) > 0:
		over.Note = "Longest " + wallText(g.LongestWall())
	}
	view.Figures = []figure{energy, share, over}
	// Each class's energy as a share of what its GPUs take at full
	// power for the whole run. Left out when the GPUs are of one class.
	if firm, ok := firmFigure(res); ok {
		view.Figures = append(view.Figures, firm)
	}

	// The chart: a red dot on the limit where each overshoot began.
	hours := float64(days) * 24
	var origin time.Time
	if len(res.points) > 0 {
		origin = res.points[0].SiteTime
	}
	d := res.sun.day
	if d.Load {
		origin = d.Date
	}
	at := func(t time.Time) float64 { return t.Sub(origin).Hours() / hours }
	p, sc := evPlot(e, pl, at, res.timeText, res.atLeastW)
	if len(res.points) > 0 {
		p.Axis, p.Spread = evAxis(d, origin, days)
	}
	view.Grid.Legend = []legendItem{{Name: "GPUs", Colour: _colourGPUs}, {Name: chargersName(pl), Colour: _colourChargers}}
	view.BudgetBands = budgetBands(sum.Budgets, at, 0, sc.Top/1000)
	for _, b := range view.BudgetBands {
		p.Bands = append(p.Bands, plotBand{band: b.band, Cap: true})
	}
	if len(view.BudgetBands) > 0 {
		view.Grid.Legend = append(view.Grid.Legend, legendItem{Name: "External cap", Kind: "cap"})
	}
	if len(p.Limits) > 0 {
		for _, o := range g.Spells {
			p.Markers = append(p.Markers, plotMarker{Left: round2(math.Min(math.Max(at(o.Start), 0), 1) * 100), Top: p.Limits[0].At, Colour: _colourOver})
		}
	}
	view.Grid.Plot = p

	for _, o := range g.Spells {
		view.Grid.Spells = append(view.Grid.Spells, overshootRow{
			Time: res.timeText(o.Start),
			Load: loadRange(float64(o.OtherBeforeMW)/1000, float64(o.OtherMW)/1000),
			Over: overBy(float64(o.PeakOverMW) / 1000), Back: wallText(o.Wall()),
		})
	}

	// Below the table, only what the run used.
	view.Budget = newBudgetCard(sum.Budgets, res.timeText)
	view.IdleGPUHours = trim(sum.IdleGPUHours, 1) + " h"
	view.IdleNote = fmt.Sprintf("Idle below %s%% use.", trim(sum.IdleBelowPct, 1))
	if sum.IdleGPUHours >= _idleShown {
		view.HadIdle = true
		view.IdleNote = fmt.Sprintf("Idle below %s%% use. Idle GPUs drew %s.", trim(sum.IdleBelowPct, 1), kwh(sum.IdleEnergyKWh*1000))
	}
	if view.HadIdle || reclaimed(run) {
		view.Workloads = workloadRows(sum)
	}

	view.Foot = evFoot(d, run.GetSite().GetOtherLoadPeakW())
	view.SourceURL = d.SourceURL
	return view
}

// reclaimed reports whether a run was started with "Reclaim power from
// idle GPUs" on.
func reclaimed(run *inventoryv1.Run) bool {
	for _, c := range run.GetSettingsDuring() {
		if c.GetKey() == _keyIdleRelease {
			return c.GetValue() == _on
		}
	}
	return false
}
