// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"encoding/json"
)

// One graph, for every page that draws one. The template "plot" draws a
// plot by the rules of docs/console.md: each series a line with a fill
// of its colour under it, hairlines at round values, a limit as a dashed
// line named at its end, markers as dots, and a readout that static/
// plot.js moves with the pointer or the arrow keys.

// The colours of a graph. Nothing else in a graph is red than power over
// a limit, and downtime.
const (
	_colourGPUs     = "#3366FF"
	_colourChargers = "#C8841E"
	_colourSun      = "#C8841E"
	_colourOver     = "#D13F37"
)

// plot is one graph.
type plot struct {
	// top is the value at the plot's top edge, where the code that built
	// the plot kept it: capLine places a line by it.
	top float64
	// Description says what the graph shows, for a screen reader.
	Description string
	// Height is the plot's height on the page, in pixels.
	Height int
	// YLabels are the labels of the one vertical scale, each with a
	// hairline across the plot, and Axis the labels under it. Spread is
	// true when those are spread evenly, false when each has its place.
	YLabels []axisLabel
	Axis    []axisLabel
	Spread  bool
	// Bands are stretches of time behind the plot.
	Bands []plotBand
	// Series are the lines, drawn in this order.
	Series []plotSeries
	// Over is the area of power above a limit, filled red. OverSoft
	// fills it lightly, under the line: power that is over the limit for
	// as long as nothing is set.
	Over     string
	OverSoft bool
	// Limits are the dashed lines, and Caps the dotted pieces of line at
	// what an external cap left for the GPUs.
	Limits []plotLimit
	Caps   []budgetBand
	// Markers are dots on the plot.
	Markers []plotMarker
	// Now is the site's time of a replay in progress. Nil without one.
	Now *plotNow
	// Readout is what the pointer shows, as JSON. Empty with none.
	Readout string
}

// plotBand is a stretch of time behind a plot, in percent of its width.
// Cap marks one of an external cap, drawn in the good colours.
type plotBand struct {
	band
	Name string
	Cap  bool
}

// plotSeries is one line of a plot, in the plot's 1000 by 240 units.
type plotSeries struct {
	Colour string
	// Line is the line's path and Area the same path closed along what
	// it stands on. A series with no Area has no fill.
	Line, Area string
	// Dotted draws the line dotted and thin: what lies ahead.
	Dotted bool
}

// plotLimit is a limit or a target: a dashed line across the whole plot,
// named at its end with its number.
type plotLimit struct {
	// Y is its height in the plot's 240 units and At the same in percent
	// from the top.
	Y, At float64
	Label string
	// Below puts the name under the line: for a line at the plot's top.
	// Left names it at the line's start.
	Below, Left bool
}

// plotMarker is a dot on a plot, placed in percent, with a label beside
// it when it has one.
type plotMarker struct {
	Left, Top float64
	Colour    string
	Label     string
}

// plotNow is the site's time of a replay in progress: a hairline with
// the time, and a dot on each series.
type plotNow struct {
	Left  float64
	Label string
	// LabelRight puts the label to the right of the line.
	LabelRight bool
	Dots       []plotMarker
}

// readout is what the pointer shows on a plot: the series it names and
// the readings it snaps to.
type readout struct {
	Rows   []readoutRow   `json:"rows"`
	Points []readoutPoint `json:"points"`
}

// readoutRow is one series of a readout: its name and the colour of the
// short stroke that keys it.
type readoutRow struct {
	Name   string `json:"name"`
	Colour string `json:"colour"`
}

// readoutPoint is one reading: its place along the plot from 0 to 1, its
// time, each series' value as written, and each series' height in
// percent from the top, null for a series this plot does not draw.
type readoutPoint struct {
	X float64    `json:"x"`
	T string     `json:"t"`
	V []string   `json:"v"`
	Y []*float64 `json:"y"`
}

// String writes the readout as the page carries it.
func (r readout) String() string {
	if len(r.Points) == 0 {
		return ""
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	return string(raw)
}

// fromTop is a value's height on a plot in percent from the top.
func fromTop(v, top float64) *float64 {
	y := 100.0
	if top > 0 {
		y = round1((1 - min(max(v/top, 0), 1)) * 100)
	}
	return &y
}

// legendItem is one entry of a graph's legend: a small square for a
// filled series, a dotted stroke for a dotted line, a dashed one for a
// limit.
type legendItem struct {
	Name, Colour string
	// Kind is "", "dotted" or "dashed".
	Kind string
}

// capLine adds the dashed line of an external cap of capW watts, named
// at its start so that it stays clear of the limit's name at the end.
func (p *plot) capLine(capW float64) {
	if p.top <= 0 || capW <= 0 || capW > p.top {
		return
	}
	at := round1((1 - capW/p.top) * 100)
	p.Limits = append(p.Limits, plotLimit{Y: round1(_chartH * (1 - capW/p.top)), At: at, Label: "External cap " + kw(capW), Left: true})
}
