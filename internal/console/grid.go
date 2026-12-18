package console

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

// A site on a grid connection: its pages. Such a site has a connection
// limit in place of sun and a battery, so its Replay, Running and Result
// pages show the connection, the other load on it and what that leaves
// for the servers and their GPUs.

const (
	// _gridTrace is the trace a grid run keeps when it replays no file:
	// the day on which nothing else draws on the connection.
	_gridTrace = "no-other-load"
	// _gridTitle is the name that day is shown by.
	_gridTitle = "Nothing else on the connection"
	// _settleFor is the longest a grid run waits for the GPUs to come
	// under the connection limit before it starts, and _settlePoll how
	// often it looks.
	_settleFor  = 15 * time.Second
	_settlePoll = 500 * time.Millisecond
	// _gridDayLine is the Replay page's line about that day.
	_gridDayLine = "This day has nothing else on the connection: the other load is 0 W from start to end, so the connection limit is all there is to share between the servers and their GPUs."
	// _limitMissing says why every GPU is at its safe limit on a grid
	// site with no connection limit.
	_limitMissing = "No connection limit is stored for this site, so WattPlane cannot tell what the connection may carry and holds every GPU at its safe limit. Set the connection limit in Settings."
)

// The names the pages show a site's kind by.
const (
	_kindSolarName = "Solar and battery"
	_kindGridName  = "Grid connection"
)

// isGrid reports whether a run was on a grid connection.
func isGrid(run *inventoryv1.Run) bool { return run.GetSite().GetKind() == _kindGrid }

// kindName is the name of the kind of site a run was on.
func kindName(run *inventoryv1.Run) string {
	if isGrid(run) {
		return _kindGridName
	}
	return _kindSolarName
}

// playsRun reports whether the simulator's replay is the run's.
func playsRun(st simState, run *inventoryv1.Run) bool {
	if !isGrid(run) {
		return st.Trace.Name == run.GetTrace()
	}
	// The day with nothing else on the connection has no file name.
	return st.Kind == _kindGrid && (st.Trace.Name == run.GetTrace() || (run.GetTrace() == _gridTrace && st.Trace.Name == ""))
}

// gridDay is the day a grid run with no trace plays, as the pages need it
// to write times: the date of at on a UTC clock, as the simulator plays
// it. It has no sun, so it has no nights.
func gridDay(at time.Time) day {
	at = at.UTC()
	return day{
		File: _gridTrace, Name: _gridTitle, Days: 1, StepSeconds: _daySeconds,
		Date: time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC),
	}
}

// startGrid starts a replay on a site on a grid connection: a day with
// nothing else on the connection. A site with no connection limit stored
// can be replayed too: the run then shows every GPU at its safe limit.
// opMu is held.
func (s *Server) startGrid(ctx context.Context, st siteSettings, f fleet, speed float64, idleRelease bool, budget *inventoryv1.RunBudget) error {
	if f.GPUs == 0 {
		return &startError{"No GPU server is reporting, so there is nothing to replay the day on."}
	}
	if err := s.working(ctx, f); err != nil {
		return err
	}
	before, poll, err := s.storedSettings(ctx)
	if err != nil {
		return fmt.Errorf("list settings: %w", err)
	}
	release := _off
	if idleRelease {
		release = _on
	}
	// The battery's two times do not apply on a grid connection: the run
	// stores none, and what was stored comes back when it ends.
	during := []*inventoryv1.SettingChange{
		{Key: _keyBatteryUntil},
		{Key: _keyHoldLimit},
		{Key: _keyIdleAfter, Value: idleAfter(speed, poll).String()},
		{Key: _keyIdleRelease, Value: release},
		{Key: _keyReadyBy},
	}
	run := &inventoryv1.Run{
		Trace: _gridTrace, Title: _gridTitle, Speed: speed, Days: 1,
		Site: &inventoryv1.RunSite{
			Kind: _kindGrid, ConnectionLimitW: st.ConnectionLimitW, OtherLoadPeakW: st.OtherLoadPeakW,
		},
		SettingsBefore: before, SettingsDuring: during,
		Fleet:         s.runFleet(ctx, f),
		OutsideBudget: budget,
	}
	held := s.settle(ctx, st, f)
	err = s.launch(ctx, run, sun{}, 0, func() (simReplay, error) {
		req := simReplay{Kind: _kindGrid, Speed: speed, Start: _replayStart}
		if st.ConnectionLimitW > 0 {
			req.Site.ConnectionLimitW = &st.ConnectionLimitW
		}
		req.Site.OtherLoadPeakW = &st.OtherLoadPeakW
		return req, nil
	})
	if err != nil && held {
		// The run did not start, or ended as failed: the limit held for
		// it goes back to what was stored. A run that failed has put it
		// back already, and storing it again changes nothing.
		for _, c := range before {
			if c.GetKey() == _keyHoldLimit {
				if rerr := s.storeSettings(ctx, []*inventoryv1.SettingChange{c}); rerr != nil {
					s.cfg.Logger.Printf("console: put %s back: %v", _keyHoldLimit, rerr)
				}
			}
		}
	}
	return err
}

