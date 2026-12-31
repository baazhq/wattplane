// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/decision"
	"github.com/baazhq/wattplane/internal/report"
)

// A real site: one whose site.source is "live". It follows the site's
// power as it is now, has no replays, and stays the open site until it is
// deleted. Its first page is Live.

// The setting that says what a site follows, and its two values. The
// inventory manager stores it when the site is made. A site with none
// stored is a simulated one.
const (
	_keySiteSource    = "site.source"
	_sourceSimulation = "simulation"
	_sourceLive       = "live"
)

// The tags of the side menu's box, which follow the open site.
const (
	_tagSimSiteReal = "Simulated site, real GPUs"
	_tagLive        = "Live"
	_tagLiveSimGPUs = "Live site, simulated GPUs"
	_tagSwitch      = " (test switch)"
)

const (
	// _liveChunk is the most real time the Live page reads of the day's
	// rows in one read.
	_liveChunk = 30 * time.Minute
	// _liveEvents is the most events the Live page lists.
	_liveEvents = 10
	// _liveRows is the most GPUs the Live page lists.
	_liveRows = 8
	// _liveFirstRead is how long opening the Live page may spend on
	// reading the day so far.
	_liveFirstRead = 2 * time.Second
	// _idlePending is how long a GPU has to take the limit of a decision
	// about idle GPUs for the decision to be an event.
	_idlePending = 2 * time.Minute
)

// isLive reports whether the settings are a real site's.
func isLive(settings map[string]*inventoryv1.Setting) bool {
	return settings[_keySiteSource].GetValue() == _sourceLive
}

// siteTag is the tag in the side menu's box for the open site on these
// servers, and whether it is "Live", which is drawn in the good colours
// with a dot. Empty with no server, and with servers of both kinds.
func siteTag(f fleet, live bool) (tag string, good bool) {
	switch mode := f.Mode(); {
	case mode == _modeSimulation && live:
		return _tagLiveSimGPUs, false
	case mode == _modeSimulation:
		return _tagSimulation, false
	case mode != _modeReal:
		return "", false
	case live:
		tag, good = _tagLive, true
	default:
		tag = _tagSimSiteReal
	}
	if f.TestSwitch > 0 {
		tag += _tagSwitch
	}
	return tag, good
}

// onSimulated wraps the handler of a page a real site does not have:
// Replay, Results and the pages under them. On a real site it leads to
// Live.
func (s *Server) onSimulated(next func(http.ResponseWriter, *http.Request, session)) http.Handler {
	return s.inSite(func(w http.ResponseWriter, r *http.Request, sess session) {
		if settings, err := s.settings(r.Context()); err == nil && isLive(settings) {
			http.Redirect(w, r, sitePage(r, "/live"), http.StatusSeeOther)
			return
		}
		next(w, r, sess)
	})
}

// realDay is what the Live page keeps of the real site's day so far, so
// that a reload reads only the rows stored since the last one.
type realDay struct {
	// site is the site's id, start its midnight and zone its clock. from
	// is the first moment of the day that is the site's: its midnight,
	// or when the site was made on the day it was. What the controller
	// read before then was another site's.
	site        int64
	start, from time.Time
	zone        *time.Location
	// doneTo is the real time up to which the rows have been read, and
	// lastAt when the last reading counted was recorded. readAt is when
	// the rows were last read.
	doneTo, lastAt, readAt time.Time
	// decided is the id of the last decision looked at.
	decided int64
	// minutes holds, for each minute of the day, the sum of what the
	// GPUs drew at its readings and how many readings it has.
	minutes [24 * 60]struct {
		sumMW int64
		n     int32
	}
	// overshoots counts the times the site went over its limit today,
	// over is true while it is, since overSince.
	overshoots int
	over       bool
	overSince  time.Time
	// firm and flexible are the lowest limit of each class as the events
	// last named them, and full whether every GPU was at its highest
	// limit. known is false before the day's first reading. prevFirm and
	// prevFlexible are those of the reading before.
	firm, flexible         float64
	full, known            bool
	prevFirm, prevFlexible float64
	// idle is the last decision about each idle GPU that became an
	// event, by GPU: its reason. pending is the decisions that wait for
	// the GPU to take their limit, and released the GPUs that gave their
	// power up.
	idle     map[string]string
	pending  map[string]report.Decision
	released map[string]bool
	// capID is the budget from outside whose event the day has: the one
	// that last lowered the limit. Zero with none.
	capID int64
	// solar is true on a site of solar and batteries, whose day is kept
	// in solarDay too.
	solar bool
	solarDay
	// events is the day's events, oldest first, the newest _liveEvents.
	events []moment
}

