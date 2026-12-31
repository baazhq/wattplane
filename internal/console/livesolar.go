// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"fmt"
	"math"
	"strings"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"

	"github.com/baazhq/wattplane/internal/report"
)

// The Live page of a real site of solar and batteries: the sun and the
// battery as evcc gives them, and what the page says once the site
// controller has no reading.

const (
	// _nightMin is the shortest stretch without sun that the chart
	// shades, and after which the sun's return is an event.
	_nightMin = 30 * time.Minute
	// _nightGap is the longest stretch with no reading inside a night.
	_nightGap = 5
)

// The settings a person types for a real solar site, by the names of
// their fields.
var _liveSolarFields = map[string]string{
	_keySiteRatedAC:      "Inverter",
	_keySiteMaxDischarge: "Battery power",
	_keySiteReserve:      "Reserve",
	_keySiteBattery:      "Battery",
}

// liveControl is what the Live page knows of the site controller.
type liveControl struct {
	// Up is false when it does not answer, and Says its answer.
	Up   bool
	Says controllerSays
	// EvccLink is the address "Open evcc" leads to. Empty with none.
	EvccLink string
	// DownText is what the page says while the controller does not
	// answer for the site: empty for the usual words. Cap is the
	// external cap in force, nil with none.
	DownText string
	Cap      *inventoryv1.OutsideBudget
	// SafeMW is the site's safe limit, zero for each GPU's own.
	SafeMW int64
}

// readingBar is the red bar above the title of a solar site with no
// reading. Button and URL are its button, empty with none.
type readingBar struct {
	Text        string
	Button, URL string
}

// chargeAt is the batteries' charge at one reading.
type chargeAt struct {
	at  time.Time
	pct float64
}

// solarDay is what the Live page keeps of a solar site's day so far.
type solarDay struct {
	// sun holds, for each minute of the day, the sum of the solar power
	// at its readings and how many readings it has.
	sun [24 * 60]struct {
		sumMW int64
		n     int32
	}
	// peakMW is the day's highest solar power, at peakAt.
	peakMW int64
	peakAt time.Time
	// goodAt is when the last good reading was taken, with pvMW of
	// solar power and the charge socPct. Zero before the day's first.
	goodAt time.Time
	pvMW   int64
	socPct float64
	// lowPct is the day's lowest charge, at lowAt.
	lowPct float64
	lowAt  time.Time
	// charge is the charge at the readings of the last _trendWindow.
	charge []chargeAt
	// noReading is true from the reading at which the last good one was
	// too old, fellAt, until the next good one.
	noReading bool
	fellAt    time.Time
	// darkSince is the first reading of the stretch without sun that
	// the last reading is in. Zero while the sun is up.
	darkSince time.Time
	// lowestMW is what the fleet draws with every GPU at its lowest
	// limit. saving is true while the plan leaves the sun to the
	// battery for the night, and saved once the day has said so.
	lowestMW      int64
	saving, saved bool
}

// addSolar counts one reading of a solar site, taken at at. safe is true
// when limits are actually being set on the GPUs.
func (d *realDay) addSolar(r *report.Reading, at time.Time, staleAfter time.Duration, safe bool, event func(time.Time, string)) {
	if r.Error != "" {
		since := d.goodAt
		if since.IsZero() {
			since = d.from
		}
		if !d.noReading && at.Sub(since) >= staleAfter {
			d.noReading, d.fellAt = true, at
			msg := "No reading."
			if safe {
				msg = "No reading. Every GPU to its safe limit"
			}
			event(at, msg)
		}
		return
	}
	if d.noReading {
		d.noReading = false
		event(at, "Readings are back")
	}
	if i := int(at.Sub(d.start) / time.Minute); i >= 0 && i < len(d.sun) {
		d.sun[i].sumMW += r.PVMW
		d.sun[i].n++
	}
	if r.PVMW > d.peakMW {
		d.peakMW, d.peakAt = r.PVMW, at
	}
	if d.lowAt.IsZero() || r.MinSoCPct < d.lowPct {
		d.lowPct, d.lowAt = r.MinSoCPct, at
	}
	d.goodAt, d.pvMW, d.socPct = at, r.PVMW, r.MinSoCPct
	d.charge = append(d.charge, chargeAt{at: at, pct: r.MinSoCPct})
	for len(d.charge) > 1 && at.Sub(d.charge[0].at) > _trendWindow {
		d.charge = d.charge[1:]
	}
	// The night's two lines, by the running page's conditions: the plan
	// saves for the night while the sun is above the fleet's lowest
	// draw, once a day, and the battery is ready when the rule ends.
	switch {
	case r.BudgetRule == _ruleNightSaving && r.PVMW > d.lowestMW && !d.saved:
		d.saving, d.saved = true, true
		event(at, fmt.Sprintf("Saving for the night. Battery at %s%%", trim(r.MinSoCPct, 0)))
	case d.saving && r.BudgetRule != _ruleNightSaving:
		d.saving = false
		event(at, "Battery ready for the night")
	}
	switch {
	case r.PVMW > 0:
		if !d.darkSince.IsZero() && at.Sub(d.darkSince) >= _nightMin {
			event(at, "Sun up")
		}
		d.darkSince = time.Time{}
	case d.darkSince.IsZero():
		d.darkSince = at
	}
}