// settle brings the GPUs under the site's connection limit before a
// replay on a grid connection starts, and reports whether it held a
// limit to do so. Between replays the simulator plays a solar site, on
// which the GPUs may sit at limits that the connection cannot carry; a
// replay started from there would open with readings over the limit that
// say nothing about the day replayed. So the console holds every GPU at
// its lowest limit (controller.hold_limit) and waits, at most
// Config.SettleFor, until the servers and the limits the GPUs enforce are
// together at or under the connection limit. The run lets go of the hold
// once the simulator serves the meter. With no limit stored, or with the
// fleet under it already, nothing is held.
func (s *Server) settle(ctx context.Context, st siteSettings, f fleet) bool {
	limitMW := int64(math.Round(st.ConnectionLimitW * 1000))
	wait := s.cfg.SettleFor
	if wait == 0 {
		wait = _settleFor
	}
	if limitMW <= 0 || wait < 0 || f.BaseMW+f.GPULimitMW <= limitMW {
		return false
	}
	lowest := int64(math.MaxInt64)
	for _, g := range f.each() {
		if g.MinMW > 0 {
			lowest = min(lowest, g.MinMW)
		}
	}
	if lowest == math.MaxInt64 {
		return false
	}
	hold := []*inventoryv1.SettingChange{{Key: _keyHoldLimit, Value: number(float64(lowest) / 1000)}}
	if err := s.storeSettings(ctx, hold); err != nil {
		s.cfg.Logger.Printf("console: hold the GPUs before the replay: %v", err)
		return false
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return true
		case <-time.After(min(_settlePoll, wait)):
		}
		now, err := s.fleet(ctx)
		if err != nil {
			continue
		}
		// Under the limit, or as low as the GPUs go.
		if now.BaseMW+now.GPULimitMW <= limitMW || now.GPULimitMW <= now.GPUMinMW {
			break
		}
	}
	return true
}

// fillChooseGrid fills the Replay page of a site on a grid connection:
// no list of days, one line about the day, and the run's settings.
func fillChooseGrid(view *choosePage, st siteSettings, f fleet, speed float64) {
	view.Grid, view.GridLine = true, _gridDayLine
	view.Speed = trim(speed, 0)
	for _, sp := range _speeds {
		view.Speeds = append(view.Speeds, choice{
			Label: fmt.Sprintf("%d min", sp.Minutes), Value: trim(sp.Speed, 0), Chosen: sp.Speed == speed,
		})
	}
	gpus := "None reporting"
	if f.GPUs > 0 {
		gpus = fmt.Sprintf("%d, up to %s each", f.GPUs, watts(f.HighestLimitMW))
	}
	limit := "None stored"
	if st.ConnectionLimitW > 0 {
		limit = kw(st.ConnectionLimitW)
	} else {
		view.GridWarning = _limitMissing
	}
	view.Rows = append(view.Rows,
		labelled{"Starts at", _replayStart},
		labelled{"Connection limit", limit},
		labelled{"Other load", "0 W all day"},
		labelled{"GPUs", gpus},
	)
	if f.GPUs > 0 {
		view.Rows = append(view.Rows,
			labelled{"Servers and GPUs at full power", kw(float64(f.FullDrawMW()) / 1000)},
			labelled{"Servers and GPUs at their lowest", kw(float64(f.LowestDrawMW()) / 1000)},
		)
	} else {
		view.StartProblem = "No GPU server is reporting yet. A replay needs at least one."
	}
}