// add counts the readings of one read: points, with their decisions.
// baseMW is what the servers draw without their GPUs, highest each GPU's
// highest limit and names what the events call a GPU with no pod.
//
// staleAfter is the age from which the site controller calls a reading
// too old: on a solar site the day's events say when that began.
// safe is true when limits are actually being set on the GPUs.
func (d *realDay) add(points []report.Point, decisions []report.Decision, baseMW int64, highest map[string]int64, names map[string]string, staleAfter time.Duration, safe bool) {
	event := func(at time.Time, title string) {
		d.events = append(d.events, moment{Time: at.In(d.zone).Format("15:04"), Title: title, at: at})
	}
	sort.SliceStable(decisions, func(i, j int) bool { return decisions[i].ID < decisions[j].ID })
	next := 0
	for _, p := range points {
		r := p.Reading
		if !r.RecordedAt.After(d.lastAt) {
			continue
		}
		d.lastAt = r.RecordedAt
		at := r.ReadAt
		if at.Before(d.from) {
			continue
		}
		if d.solar {
			d.addSolar(r, at, staleAfter, safe, event)
		}
		if len(p.GPUs) == 0 {
			continue
		}
		if i := int(at.Sub(d.start) / time.Minute); i >= 0 && i < len(d.minutes) {
			d.minutes[i].sumMW += p.GPUPowerMW()
			d.minutes[i].n++
		}

		// The decisions about idle GPUs made up to this reading wait for
		// the GPU to take their limit: in Recommend only it never does.
		for ; next < len(decisions) && !decisions[next].DecidedAt.After(r.RecordedAt); next++ {
			dec := decisions[next]
			if dec.ID <= d.decided {
				continue
			}
			d.decided = dec.ID
			if dec.Reason == decision.ReasonIdleRelease || dec.Reason == decision.ReasonIdleWake {
				d.pending[dec.GPU] = dec
			}
		}
		for _, sm := range p.GPUs {
			dec, ok := d.pending[sm.GPU]
			switch {
			case !ok:
				continue
			case at.Sub(dec.DecidedAt) > _idlePending:
				delete(d.pending, sm.GPU)
				continue
			case sm.EnforcedLimitMW != dec.NewLimitMW:
				continue
			}
			delete(d.pending, sm.GPU)
			if d.idle[sm.GPU] == dec.Reason {
				continue
			}
			d.idle[sm.GPU] = dec.Reason
			name := sm.PodName
			if name == "" {
				name = names[sm.GPU]
			}
			if name == "" {
				name = "A GPU"
			}
			if dec.Reason == decision.ReasonIdleWake {
				delete(d.released, sm.GPU)
				event(dec.DecidedAt, fmt.Sprintf("%s working again. Back to %s", name, watts(dec.NewLimitMW)))
			} else {
				d.released[sm.GPU] = true
				event(dec.DecidedAt, fmt.Sprintf("%s idle. Lowered to %s", name, watts(dec.NewLimitMW)))
			}
		}

		// A budget from outside that lowers the limit, in the running
		// page's words: once when it starts to, and once when it ends.
		switch {
		case r.OutsideBudgetID != nil && r.OutsideBudgetMW != nil && r.BudgetRule == _ruleOutside && *r.OutsideBudgetID != d.capID:
			d.capID = *r.OutsideBudgetID
			event(at, fmt.Sprintf("External cap of %s arrived", wattsLong(*r.OutsideBudgetMW)))
		case d.capID != 0 && (r.OutsideBudgetID == nil || *r.OutsideBudgetID != d.capID):
			d.capID = 0
			event(at, "External cap ended")
		}

		// Over the limit: the servers and the limits the GPUs enforce,
		// as a replay's result counts it.
		over := false
		if r.ConnectionLimitMW != nil && *r.ConnectionLimitMW > 0 {
			var enforced int64
			for _, sm := range p.GPUs {
				enforced += sm.EnforcedLimitMW
			}
			over = baseMW+enforced > *r.ConnectionLimitMW
		}
		switch {
		case over && !d.over:
			d.overshoots++
			d.overSince = at
		case !over && d.over:
			event(at, "Under the limit again after "+wallText(at.Sub(d.overSince)))
		}
		d.over = over

		// The limits of each class, once they stand for two readings. A
		// GPU that gave its power up is named by its own event.
		var (
			firm, flexible       float64
			hasFirm, hasFlexible bool
			full                 = true
			fullMW               = baseMW
		)
		for _, sm := range p.GPUs {
			fullMW += highest[sm.GPU]
			if d.released[sm.GPU] {
				continue
			}
			w := float64(sm.EnforcedLimitMW) / 1000
			if top, ok := highest[sm.GPU]; ok && sm.EnforcedLimitMW < top {
				full = false
			}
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
		if !d.known {
			d.firm, d.flexible, d.full, d.known = firm, flexible, full, true
			d.prevFirm, d.prevFlexible = firm, flexible
			continue
		}
		stands := firm == d.prevFirm && flexible == d.prevFlexible
		d.prevFirm, d.prevFlexible = firm, flexible
		if !stands {
			continue
		}
		switch {
		case d.noReading:
			// The day already says that every GPU went to its safe limit.
		case full && !d.full && d.solar && r.Error == "" && r.PVMW >= fullMW:
			event(at, "Sun covers the GPUs. Back to full power")
		case full && !d.full:
			event(at, "GPUs back to full power")
		case !full:
			if hasFlexible && flexible != d.flexible {
				event(at, fmt.Sprintf("Flexible GPUs %s to %s", turned(flexible, d.flexible), watts(int64(flexible*1000))))
			}
			if hasFirm && firm != d.firm {
				event(at, fmt.Sprintf("Firm GPUs %s to %s", turned(firm, d.firm), watts(int64(firm*1000))))
			}
		}
		d.firm, d.flexible, d.full = firm, flexible, full
	}
	sort.SliceStable(d.events, func(i, j int) bool { return d.events[i].at.Before(d.events[j].at) })
	if n := len(d.events); n > _liveEvents {
		d.events = append([]moment(nil), d.events[n-_liveEvents:]...)
	}
}

// dayView is the day so far as the Live page draws it.
type dayView struct {
	// Minutes is what the GPUs drew in each minute that has a reading,
	// in watts, by the minute of the day.
	Minutes    []minutePower
	Overshoots int
	// Events is the day's events, newest first.
	Events []moment
	// Solar is the day of a site of solar and batteries. Nil on another.
	Solar *solarView
}

// minutePower is what the GPUs drew in one minute of the day, in watts.
type minutePower struct {
	Minute int
	W      float64
}

func (d *realDay) view() dayView {
	v := dayView{Overshoots: d.overshoots}
	for i, m := range d.minutes {
		if m.n > 0 {
			v.Minutes = append(v.Minutes, minutePower{Minute: i, W: float64(m.sumMW) / float64(m.n) / 1000})
		}
	}
	for i := len(d.events) - 1; i >= 0; i-- {
		v.Events = append(v.Events, d.events[i])
	}
	if d.solar {
		v.Solar = d.solarDay.view(d.zone)
	}
	return v
}

// readDay reads the rows of the real site's day that were stored since
// the last read, and returns the day so far. It reads at most one piece
// of _liveChunk at a time, and goes on until it has caught up or
// budget has passed: a console that starts in the afternoon fills the
// day over a few reloads, and from then on a reload reads the last
// seconds only.
func (s *Server) readDay(ctx context.Context, site int64, made time.Time, zone *time.Location, f fleet, solar bool, staleAfter, budget time.Duration, safe bool) dayView {
	s.dayMu.Lock()
	defer s.dayMu.Unlock()
	now := s.cfg.Now()
	local := now.In(zone)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, zone)
	d := s.liveDays[site]
	if d == nil || d.site != site || !d.start.Equal(start) || d.solar != solar {
		from := start
		if made.After(from) {
			from = made
		}
		d = &realDay{
			site: site, start: start, from: from, zone: zone, doneTo: from, solar: solar,
			idle: map[string]string{}, pending: map[string]report.Decision{}, released: map[string]bool{},
		}
		s.liveDays[site] = d
	}
	highest, names := map[string]int64{}, map[string]string{}
	for _, g := range f.each() {
		highest[g.UUID] = g.MaxMW
		names[g.UUID] = fmt.Sprintf("GPU %d on %s", g.Index, g.Server)
	}
	began := time.Now()
	// Rows are read again no sooner than a second after the last read:
	// the page and its reload ask at the same moment.
	for d.readAt.IsZero() || d.doneTo.Before(now) || now.Sub(d.readAt) >= time.Second {
		from := d.doneTo.Add(-_fetchOverlap)
		to := now.Add(time.Minute) // Every row so far, whatever the clocks say.
		caughtUp := true
		if end := d.doneTo.Add(_liveChunk); end.Before(now) {
			to, caughtUp = end, false
		}
		cctx, cancel := context.WithTimeout(ctx, 4*s.cfg.Timeout)
		run, err := report.Fetch(cctx, s.inv, from, to)
		cancel()
		if err != nil {
			s.cfg.Logger.Printf("console: read the day's rows: %v", err)
			break
		}
		// A solar site's day says when its readings stopped: it counts
		// the reads that failed too.
		points := report.Timeline(run)
		if solar {
			points = report.EveryRead(run)
		}
		d.lowestMW = f.LowestDrawMW()
		d.add(points, run.Decisions, f.BaseMW, highest, names, staleAfter, safe)
		d.readAt = now
		if caughtUp {
			d.doneTo = now
			break
		}
		d.doneTo = to
		if time.Since(began) > budget {
			break
		}
	}
	return d.view()
}