// solarView is a solar site's day so far as the Live page draws it.
type solarView struct {
	// Sun is the solar power in each minute that has a reading, in
	// watts, and Nights the stretches without sun, each from one minute
	// of the day to another.
	Sun    []minutePower
	Nights [][2]int
	// HasReading is false before the day's first good reading. PVW and
	// SoCPct are that reading's, taken at ReadAt on the site's clock.
	HasReading bool
	PVW        float64
	SoCPct     float64
	ReadAt     string
	// PeakW is the day's highest solar power, at PeakAt.
	PeakW  float64
	PeakAt string
	// Trend says where the charge is going. LowPct is the day's lowest
	// charge, at LowAt.
	Trend  string
	LowPct float64
	LowAt  string
	// FellAt is when the day's readings stopped, if they have not come
	// back. Empty otherwise.
	FellAt string
}

func (d *solarDay) view(zone *time.Location) *solarView {
	clock := func(t time.Time) string { return t.In(zone).Format("15:04") }
	v := &solarView{}
	start, last := -1, -1
	night := func() {
		if start >= 0 && time.Duration(last+1-start)*time.Minute >= _nightMin {
			v.Nights = append(v.Nights, [2]int{start, last + 1})
		}
		start = -1
	}
	for i, m := range d.sun {
		if m.n == 0 {
			continue
		}
		v.Sun = append(v.Sun, minutePower{Minute: i, W: float64(m.sumMW) / float64(m.n) / 1000})
		switch {
		case m.sumMW > 0:
			night()
		case start >= 0 && i-last <= _nightGap:
			last = i
		default:
			night()
			start, last = i, i
		}
	}
	night()
	if d.noReading {
		v.FellAt = clock(d.fellAt)
	}
	if d.goodAt.IsZero() {
		return v
	}
	v.HasReading = true
	v.PVW, v.SoCPct, v.ReadAt = float64(d.pvMW)/1000, d.socPct, clock(d.goodAt)
	v.PeakW, v.LowPct, v.LowAt = float64(d.peakMW)/1000, d.lowPct, clock(d.lowAt)
	if d.peakMW > 0 {
		v.PeakAt = clock(d.peakAt)
	}
	from, to := d.charge[0], d.charge[len(d.charge)-1]
	switch hours := to.at.Sub(from.at).Hours(); {
	case to.pct >= _fullPct:
		v.Trend = "Full"
	case hours > 0:
		v.Trend = trendOf((to.pct - from.pct) / hours)
	}
	return v
}

// solar lays a solar site's day over the Live page: its figures, its
// chart, the line beside the title and the bar with no reading.
func (view *livePage) solar(f fleet, day dayView, now time.Time, ctl liveControl, recommend bool) {
	sv := day.Solar
	stale := !ctl.Up || ctl.Says.Stale
	view.Source = ""
	view.Stale = stale
	switch {
	case stale:
		view.Updated = "No reading"
	case ctl.Says.LastReadAt.IsZero():
		view.Updated = "Updated now"
	default:
		view.Updated = "Updated " + ageText(now.Sub(ctl.Says.LastReadAt)) + " ago"
	}
	if ctl.Up && ctl.Says.Stale {
		view.NoReading = newReadingBar(ctl, now, !recommend)
	}

	sun := liveFigure{Label: "Solar", Value: "–", Note: "No reading today"}
	battery := liveFigure{Label: "Battery", Value: "–", Note: "No reading today"}
	lowest := liveFigure{Label: "Lowest battery", Value: "–", Note: "No reading today"}
	if sv.HasReading {
		sun.Value, sun.Note = kw(sv.PVW), ""
		if sv.PeakAt != "" {
			sun.Note = fmt.Sprintf("Peak today %s at %s", kw(sv.PeakW), sv.PeakAt)
		}
		battery.Value, battery.Note = fmt.Sprintf("%.0f%%", sv.SoCPct), sv.Trend
		lowest.Value, lowest.Note = fmt.Sprintf("%.0f%%", sv.LowPct), "Today, at "+sv.LowAt
		if stale {
			sun.Grey, battery.Grey = true, true
			sun.Note = "Last reading " + sv.ReadAt
			battery.Note = sun.Note
		}
	}
	power := view.Figures[1]
	if stale && !recommend {
		power.Note = "Safe limit"
		if mw, one := f.safeLimitMW(ctl.SafeMW); one {
			power.Note = fmt.Sprintf("Safe limit, %s per GPU", watts(mw))
		}
		view.Note = "Every GPU at its safe limit"
	}
	view.Figures = []liveFigure{sun, battery, power, lowest}
	view.Plot, view.Legend = solarPlot(day, f, now, stale)
}