// gridNow is the connection as the site controller last read it.
type gridNow struct {
	// Meter is false when the controller's supply is not a meter's, or
	// the controller did not answer.
	Meter bool
	// LimitMW is zero with no connection limit.
	LimitMW, OtherMW, LeftMW int64
	// Missing is true when the controller holds the GPUs at their safe
	// limit because no connection limit is stored.
	Missing bool
}

// gridNow asks the site controller for the connection as it last read it.
func (s *Server) gridNow(ctx context.Context) gridNow {
	var st struct {
		HasSupply bool `json:"has_supply"`
		Supply    struct {
			Meter             bool  `json:"meter"`
			OtherLoadMW       int64 `json:"other_load_mw"`
			ConnectionLimitMW int64 `json:"connection_limit_mw"`
			AvailableNowMW    int64 `json:"available_now_mw"`
		} `json:"supply"`
		Missing bool `json:"connection_limit_missing"`
	}
	code, body, err := s.get(ctx, s.cfg.ControllerURL+"/status")
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &st) != nil {
		return gridNow{}
	}
	return gridNow{
		Meter:   st.HasSupply && st.Supply.Meter,
		LimitMW: st.Supply.ConnectionLimitMW, OtherMW: st.Supply.OtherLoadMW, LeftMW: st.Supply.AvailableNowMW,
		Missing: st.Missing,
	}
}

// gridTiles are the four tiles of a site on a grid connection: the
// connection limit, the other load, what is left for compute and GPU
// power. limitW is zero with no limit stored. otherW is nil when no
// reading of the meter says what the other load is.
func gridTiles(limitW float64, otherW *float64, f fleet) []tile {
	tiles := []tile{
		{Label: "Connection limit", Value: "None", Note: "No limit is stored"},
		{Label: "Other load", Value: "–", Note: "No reading of the meter yet"},
		{Label: "Left for compute", Value: "–"},
		{Label: "GPU power", Value: kw(float64(f.GPUDrawMW) / 1000), Note: fmt.Sprintf("Of %s at full power", kw(float64(f.GPUMaxMW)/1000))},
	}
	if limitW > 0 {
		tiles[0].Value, tiles[0].Note = kw(limitW), "The most the connection may carry"
	}
	if otherW != nil {
		tiles[1].Value, tiles[1].Note = kw(math.Max(*otherW, 0)), "Everything else on the connection"
	}
	compute := fmt.Sprintf("The servers and GPUs draw %s now", kw(float64(f.BaseMW+f.GPUDrawMW)/1000))
	switch {
	case limitW <= 0:
		tiles[2].Note = "Not known without a connection limit"
	case otherW != nil:
		tiles[2].Value, tiles[2].Note = kw(math.Max(limitW-math.Max(*otherW, 0), 0)), compute
	default:
		tiles[2].Note = compute
	}
	return tiles
}

// gridOverview is the Overview's part for a site on a grid connection:
// the tiles of the Running page, from the controller's last reading.
func (s *Server) gridOverview(ctx context.Context, st siteSettings) (tiles []tile, missing string) {
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	now := s.gridNow(ctx)
	limitW := st.ConnectionLimitW
	var otherW *float64
	if now.Meter {
		// What the controller acts on, should it differ from what is
		// stored for a moment.
		limitW = float64(now.LimitMW) / 1000
		w := float64(now.OtherMW) / 1000
		otherW = &w
	}
	if now.Missing || st.ConnectionLimitW <= 0 {
		missing = _limitMissing
	}
	return gridTiles(limitW, otherW, f), missing
}

// gridRunTiles are the Running page's tiles for a grid run: from the
// run's last reading, and before it from what the run was started with.
func gridRunTiles(lr *liveRun, f fleet) []tile {
	limitW := lr.run.GetSite().GetConnectionLimitW()
	var otherW *float64
	if n := len(lr.points); n > 0 {
		r := lr.points[n-1].Reading
		limitW = 0
		if r.ConnectionLimitMW != nil {
			limitW = float64(*r.ConnectionLimitMW) / 1000
		}
		if r.OtherLoadMW != nil {
			w := float64(*r.OtherLoadMW) / 1000
			otherW = &w
		}
	}
	return gridTiles(limitW, otherW, f)
}

