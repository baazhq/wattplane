package console

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

// Budgets is the calls the console makes on the inventory manager's
// BudgetService, with the budget token: a replay with "Apply a budget from
// outside" hands in its budget as any system outside WattPlane would.
type Budgets interface {
	SetBudget(ctx context.Context, in *inventoryv1.SetBudgetRequest, opts ...grpc.CallOption) (*inventoryv1.SetBudgetResponse, error)
	ClearBudget(ctx context.Context, in *inventoryv1.ClearBudgetRequest, opts ...grpc.CallOption) (*inventoryv1.ClearBudgetResponse, error)
}

const (
	// _budgetSource is the source of the budgets a replay hands in.
	_budgetSource = "replay"
	// _noBudgetToken is what the Replay page says when the console was
	// started without the budget token.
	_noBudgetToken = "The console was started without the budget token, so it cannot hand in a budget. Set WATTPLANE_BUDGET_TOKEN for the console."
	// The times and the watts the Replay page's fields open with.
	_budgetFromDefault  = "09:00"
	_budgetToDefault    = "12:00"
	_budgetWattsDefault = "2000"
	// _maxBudgetW is the most watts the field takes: far above any site
	// the console is used for.
	_maxBudgetW = 100_000_000
	// _budgetClearOfEnd is how long before the end of the run a budget's
	// hours must be over, in seconds of site time.
	_budgetClearOfEnd = 3600
	// _minBudgetFor is the shortest time a replay hands a budget in for.
	// What is left of a window is less than that only at its very end.
	_minBudgetFor = time.Second
)

// budgetForm is the Replay page's budget fields as a form posted them.
type budgetForm struct {
	On              bool
	From, To, Watts string
}

// readBudgetForm reads the budget fields of a posted form.
func readBudgetForm(form url.Values) budgetForm {
	return budgetForm{
		On:    form.Get("budget") == _on,
		From:  strings.TrimSpace(form.Get("budget_from")),
		To:    strings.TrimSpace(form.Get("budget_to")),
		Watts: strings.TrimSpace(form.Get("budget_w")),
	}
}

// window returns the budget a run applies, nil when the switch is off. A
// field that does not read is a startError, which the page shows.
func (f budgetForm) window() (*inventoryv1.RunBudget, error) {
	if !f.On {
		return nil, nil
	}
	from, ok := timeOfDay(f.From)
	if !ok {
		return nil, &startError{"The budget's \"from\" is not a time of day. Write it as 09:00."}
	}
	to, ok := timeOfDay(f.To)
	if !ok {
		return nil, &startError{"The budget's \"to\" is not a time of day. Write it as 12:00."}
	}
	if to <= from {
		return nil, &startError{"The budget's \"to\" must be after its \"from\", in the same day."}
	}
	w, err := strconv.ParseFloat(strings.ReplaceAll(f.Watts, ",", ""), 64)
	if err != nil || math.IsNaN(w) || w < 0 || w > _maxBudgetW {
		return nil, &startError{"The budget's watts must be a number of zero or more, such as 2000."}
	}
	return &inventoryv1.RunBudget{FromSeconds: int32(from), ToSeconds: int32(to), BudgetMw: int64(math.Round(w * 1000))}, nil //nolint:gosec // a time of day
}

// budgetClearOfEnd refuses a budget in force in the last hour of a run
// that starts, and so ends, at startSeconds of the day: it would leave the
// result nothing to show of the limits rising again. No budget is fine.
func budgetClearOfEnd(b *inventoryv1.RunBudget, startSeconds int) error {
	if b == nil {
		return nil
	}
	from, to := int(b.GetFromSeconds()), int(b.GetToSeconds())
	if startSeconds == 0 {
		// A run from midnight ends at the next midnight.
		if to > _daySeconds-_budgetClearOfEnd {
			return &startError{fmt.Sprintf("The replay ends at midnight, and the result should show the limits rising again after the budget. End the budget by %s.",
				clock(_daySeconds-_budgetClearOfEnd))}
		}
		return nil
	}
	if from < startSeconds && to > startSeconds-_budgetClearOfEnd {
		return &startError{fmt.Sprintf("The replay ends at %s, and the result should show the limits rising again after the budget. End the budget by %s, or start it at %s or later.",
			clock(startSeconds), clock(startSeconds-_budgetClearOfEnd), clock(startSeconds))}
	}
	return nil
}