// livePage is what the Live page shows.
type livePage struct {
	// Bar is the GPUs page's bar while WattPlane only recommends. Nil
	// with limits set, and on simulated GPUs.
	Bar *limitsBar
	// Down is the red bar above the title while the site controller does
	// not answer. Empty when it does.
	Down string
	// When is the line under the title: the date and the site's time.
	When string
	// Source is where the numbers come from, such as "Fixed limit", and
	// "External cap" while one is in force: Capped then draws its dot in
	// the warning colour.
	Source  string
	Capped  bool
	Figures []liveFigure
	// Legend and Plot are the chart "Power today".
	Legend []legendItem
	Plot   plot
	// GPUs are the rows shown and Note the line beside their heading.
	// All is the link under them, such as "All 32 GPUs"; empty when
	// every GPU is shown.
	GPUs      []gpuNow
	Note, All string
	// Problem says that the GPUs could not be read. Empty when they were.
	Problem string
	Events  []moment
	// Updated is the line at the right of a solar site's title, such as
	// "Updated 2 s ago", and Stale draws it red. Empty on another site.
	Updated string
	Stale   bool
	// NoReading is the red bar above the title once a solar site's
	// reading is too old. Nil while it is not.
	NoReading *readingBar
}

// liveFigure is one of the Live page's figures. Bad draws its note in
// the bad colour, and Grey its value in the muted one: a number that is
// not of now.
type liveFigure struct {
	Label, Value, Note string
	Bad, Grey          bool
}