// gridDoing is the text of "What WattPlane is doing now" on a grid run,
// from its latest reading.
func gridDoing(p report.Point, f fleet) string {
	r := p.Reading
	if r.ConnectionLimitMW == nil {
		return _limitMissing
	}
	limit := *r.ConnectionLimitMW
	var other int64
	if r.OtherLoadMW != nil {
		other = max(*r.OtherLoadMW, 0)
	}
	left := max(limit-other, 0)
	if f.AllAtFull() {
		return fmt.Sprintf("The connection may carry %s and the other load takes %s, which leaves %s. That is enough for the servers and every GPU at full power.",
			kw(float64(limit)/1000), kw(float64(other)/1000), kw(float64(left)/1000))
	}
	text := fmt.Sprintf("The connection may carry %s and the other load takes %s, which leaves %s for the servers and their GPUs. WattPlane is holding the GPUs at %s to stay under it.",
		kw(float64(limit)/1000), kw(float64(other)/1000), kw(float64(left)/1000), kw(float64(f.GPULimitMW)/1000))
	if lo, hi, _, ok := limitRange(f, true); ok {
		text += fmt.Sprintf(" Firm work keeps %s per GPU.", wattRange(lo, hi))
	}
	if lo, hi, lowest, ok := limitRange(f, false); ok {
		if lowest {
			text += fmt.Sprintf(" Flexible work is at its lowest, %s.", watts(lo))
		} else {
			text += fmt.Sprintf(" Flexible work is at %s.", wattRange(lo, hi))
		}
	}
	return text
}

// gridMoments lists what has happened in a grid run, newest first.
func gridMoments(lr *liveRun, f fleet) []moment {
	d := lr.sun.day
	var out []moment
	add := func(at time.Time, title, text string) {
		out = append(out, moment{Time: at.In(d.Zone()).Format("15:04"), Title: title, Text: text, at: at})
	}
	if len(lr.points) > 0 {
		p := lr.points[0]
		text := "No connection limit is stored."
		if p.Reading.ConnectionLimitMW != nil {
			text = fmt.Sprintf("Connection limit %s.", kw(float64(*p.Reading.ConnectionLimitMW)/1000))
		}
		if lo, hi, ok := enforcedRange(p); ok && lo == hi {
			text += fmt.Sprintf(" Every GPU at %s.", watts(lo))
		} else if ok {
			text += fmt.Sprintf(" The GPUs at %s.", wattRange(lo, hi))
		}
		add(p.SiteTime, "The replay started", text)
	}
	if g := lr.summary.Grid; g != nil {
		for _, o := range g.Spells {
			add(o.Start, "The site went over its connection limit",
				fmt.Sprintf("The other load, the servers and the GPUs' limits were together up to %s above it, for %s.",
					wattsLong(o.PeakOverMW), duration(o.Duration().Hours())))
		}
	}
	for _, im := range idleMoments(lr, f) {
		add(im.point.SiteTime, im.title, im.text)
	}
	for _, bm := range budgetMoments(lr) {
		add(bm.at, bm.title, bm.text)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.After(out[j].at) })
	return out
}

// gridResult is the part of the Overview that only a run on a grid
// connection has.
type gridResult struct {
	// Over is the card "Readings over the limit" and Share the card
	// "Share of spare power used".
	Over, Share resultCard
	// SharePct is the share as the card's bar draws it.
	SharePct float64
	Chart    gridChart
}

// gridChart is the result's one chart of a grid run: the other load and
// compute stacked, with a line at the connection limit.
type gridChart struct {
	Description string
	YLabels     []axisLabel
	// OtherArea and ComputeArea are the two stacked areas, and OtherLine
	// and TotalLine their upper edges.
	OtherArea, ComputeArea string
	OtherLine, TotalLine   string
	// LimitY is the height of the connection limit's line in the chart's
	// 240 units. HasLimit is false with none.
	LimitY   float64
	HasLimit bool
	// LimitText is the limit as the legend writes it.
	LimitText string
}