// timeOfDay reads "HH:MM" as seconds since midnight.
func timeOfDay(hhmm string) (int, bool) {
	t, err := time.Parse("15:04", hhmm)
	if err != nil {
		return 0, false
	}
	return t.Hour()*3600 + t.Minute()*60, true
}

// applyBudget hands in the run's budget from outside when the replayed day
// is inside the budget's hours and the run has none in force: at "from" of
// every day of the run, and again should the console have restarted in
// between. The budget ends by itself at "to": its end is what is left of
// the hours on the site's clock, at the replay's speed. It needs the
// simulator's answer of this tick.
func (s *Server) applyBudget(ctx context.Context, lr *liveRun, now time.Time) {
	b := lr.run.GetOutsideBudget()
	if b == nil || s.cfg.Budgets == nil || !lr.loaded || lr.run.GetSpeed() <= 0 {
		return
	}
	secs := lr.sun.day.secondsOfDay(lr.state.SiteTime)
	if secs < int(b.GetFromSeconds()) || secs >= int(b.GetToSeconds()) {
		return
	}
	if lr.budgetUntil.IsZero() {
		// A console that restarted finds the budget it handed in before.
		lr.budgetUntil = ownBudgetUntil(lr.data.Budgets, now)
	}
	if now.Before(lr.budgetUntil) {
		return
	}
	left := time.Duration(float64(int(b.GetToSeconds())-secs) / lr.run.GetSpeed() * float64(time.Second))
	if left < _minBudgetFor {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	mw := b.GetBudgetMw()
	resp, err := s.cfg.Budgets.SetBudget(ctx, &inventoryv1.SetBudgetRequest{
		BudgetMw: &mw, End: &inventoryv1.SetBudgetRequest_ValidFor{ValidFor: durationpb.New(left)}, Source: _budgetSource,
	})
	if err != nil {
		// Tried again on the next tick, for what is left of the hours then.
		s.cfg.Logger.Printf("console: run %d: hand in the budget from outside: %v", lr.run.GetId(), err)
		return
	}
	lr.budgetUntil = now.Add(left)
	if until := resp.GetBudget().GetValidUntil(); until != nil {
		lr.budgetUntil = until.AsTime()
	}
}

// ownBudgetUntil returns the end of the replay's own budget that is in
// force at now, as the rows read so far have it. Zero with none.
func ownBudgetUntil(budgets []report.OutsideBudget, now time.Time) time.Time {
	if len(budgets) == 0 {
		return time.Time{}
	}
	// Only the last one received can be in force.
	last := budgets[len(budgets)-1]
	if last.Source != _budgetSource || !last.EndedAt().After(now) {
		return time.Time{}
	}
	return last.EndedAt()
}

// clearBudget ends the replay's own budget when the run ends inside the
// budget's hours. A budget that could not be ended ends by itself.
func (s *Server) clearBudget(ctx context.Context, lr *liveRun) {
	if lr.run.GetOutsideBudget() == nil || s.cfg.Budgets == nil || !s.cfg.Now().Before(lr.budgetUntil) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if _, err := s.cfg.Budgets.ClearBudget(ctx, &inventoryv1.ClearBudgetRequest{}); err != nil {
		s.cfg.Logger.Printf("console: run %d: end the budget from outside: %v", lr.run.GetId(), err)
	}
}

// wattsLong writes milliwatts as whole watts with thousands separated:
// "2,000 W".
func wattsLong(mw int64) string {
	return thousands(int((mw+500)/1000)) + " W"
}

// secondsText writes a time taken as the pages show it: "4 seconds", or
// "1 min 12 s" from a minute on.
func secondsText(d time.Duration) string {
	secs := int(math.Round(d.Seconds()))
	if secs < 60 {
		return plural(secs, "second", "seconds")
	}
	return fmt.Sprintf("%d min %d s", secs/60, secs%60)
}

// budgetEndSite is the site time a budget that is in force at the run's
// last reading ends at: its real end, at the replay's speed.
func budgetEndSite(b report.BudgetSummary, last report.Point, speed float64) time.Time {
	left := b.EndedAt.Sub(last.Reading.RecordedAt)
	return last.SiteTime.Add(time.Duration(float64(left) * speed))
}

// runBudgetLine is the Running page's line about the budget from outside
// in force at the run's last reading. Empty with none.
func runBudgetLine(lr *liveRun) string {
	if len(lr.points) == 0 {
		return ""
	}
	last := lr.points[len(lr.points)-1]
	for _, b := range lr.summary.Budgets {
		if !b.Running || !b.EndedAt.After(last.Reading.RecordedAt) {
			continue
		}
		line := fmt.Sprintf("Budget from outside: %s from %s, until %s site time.",
			wattsLong(b.BudgetMW), sourceText(b.Source), lr.timeText(budgetEndSite(b, last, lr.run.GetSpeed())))
		if b.Met {
			return line + " Met after " + secondsText(b.TimeToMeet) + "."
		}
		return line + " Not met yet."
	}
	return ""
}

// budgetMoment is one line of "What has happened" about a budget from
// outside.
type budgetMoment struct {
	at          time.Time
	title, text string
}

// budgetMoments lists what happened to the run's budgets from outside:
// each one received, met and ended.
func budgetMoments(lr *liveRun) []budgetMoment {
	var out []budgetMoment
	for _, b := range lr.summary.Budgets {
		out = append(out, budgetMoment{b.ReceivedSite, "A budget from outside arrived",
			fmt.Sprintf("%s says the servers and their GPUs may draw %s. WattPlane follows the lower of this and what the site can carry.", upperFirst(sourceText(b.Source)), wattsLong(b.BudgetMW))})
		if b.Met {
			// The moment after the one it arrived at, on the site's clock.
			at := b.ReceivedSite.Add(time.Duration(float64(b.TimeToMeet) * lr.run.GetSpeed()))
			out = append(out, budgetMoment{at, "WattPlane met the budget",
				fmt.Sprintf("The limits the GPUs enforce were under it %s after it arrived.", secondsText(b.TimeToMeet))})
		}
		if !b.Running {
			out = append(out, budgetMoment{b.EndedSite, "The budget from outside ended", "The GPUs get what the site can carry again."})
		}
	}
	return out
}

// _noCompareBudget is said in place of the comparison with the fixed
// limits on the result of a run that followed a budget from outside.
const _noCompareBudget = "This run followed a budget from outside. The fixed limits are worked out from the site's own supply and know nothing of the budget, so the comparison with them is not shown."

// budgetBand is the hours a budget from outside was in force on the
// result's charts: the stretch in percent of the width, and on the chart of
// GPU power the line of what the budget left for the GPUs, in the chart's
// 1000 by 240 units.
type budgetBand struct {
	band
	X1, X2, Y float64
}

// budgetCard is the result's card "Budget from outside".
type budgetCard struct {
	// Value is the budget, such as "2,000 W", and Tag the pill beside the
	// title with TagKind its colour.
	Value, Tag, TagKind string
	Rows                []labelled
	Note                string
}

// budgetBands places the run's budgets on the result's charts. at gives a
// site time's place on the chart from 0 to 1, baseW is what the servers
// draw without their GPUs and gpuTop the top of the GPU chart in
// kilowatts.
func budgetBands(budgets []report.BudgetSummary, at func(time.Time) float64, baseW, gpuTop float64) []budgetBand {
	var out []budgetBand
	for _, b := range budgets {
		from, to := math.Max(at(b.ReceivedSite), 0), math.Min(at(b.EndedSite), 1)
		if to <= from {
			continue
		}
		leftKW := math.Max(float64(b.BudgetMW)/1e6-baseW/1000, 0)
		out = append(out, budgetBand{
			band: band{Left: round2(from * 100), Width: round2((to - from) * 100)},
			X1:   round1(from * _chartW), X2: round1(to * _chartW),
			Y: round1(_chartH - math.Min(leftKW/gpuTop, 1)*_chartH),
		})
	}
	return out
}

// newBudgetCard works the card "Budget from outside" out from the run's
// budgets. text writes a site time. nil with no budget.
func newBudgetCard(budgets []report.BudgetSummary, text func(time.Time) string) *budgetCard {
	if len(budgets) == 0 {
		return nil
	}
	var (
		lo, hi                        = budgets[0].BudgetMW, budgets[0].BudgetMW
		readings, over, met           int
		longest                       time.Duration
		firm, flexible                float64
		firmFull, flexibleFull, known = 0.0, 0.0, true
	)
	for _, b := range budgets {
		lo, hi = min(lo, b.BudgetMW), max(hi, b.BudgetMW)
		readings += b.Readings
		over += b.Over
		if b.Met {
			met++
			longest = max(longest, b.TimeToMeet)
		}
		firm += b.FirmKWh
		flexible += b.FlexibleKWh
		firmFull += b.FirmFullKWh
		flexibleFull += b.FlexibleFullKWh
		known = known && b.FullKnown
	}
	card := &budgetCard{Value: wattsLong(hi)}
	if lo != hi {
		card.Value = fmt.Sprintf("%s to %s", thousands(int((lo+500)/1000)), wattsLong(hi))
	}
	switch {
	case met == len(budgets) && over == 0:
		card.Tag, card.TagKind = "Met", "good"
	case met == len(budgets):
		card.Tag, card.TagKind = "Met, then over", "bad"
	default:
		card.Tag, card.TagKind = "Not met", "bad"
	}

	if len(budgets) == 1 {
		card.Rows = append(card.Rows, labelled{"In force", text(budgets[0].ReceivedSite) + " to " + text(budgets[0].EndedSite)})
	} else {
		card.Rows = append(card.Rows, labelled{"In force", fmt.Sprintf("%d times, first at %s", len(budgets), text(budgets[0].ReceivedSite))})
	}
	switch {
	case met == 0:
		card.Rows = append(card.Rows, labelled{"Time to meet it", "Not met"})
	case len(budgets) == 1:
		card.Rows = append(card.Rows, labelled{"Time to meet it", secondsText(longest)})
	case met < len(budgets):
		card.Rows = append(card.Rows, labelled{"Time to meet it", fmt.Sprintf("Met %d of %d times, at most %s", met, len(budgets), secondsText(longest))})
	default:
		card.Rows = append(card.Rows, labelled{"Time to meet it", "At most " + secondsText(longest)})
	}
	card.Rows = append(card.Rows, labelled{"Readings over it", fmt.Sprintf("%d of %s", over, thousands(readings))})
	kept := func(kwhDrawn, full float64) string {
		if !known || full <= 0 {
			return kwh(kwhDrawn * 1000)
		}
		return fmt.Sprintf("%.0f%% of full power, %s", kwhDrawn/full*100, kwh(kwhDrawn*1000))
	}
	if firmFull > 0 || firm > 0 {
		card.Rows = append(card.Rows, labelled{"Firm work kept", kept(firm, firmFull)})
	}
	if flexibleFull > 0 || flexible > 0 {
		card.Rows = append(card.Rows, labelled{"Flexible work kept", kept(flexible, flexibleFull)})
	}
	card.Note = "For the servers and their GPUs together. The times in force are site time; the time to meet it is real time."
	return card
}

// budgetNow is the Overview's line about the budget from outside in force
// outside a run: its watts, its source and when it ends, on the
// controller's clock. Empty with none, or if the inventory manager does
// not answer.
func (s *Server) budgetNow(ctx context.Context) string {
	now := s.cfg.Now()
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.ListOutsideBudgets(cctx, &inventoryv1.ListOutsideBudgetsRequest{
		StartTime: timestamppb.New(now), EndTime: timestamppb.New(now.Add(time.Second)),
	})
	if err != nil {
		s.cfg.Logger.Printf("console: list the budgets from outside: %v", err)
		return ""
	}
	// Only the last one received can be in force.
	budgets := resp.GetBudgets()
	if len(budgets) == 0 {
		return ""
	}
	b := budgets[len(budgets)-1]
	if b.GetClearedAt() != nil || b.GetReplacedAt() != nil || !b.GetValidUntil().AsTime().After(now) {
		return ""
	}
	zone, err := s.siteZone(ctx)
	if err != nil {
		zone = time.UTC
	}
	return fmt.Sprintf("Budget from outside in force: %s from %s, until %s.",
		wattsLong(b.GetBudgetMw()), sourceText(b.GetSource()), b.GetValidUntil().AsTime().In(zone).Format("15:04 MST"))
}

// sourceText names a budget's source in a sentence.
func sourceText(source string) string {
	if source == "" {
		return "a source with no name"
	}
	return source
}