// controllerSays is what the Live page reads of the site controller's
// GET /status.
type controllerSays struct {
	Source string `json:"source"`
	// Stale is true once the last good reading is too old, or with none.
	// LastReadError is why the last read failed, empty when it did not,
	// and LastReadAt when the last good reading was taken.
	Stale         bool      `json:"stale"`
	LastReadError string    `json:"last_read_error"`
	LastReadAt    time.Time `json:"last_read_at"`
	Settings      struct {
		SiteTimeZone     string `json:"site_time_zone"`
		SupplyStaleAfter string `json:"supply_stale_after"`
	} `json:"settings"`
	// Evcc is what the controller last read of evcc.
	Evcc evccSays `json:"evcc"`
}

// siteClock asks the site controller for the clock the site's day is
// kept in. up is false when it does not answer: the clock is then the
// one it last named, or UTC.
func (s *Server) siteClock(ctx context.Context) (zone *time.Location, st controllerSays, up bool) {
	st, up = s.loopSays(ctx)
	id := siteIn(ctx)
	s.dayMu.Lock()
	defer s.dayMu.Unlock()
	if up {
		s.noteAnswer(id)
		if loc, err := time.LoadLocation(st.Settings.SiteTimeZone); err == nil && st.Settings.SiteTimeZone != "" {
			s.zones[id] = loc
		}
	}
	if s.zones[id] == nil {
		s.zones[id] = time.UTC
	}
	return s.zones[id], st, up
}