// safeLimitMW is the safe limit of the fleet's GPUs, and whether they
// all have the same one. siteMW is the site's safe limit, zero for each
// GPU's own.
func (f fleet) safeLimitMW(siteMW int64) (mw int64, one bool) {
	for i, g := range f.each() {
		safe := g.SafeMW
		if safe == 0 {
			safe = g.MinMW
		}
		if siteMW > 0 {
			safe = min(max(siteMW, g.MinMW), g.MaxMW)
		}
		switch {
		case i == 0:
			mw, one = safe, true
		case safe != mw:
			return 0, false
		}
	}
	return mw, one
}

// ageText writes how long ago something was: "20 s", "3 min", "2 h".
func ageText(d time.Duration) string {
	switch d = max(d, 0); {
	case d < 2*time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < 2*time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	default:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
}

// newReadingBar is the bar for the read that last failed. safe adds that
// every GPU is at its safe limit: without limits set none is.
func newReadingBar(ctl liveControl, now time.Time, safe bool) *readingBar {
	says := ctl.Says
	word, detail, _ := strings.Cut(says.LastReadError, ":")
	bar := &readingBar{Text: "No reading."}
	if ctl.EvccLink != "" {
		bar.Button, bar.URL = "Open evcc", ctl.EvccLink
	}
	switch word {
	case _wordEvccUnreachable:
		bar.Text = "No reading from evcc."
		if !says.LastReadAt.IsZero() {
			bar.Text = fmt.Sprintf("No reading from evcc for %s.", ageText(now.Sub(says.LastReadAt)))
		}
	case _wordEvccNotSet:
		bar.Text = "evcc is not connected."
	case _wordEvccStale:
		bar.Text = "evcc has no reading from the inverter."
	case _wordEvccDeviceFailed:
		bar.Text = "evcc could not start a device."
	case _wordEvccInterval:
		bar.Text = "evcc refreshes too slowly."
		if after, err := time.ParseDuration(says.Settings.SupplyStaleAfter); err == nil && says.Evcc.IntervalSeconds > 0 {
			bar.Text = fmt.Sprintf("evcc refreshes every %s s. WattPlane needs %s s or less.",
				trim(says.Evcc.IntervalSeconds, 1), trim(after.Seconds(), 1))
		}
	case _wordEvccNoSolar:
		bar.Text = "evcc reports no solar."
	case _wordEvccNoBattery:
		bar.Text = "evcc reports no battery."
	case _wordNumberMissing:
		bar.Text = "A number is not set."
		if name := _liveSolarFields[strings.TrimSpace(detail)]; name != "" {
			bar.Text = name + " is not set."
		}
		bar.Button, bar.URL = "Open Site", "/site"
	}
	if safe {
		bar.Text += " Every GPU is at its safe limit."
	}
	return bar
}

// solarPlot is the chart "Power today" of a solar site: the solar power
// and what the servers and their GPUs drew from the site's midnight to
// now, with the stretches without sun shaded, the dashed line of the
// GPUs at full power and a hairline at now. stale leaves the sun's dot
// out: its last number is not of now.
func solarPlot(day dayView, f fleet, now time.Time, stale bool) (plot, []legendItem) {
	sv := day.Solar
	legend := []legendItem{{Name: "GPUs", Colour: _colourGPUs}, {Name: "Solar", Colour: _colourSun}}
	baseW, fullW := float64(f.BaseMW)/1000, float64(f.FullDrawMW())/1000
	highest := math.Max(fullW, sv.PeakW)
	for _, m := range day.Minutes {
		highest = math.Max(highest, baseW+m.W)
	}
	sc := newScale(highest)
	p := plot{Height: 280, YLabels: sc.labels(func(v float64) string { return kw(v) }), Spread: true, top: sc.Top}
	for h := 0; h <= 24; h += 3 {
		p.Axis = append(p.Axis, axisLabel{Text: fmt.Sprintf("%02d:00", h), At: round1(float64(h) / 24 * 100)})
	}
	minutes := float64(24 * 60)
	for _, n := range sv.Nights {
		b := plotBand{band: band{Left: round2(float64(n[0]) / minutes * 100), Width: round2(float64(n[1]-n[0]) / minutes * 100)}}
		if n[1]-n[0] >= 60 {
			b.Name = "Night"
		}
		p.Bands = append(p.Bands, b)
	}
	if fullW > 0 {
		at := round1((1 - fullW/sc.Top) * 100)
		p.Limits = []plotLimit{{Y: round1(sc.y(fullW)), At: at, Label: "GPUs at full power " + kw(fullW), Below: at < 10}}
	}
	nowMin := float64(now.Hour()*60+now.Minute()) + float64(now.Second())/60
	left := round2(nowMin / minutes * 100)
	p.Now = &plotNow{Left: left, Label: now.Format("15:04"), LabelRight: left <= 80}
	p.Description = "Solar power and GPU power so far today: no reading yet."
	if len(day.Minutes) == 0 && len(sv.Sun) == 0 {
		return p, legend
	}

	x := func(m minutePower) float64 { return (float64(m.Minute) + 0.5) / minutes * _chartW }
	sunLine, sunArea := minutePaths(sv.Sun, x, func(m minutePower) float64 { return sc.y(m.W) })
	gpuLine, gpuArea := minutePaths(day.Minutes, x, func(m minutePower) float64 { return sc.y(baseW + m.W) })
	p.Series = []plotSeries{
		{Colour: _colourSun, Line: sunLine, Area: sunArea},
		{Colour: _colourGPUs, Line: gpuLine, Area: gpuArea},
	}
	if n := len(sv.Sun); n > 0 && !stale {
		p.Now.Dots = append(p.Now.Dots, plotMarker{Left: left, Top: *fromTop(sv.Sun[n-1].W, sc.Top), Colour: _colourSun})
	}
	if n := len(day.Minutes); n > 0 {
		p.Now.Dots = append(p.Now.Dots, plotMarker{Left: left, Top: *fromTop(baseW+day.Minutes[n-1].W, sc.Top), Colour: _colourGPUs})
	}

	// The pointer goes by the minutes of the GPUs, with the sun's power
	// in the same minute where it has one.
	sunAt := make(map[int]float64, len(sv.Sun))
	for _, m := range sv.Sun {
		sunAt[m.Minute] = m.W
	}
	out := readout{Rows: []readoutRow{{Name: "GPUs", Colour: _colourGPUs}, {Name: "Solar", Colour: _colourSun}}}
	thin := max(len(day.Minutes)/_hoverPoints, 1)
	for i, m := range day.Minutes {
		if i%thin != 0 && i != len(day.Minutes)-1 {
			continue
		}
		pt := readoutPoint{
			X: math.Round(x(m)/_chartW*1e4) / 1e4, T: fmt.Sprintf("%02d:%02d", m.Minute/60, m.Minute%60),
			V: []string{kw(baseW + m.W), "–"},
			Y: []*float64{fromTop(baseW+m.W, sc.Top), nil},
		}
		if w, ok := sunAt[m.Minute]; ok {
			pt.V[1], pt.Y[1] = kw(w), fromTop(w, sc.Top)
		}
		out.Points = append(out.Points, pt)
	}
	p.Readout = out.String()
	p.Description = "Solar power and GPU power so far today"
	if sv.FellAt != "" {
		p.Description += ". The GPUs fell to their safe limit at " + sv.FellAt
	}
	return p, legend
}

// minutePaths writes the line through the minutes of a day and the same
// closed along the chart's foot. A minute with no reading breaks both,
// and one minute alone is a short stroke.
func minutePaths(all []minutePower, x, y func(minutePower) float64) (line, area string) {
	var l, a strings.Builder
	for i := 0; i < len(all); {
		j := i
		for j+1 < len(all) && all[j+1].Minute == all[j].Minute+1 {
			j++
		}
		piece := all[i : j+1]
		first, last := piece[0], piece[len(piece)-1]
		path := lineOf(piece, x, y)
		l.WriteString(path)
		if len(piece) == 1 {
			fmt.Fprintf(&l, "L%s,%s", trim(x(first)+0.5, 1), trim(y(first), 1))
		}
		fmt.Fprintf(&a, "%sL%s,%sL%s,%sZ", path, trim(x(last), 1), trim(_chartH, 1), trim(x(first), 1), trim(_chartH, 1))
		i = j + 1
	}
	return l.String(), a.String()
}