// newGridResultPage works the Overview out from a finished run on a grid
// connection. simulated says that the GPUs are simulated ones.
func newGridResultPage(res *result, simulated bool) *resultPage {
	run, sum := res.run, res.summary
	g := sum.Grid
	if g == nil {
		g = &report.GridSummary{}
	}
	view := &resultPage{
		Chip:       "Replay on a grid connection",
		Kind:       _kindGridName,
		ChartTitle: "Power on the connection",
		Grid:       &gridResult{},
	}
	view.Workloads = workloadRows(sum)
	view.IdleGPUHours = trim(sum.IdleGPUHours, 1) + " h"
	view.IdleNote = fmt.Sprintf("A GPU is idle while its use is below %s%%.", trim(sum.IdleBelowPct, 1))
	if sum.IdleGPUHours >= _idleShown {
		view.HadIdle = true
		view.IdleNote = fmt.Sprintf("A GPU is idle while its use is below %s%%. The GPUs drew %s while idle: an idle GPU draws its idle power whatever its limit, so lowering its limit saves no energy on that GPU. The gain is that the power it held goes to working GPUs.",
			trim(sum.IdleBelowPct, 1), kwh(sum.IdleEnergyKWh*1000))
	}
	view.Budget = newBudgetCard(sum.Budgets, res.timeText)

	// The readings over the limit, and the headline with them.
	withLimit := g.Readings - g.NoLimit
	limit := kw(float64(g.ConnectionLimitMW) / 1000)
	over := resultCard{
		Value: fmt.Sprintf("%d of %d", g.Over, withLimit), Exact: fmt.Sprintf("%d", g.Over),
		Tag: "Stayed under", TagKind: "good",
	}
	switch {
	case withLimit == 0:
		view.Headline = "The site had no connection limit."
		view.Line = "WattPlane held every GPU at its safe limit for the whole run. Set the connection limit in Settings."
		over.Value, over.Tag, over.TagKind = "–", "No limit", "plain"
		over.Note = "No connection limit was stored, so there was nothing to stay under."
	case g.Over == 0:
		view.Headline = "The site stayed under its connection limit."
		view.Line = fmt.Sprintf("At every reading the other load, the servers and the GPUs' limits were together at or under %s.", limit)
		over.Note = fmt.Sprintf("The other load, the servers and the GPUs' limits, against %s.", limit)
	default:
		view.Headline = fmt.Sprintf("The site was over its connection limit at %s.", plural(g.Over, "reading", "readings"))
		view.Line = fmt.Sprintf("The other load, the servers and the GPUs' limits were together above %s in %s. The longest lasted %s.",
			limit, plural(len(g.Spells), "spell", "spells"), duration(g.LongestSpell().Hours()))
		over.Tag, over.TagKind = "Went over", "bad"
		over.Note = fmt.Sprintf("In %s. The longest lasted %s.", plural(len(g.Spells), "spell", "spells"), duration(g.LongestSpell().Hours()))
	}
	if g.NoLimit > 0 && withLimit > 0 {
		over.Note += fmt.Sprintf(" %s had no connection limit and are not counted.", upperFirst(plural(g.NoLimit, "reading", "readings")))
	}
	view.Grid.Over = over

	// Energy to the GPUs, against what they take at full power.
	gpuWh := sum.GPUEnergyKWh * 1000
	view.Energy = resultCard{Value: kwh(gpuWh), Exact: fmt.Sprintf("%.2f", sum.GPUEnergyKWh)}
	if fullWh := run.GetFleet().GetGpuMaxW() * float64(run.GetFleet().GetGpus()) * sum.SiteHours; fullWh > 0 {
		view.Energy.Note = fmt.Sprintf("At full power for the whole run the GPUs take %s.", kwh(fullWh))
	}
	firmCard(view, res)

	// The share of the spare power that compute used.
	share := resultCard{Value: "–", Note: "The connection had no spare power to share."}
	if pct, ok := g.SharePct(); ok {
		share.Value, share.Exact = fmt.Sprintf("%.0f%%", pct), fmt.Sprintf("%.1f", pct)
		share.Note = fmt.Sprintf("The connection had %s left after the other load. The GPUs and their servers used %s of it.",
			kwh(g.SpareKWh*1000), kwh(g.ComputeKWh*1000))
		view.Grid.SharePct = round1(math.Min(pct, 100))
	}
	view.Grid.Share = share

	// The chart.
	hours := float64(max(run.GetDays(), 1)) * 24
	var origin time.Time
	if len(res.points) > 0 {
		origin = res.points[0].SiteTime
	}
	at := func(t time.Time) float64 { return t.Sub(origin).Hours() / hours }
	baseKW := run.GetFleet().GetBaseW() / 1000
	gpuTop := math.Max(math.Ceil(run.GetFleet().GetGpuMaxW()*float64(run.GetFleet().GetGpus())/1000-1e-9), 1)
	gpuKW := func(p report.Point) float64 { return float64(p.GPUPowerMW()) / 1e6 }
	otherKW := func(p report.Point) float64 {
		if p.Reading.OtherLoadMW == nil {
			return 0
		}
		return math.Max(float64(*p.Reading.OtherLoadMW)/1e6, 0)
	}
	totalKW := func(p report.Point) float64 { return otherKW(p) + baseKW + gpuKW(p) }
	view.Energy.Spark = spark(res.points, at, gpuKW, gpuTop)
	top := math.Max(math.Ceil(float64(g.ConnectionLimitMW)/1e6-1e-9), 1)
	for _, p := range res.points {
		top = math.Max(top, math.Ceil(totalKW(p)-1e-9))
	}
	c := gridChart{YLabels: yLabels(top, " kW")}
	c.OtherLine, c.OtherArea = chartPath(res.points, at, otherKW, top)
	c.TotalLine, c.ComputeArea = bandPath(res.points, at, otherKW, totalKW, top)
	c.Description = fmt.Sprintf("Power on the connection over the run. The other load: %s. The other load with the servers and their GPUs on top: %s.",
		rangeText(res.points, otherKW, "kilowatts", 2), rangeText(res.points, totalKW, "kilowatts", 2))
	if g.ConnectionLimitMW > 0 {
		c.HasLimit, c.LimitY = true, round1(_chartH-float64(g.ConnectionLimitMW)/1e6/top*_chartH)
		c.LimitText = "Connection limit, " + limit
		c.Description += fmt.Sprintf(" The connection limit is %s kilowatts.", trim(float64(g.ConnectionLimitMW)/1e6, 2))
	}
	view.Grid.Chart = c
	view.BudgetBands = budgetBands(sum.Budgets, at, 0, top)
	if len(res.points) > 0 {
		view.Spread = true
		d := res.sun.day
		for i := 0; i <= 4; i++ {
			t := origin.Add(time.Duration(float64(i) * hours / 4 * float64(time.Hour)))
			view.Axis = append(view.Axis, axisLabel{Text: t.In(d.Zone()).Format("15:04")})
		}
	}

	var foot []string
	if g.OtherKWh == 0 {
		foot = append(foot, "On this day nothing else drew on the connection.")
	}
	foot = append(foot, "The other load is what the meter reported at each reading.")
	if simulated {
		foot = append(foot, "This run used simulated GPUs.")
	}
	view.Foot = strings.Join(foot, " ")
	return view
}

// bandPath draws the upper edge of a band that sits on another line, and
// the area between the two.
func bandPath(points []report.Point, at func(time.Time) float64, lower, upper func(report.Point) float64, top float64) (line, area string) {
	if len(points) < 2 {
		return "", ""
	}
	var up, down strings.Builder
	for i, p := range points {
		x := math.Min(at(p.SiteTime), 1) * _chartW
		cmd := "L"
		if i == 0 {
			cmd = "M"
		}
		fmt.Fprintf(&up, "%s%s,%s", cmd, trim(x, 1), trim(_chartH-math.Min(upper(p)/top, 1)*_chartH, 1))
	}
	for i := len(points) - 1; i >= 0; i-- {
		p := points[i]
		x := math.Min(at(p.SiteTime), 1) * _chartW
		fmt.Fprintf(&down, "L%s,%s", trim(x, 1), trim(_chartH-math.Min(lower(p)/top, 1)*_chartH, 1))
	}
	line = up.String()
	return line, line + down.String() + "Z"
}