// liveView reads what the Live page shows of the real site open.
func (s *Server) liveView(ctx context.Context, site *inventoryv1.Site, settings map[string]*inventoryv1.Setting, budget time.Duration) *livePage {
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	zone, says, up := s.siteClock(ctx)
	st := siteOf(settings)
	solar := st.Place.Value == _placeSolar
	staleAfter, _ := time.ParseDuration(says.Settings.SupplyStaleAfter)
	var made time.Time
	if site.GetCreatedAt() != nil {
		made = site.GetCreatedAt().AsTime()
	}
	state := limitStateOf(f, settings)
	recommend := f.Mode() == _modeReal && state != _limitsSet
	day := s.readDay(ctx, site.GetId(), made, zone, f, solar, staleAfter, budget, !recommend)
	ctl := liveControl{
		Up: up, Says: says, EvccLink: s.evccOpenURL(settings[_keySiteEvccURL].GetValue()), SafeMW: siteSafeLimitMW(settings),
		DownText: s.downText(ctx), Cap: s.capNow(ctx),
	}
	view := newLivePage(st, f, state, day, s.cfg.Now().In(zone), ctl)
	if err != nil {
		view.Problem = "The inventory manager is not answering."
	}
	return view
}

// newLivePage builds the Live page of the site st on the servers f, at
// now on the site's clock. ctl is what the site controller says.
func newLivePage(st siteSettings, f fleet, state limitState, day dayView, now time.Time, ctl liveControl) *livePage {
	up := ctl.Up
	pl := st.Place
	// Only on real GPUs can nothing be set: simulated ones always take
	// the limits.
	recommend := f.Mode() == _modeReal && state != _limitsSet
	view := &livePage{
		When:   now.Format("Mon 2 Jan 2006, 15:04") + " at the site",
		Source: "Fixed limit",
		Note:   "Firm work keeps power first",
		Events: day.Events,
	}
	if recommend {
		view.Note = "Nothing is set yet"
		view.Bar = newLimitsBar(f, state)
		if view.Bar != nil && state == _limitsRecommended {
			view.Bar.Text += " " + f.wantsText()
		}
	}
	if !up {
		view.Down = ctl.DownText
		if view.Down == "" {
			view.Down = _controllerDownText
		}
		// A new site whose loop has not answered yet is starting.
		if !recommend && view.Down != _startingText {
			view.Down += " Every GPU is at its safe limit."
		}
	}
	// A cap in force: its figure, its line on the chart and the word at
	// the top right.
	var capW float64
	var capFigure *liveFigure
	if c := ctl.Cap; c != nil {
		capW = float64(c.GetBudgetMw()) / 1000
		capFigure = &liveFigure{
			Label: "External cap", Value: kw(capW),
			Note: "Until " + c.GetValidUntil().AsTime().In(now.Location()).Format("15:04") + ", from " + sourceText(c.GetSource()),
		}
		view.Source, view.Capped = "External cap", true
	}

	limitW := st.ConnectionLimitW
	drawW := float64(f.BaseMW+f.GPUDrawMW) / 1000
	limit := liveFigure{Label: pl.LimitName, Value: "Not set", Note: "Fixed"}
	if limitW > 0 {
		limit.Value = kw(limitW)
	}
	if pl.Breaker() && st.Amps > 0 && st.Volts > 0 && st.SharePct > 0 {
		limit.Note = breakerSum(st.Amps, st.Volts, st.SharePct, st.Supply)
	}
	power := liveFigure{Label: "GPU power", Value: kw(drawW)}
	if full := float64(f.FullDrawMW()) / 1000; full > 0 {
		power.Note = fmt.Sprintf("%.0f%% of full power", drawW/full*100)
	}
	third := liveFigure{Label: "Overshoots", Value: fmt.Sprintf("%d", day.Overshoots), Note: "Today"}
	if recommend {
		if over := drawW - limitW; limitW > 0 && over >= 50 {
			power.Note, power.Bad = fmt.Sprintf("%s over %s", kw(over), pl.limit), true
		}
		third = wantsFigure(f)
	}
	view.Figures = []liveFigure{limit, power, third}
	if capFigure != nil {
		view.Figures = []liveFigure{limit, *capFigure, power, third}
	}

	view.GPUs, view.All = liveRows(f)
	if day.Solar != nil {
		view.solar(f, day, now, ctl, recommend)
		if capFigure != nil {
			// Before "GPU power", as on a site with a fixed limit.
			for i, fig := range view.Figures {
				if fig.Label == power.Label {
					view.Figures = append(view.Figures[:i:i], append([]liveFigure{*capFigure}, view.Figures[i:]...)...)
					break
				}
			}
			view.Plot.capLine(capW)
		}
		return view
	}
	view.Plot, view.Legend = livePlot(day, pl, limitW, float64(f.BaseMW)/1000, now, recommend)
	if capFigure != nil {
		view.Plot.capLine(capW)
	}
	return view
}

// wantsFigure is the third figure in Recommend only: the power the
// limits WattPlane wants would give, and the limit it wants on the class
// it lowers first.
func wantsFigure(f fleet) liveFigure {
	var (
		wantMW               = f.BaseMW
		firm, flexible       int64
		hasFirm, hasFlexible bool
	)
	for _, g := range f.each() {
		mw := g.LimitMW
		if g.WantMW > 0 {
			mw = g.WantMW
		}
		wantMW += mw
		if g.Firm {
			if !hasFirm || mw < firm {
				firm, hasFirm = mw, true
			}
			continue
		}
		if !hasFlexible || mw < flexible {
			flexible, hasFlexible = mw, true
		}
	}
	out := liveFigure{Label: "WattPlane wants", Value: kw(float64(wantMW) / 1000)}
	switch {
	case hasFlexible:
		out.Note = "Flexible GPUs at " + watts(flexible)
	case hasFirm:
		out.Note = "Firm GPUs at " + watts(firm)
	}
	return out
}

// liveRows are the GPUs the Live page lists, as the running page's rows:
// every GPU up to eight, and of more than eight the first four of each
// class when both are there. all is the link to the rest, empty when
// every GPU is listed.
func liveRows(f fleet) (rows []gpuNow, all string) {
	var firm, flexible []gpuNow
	for _, g := range f.each() {
		row := gpuNow{Name: fmt.Sprintf("%s, GPU %d", g.Server, g.Index), Firm: g.Firm, Limit: "–"}
		if _, pod, ok := strings.Cut(g.Work, "/"); ok && pod != "" {
			row.Name = pod
		}
		if g.HasSample {
			row.Limit, row.Share = g.Limit, g.SharePct()
		}
		if g.Firm {
			firm = append(firm, row)
		} else {
			flexible = append(flexible, row)
		}
	}
	n := len(firm) + len(flexible)
	if n <= _liveRows {
		return append(firm, flexible...), ""
	}
	half := _liveRows / 2
	nFlexible := min(len(flexible), half)
	// A class with fewer than four leaves its rows to the other.
	nFirm := min(len(firm), _liveRows-nFlexible)
	nFlexible = min(len(flexible), _liveRows-nFirm)
	return append(firm[:nFirm:nFirm], flexible[:nFlexible]...), fmt.Sprintf("All %d GPUs", n)
}

// livePlot is the chart "Power today": what the servers and their GPUs
// drew from the site's midnight to now, one point for a minute at most,
// under the dashed limit, with a hairline at now. In Recommend only what
// is above the limit is filled red.
func livePlot(day dayView, pl place, limitW, baseW float64, now time.Time, recommend bool) (plot, []legendItem) {
	legend := []legendItem{{Name: "GPUs", Colour: _colourGPUs}}
	highest := limitW
	for _, m := range day.Minutes {
		highest = math.Max(highest, baseW+m.W)
	}
	sc := newScale(highest)
	p := plot{Height: 280, YLabels: sc.labels(func(v float64) string { return kw(v) }), Spread: true, top: sc.Top}
	for h := 0; h <= 24; h += 3 {
		p.Axis = append(p.Axis, axisLabel{Text: fmt.Sprintf("%02d:00", h), At: round1(float64(h) / 24 * 100)})
	}
	p.Description = "GPU power so far today: no reading yet."
	if limitW > 0 {
		at := round1((1 - limitW/sc.Top) * 100)
		p.Limits = []plotLimit{{Y: round1(sc.y(limitW)), At: at, Label: pl.LimitName + " " + kw(limitW), Below: at < 10}}
	}
	minutes := float64(24 * 60)
	nowMin := float64(now.Hour()*60+now.Minute()) + float64(now.Second())/60
	left := round2(nowMin / minutes * 100)
	p.Now = &plotNow{Left: left, Label: now.Format("15:04"), LabelRight: left <= 80}
	if len(day.Minutes) == 0 {
		return p, legend
	}

	// A minute with no reading breaks the line: the console was not
	// told what the GPUs drew then.
	x := func(m minutePower) float64 { return (float64(m.Minute) + 0.5) / minutes * _chartW }
	var line, area, over strings.Builder
	isOver := false
	yLimit := sc.y(limitW)
	for i := 0; i < len(day.Minutes); {
		j := i
		for j+1 < len(day.Minutes) && day.Minutes[j+1].Minute == day.Minutes[j].Minute+1 {
			j++
		}
		piece := day.Minutes[i : j+1]
		first, last := piece[0], piece[len(piece)-1]
		var top strings.Builder
		for k, m := range piece {
			cmd := "L"
			if k == 0 {
				cmd = "M"
			}
			y := sc.y(baseW + m.W)
			fmt.Fprintf(&line, "%s%s,%s", cmd, trim(x(m), 1), trim(y, 1))
			fmt.Fprintf(&top, "%s%s,%s", cmd, trim(x(m), 1), trim(math.Min(y, yLimit), 1))
			if limitW > 0 && baseW+m.W > limitW {
				isOver = true
			}
		}
		if len(piece) == 1 {
			// One minute alone is a short stroke.
			fmt.Fprintf(&line, "L%s,%s", trim(x(first)+0.5, 1), trim(sc.y(baseW+first.W), 1))
		}
		fmt.Fprintf(&area, "%sL%s,%sL%s,%sZ", lineOf(piece, x, func(m minutePower) float64 { return sc.y(baseW + m.W) }),
			trim(x(last), 1), trim(_chartH, 1), trim(x(first), 1), trim(_chartH, 1))
		if limitW > 0 {
			fmt.Fprintf(&over, "%sL%s,%sL%s,%sZ", top.String(), trim(x(last), 1), trim(yLimit, 1), trim(x(first), 1), trim(yLimit, 1))
		}
		i = j + 1
	}
	p.Series = []plotSeries{{Colour: _colourGPUs, Line: line.String(), Area: area.String()}}
	if recommend && isOver {
		p.Over, p.OverSoft = over.String(), true
		legend = append(legend, legendItem{Name: "Over " + pl.limitNoun, Colour: _colourOver})
	}
	last := day.Minutes[len(day.Minutes)-1]
	p.Now.Dots = []plotMarker{{Left: left, Top: *fromTop(baseW+last.W, sc.Top), Colour: _colourGPUs}}

	out := readout{Rows: []readoutRow{{Name: "GPUs", Colour: _colourGPUs}}}
	thin := max(len(day.Minutes)/_hoverPoints, 1)
	for i, m := range day.Minutes {
		if i%thin != 0 && i != len(day.Minutes)-1 {
			continue
		}
		out.Points = append(out.Points, readoutPoint{
			X: math.Round(x(m)/_chartW*1e4) / 1e4, T: fmt.Sprintf("%02d:%02d", m.Minute/60, m.Minute%60),
			V: []string{kw(baseW + m.W)},
			Y: []*float64{fromTop(baseW+m.W, sc.Top)},
		})
	}
	p.Readout = out.String()
	p.Description = "GPU power so far today."
	if limitW > 0 {
		side := "under"
		if isOver {
			side = "above"
		}
		p.Description = fmt.Sprintf("GPU power so far today, %s %s's %s", side, pl.source, kw(limitW))
	}
	return p, legend
}

// lineOf writes the path through a piece of the day's minutes.
func lineOf(piece []minutePower, x, y func(minutePower) float64) string {
	var b strings.Builder
	for k, m := range piece {
		cmd := "L"
		if k == 0 {
			cmd = "M"
		}
		fmt.Fprintf(&b, "%s%s,%s", cmd, trim(x(m), 1), trim(y(m), 1))
	}
	return b.String()
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request, sess session) {
	f, err := s.fleet(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	p := s.newPage(r, sess, "live", "Live", &f)
	if p.settings != nil && !isLive(p.settings) {
		// A simulated site has Replay in its place.
		http.Redirect(w, r, "/replay", http.StatusSeeOther)
		return
	}
	if p.settings == nil {
		p.Problem = "The inventory manager did not answer, so the site cannot be shown. Reload the page to try again."
		s.render(w, r, http.StatusBadGateway, s.pages["live"], "layout", p)
		return
	}
	_, open, err := s.sites(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
	}
	p.Live = s.liveView(r.Context(), open, p.settings, _liveFirstRead)
	s.render(w, r, http.StatusOK, s.pages["live"], "layout", p)
}

// handleLiveLive serves the part of the Live page that reloads. When the
// open site is no real site any more it answers 204, and the page leaves.
func (s *Server) handleLiveLive(w http.ResponseWriter, r *http.Request, sess session) {
	settings, err := s.settings(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list settings: %v", err)
		http.Error(w, "The inventory manager did not answer.", http.StatusBadGateway)
		return
	}
	_, open, err := s.sites(r.Context())
	if err != nil || open == nil || !isLive(settings) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	p := page{DocsURL: docsIndexURL(s.cfg.DocsURL), Shell: shell{Token: s.auth.token(sess), SourceURL: s.cfg.SourceURL}}
	p.Live = s.liveView(r.Context(), open, settings, 0)
	s.render(w, r, http.StatusOK, s.pages["live"], "live", p)
}
