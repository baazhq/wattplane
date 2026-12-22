// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"sort"
	"strconv"
	"time"
)

// BudgetSummary is one budget from outside over a run: what a system
// outside WattPlane said compute may use, and what came of it.
type BudgetSummary struct {
	ID       int64
	BudgetMW int64
	Source   string
	// ReceivedAt and EndedAt are real time. EndedAt is when the budget
	// stopped being in force: its end, or before it when it was cleared
	// or a later one took its place.
	ReceivedAt, EndedAt time.Time
	// ReceivedSite and EndedSite are the same two moments on the site's
	// clock: the site time of the reading stored nearest to each. Running
	// is true if the budget was still in force at the run's last reading;
	// EndedSite is that reading's time then.
	ReceivedSite, EndedSite time.Time
	Running                 bool
	// Met is true if base power plus the limits the GPUs enforce was at
	// or under the budget at some moment it was in force, and
	// TimeToMeet how long that took from when it was received, in real
	// time: a replay runs the site's clock faster, not the control loop.
	Met        bool
	TimeToMeet time.Duration
	// Readings is the good readings taken while it was in force, and Over
	// how many of them had base power plus the sum of the limits wanted
	// for the GPUs, once the reading's decisions are counted, above it.
	Readings int
	Over     int
	// FirmKWh and FlexibleKWh are what the firm GPUs and the others drew
	// while it was in force, over site time, counting nothing while dark.
	// A GPU with no class counts as flexible, as it does in the plan.
	FirmKWh, FlexibleKWh float64
	// FirmFullKWh and FlexibleFullKWh are what the same GPUs would have
	// drawn in that time at their highest limits. FullKnown is false if
	// the run does not say the highest limit of one of them: the shares
	// cannot be worked out then.
	FirmFullKWh, FlexibleFullKWh float64
	FullKnown                    bool
}

// FirmSharePct is what the firm GPUs drew while the budget was in force as
// a share of what they would draw at full power, in percent. ok is false
// if it cannot be worked out, or no firm GPU was there.
func (b BudgetSummary) FirmSharePct() (pct float64, ok bool) {
	return sharePct(b.FirmKWh, b.FirmFullKWh, b.FullKnown)
}

// FlexibleSharePct is FirmSharePct for the flexible GPUs.
func (b BudgetSummary) FlexibleSharePct() (pct float64, ok bool) {
	return sharePct(b.FlexibleKWh, b.FlexibleFullKWh, b.FullKnown)
}

func sharePct(kwh, full float64, known bool) (float64, bool) {
	if !known || full <= 0 {
		return 0, false
	}
	return kwh / full * 100, true
}

// siteAt returns the site time of the reading stored nearest to the real
// time t. The timeline must not be empty.
func (tl timeline) siteAt(t time.Time) time.Time {
	i := sort.Search(len(tl), func(i int) bool { return !tl[i].r.RecordedAt.Before(t) })
	switch {
	case i == len(tl):
		i--
	case i > 0 && tl[i].r.RecordedAt.Sub(t) >= t.Sub(tl[i-1].r.RecordedAt):
		i--
	}
	return tl[i].site
}

// outsideBudgets works out the summary of each budget from outside of the
// run that at least one good reading was taken under. totals is
// limitTotals of the timeline, and gpus the run's samples by GPU.
func outsideBudgets(run *Run, tl timeline, gpus map[string][]*Sample, totals []int64) []BudgetSummary {
	if len(run.Budgets) == 0 || len(tl) == 0 {
		return nil
	}
	highest := make(map[string]int64, len(run.GPUs))
	for _, g := range run.GPUs {
		highest[g.UUID] = g.MaxLimitMW
	}

	byID := make(map[int64]*BudgetSummary, len(run.Budgets))
	for _, b := range run.Budgets {
		sum := &BudgetSummary{
			ID: b.ID, BudgetMW: b.BudgetMW, Source: b.Source, ReceivedAt: b.ReceivedAt, EndedAt: b.EndedAt(), FullKnown: true,
		}
		if !b.FirstMetAt.IsZero() {
			sum.Met, sum.TimeToMeet = true, max(b.FirstMetAt.Sub(b.ReceivedAt), 0)
		}
		byID[b.ID] = sum
	}

	for i, p := range tl {
		if p.r.OutsideBudgetID == nil {
			continue
		}
		b := byID[*p.r.OutsideBudgetID]
		if b == nil {
			continue
		}
		b.Readings++
		if totals[i] > b.BudgetMW {
			b.Over++
		}
		// A reading stands until the next one, as in the run's own
		// energy.
		if p.dark || i+1 == len(tl) {
			continue
		}
		hours := tl[i+1].site.Sub(p.site).Hours()
		for gpu, samples := range gpus {
			sm := sampleAt(samples, p.r.RecordedAt)
			if sm == nil {
				continue
			}
			kwh := float64(sm.PowerDrawMW) / 1e6 * hours
			full, ok := highest[gpu]
			if !ok || full <= 0 {
				b.FullKnown = false
			}
			fullKWh := float64(full) / 1e6 * hours
			if sm.Class == "firm" {
				b.FirmKWh += kwh
				b.FirmFullKWh += fullKWh
			} else {
				b.FlexibleKWh += kwh
				b.FlexibleFullKWh += fullKWh
			}
		}
	}

	last := tl[len(tl)-1]
	var out []BudgetSummary
	for _, b := range run.Budgets {
		sum := byID[b.ID]
		if sum.Readings == 0 {
			// Received and gone between two readings, or outside the
			// run: it changed nothing the run shows.
			continue
		}
		sum.ReceivedSite = tl.siteAt(sum.ReceivedAt)
		if sum.EndedAt.After(last.r.RecordedAt) {
			sum.Running, sum.EndedSite = true, last.site
		} else {
			sum.EndedSite = tl.siteAt(sum.EndedAt)
		}
		out = append(out, *sum)
	}
	return out
}

// Name is the budget's id, with who sent it if it said.
func (b BudgetSummary) Name() string {
	name := strconv.FormatInt(b.ID, 10)
	if b.Source != "" {
		name += " (" + b.Source + ")"
	}
	return name
}

// MetText says how long the budget took to meet, in real seconds, or that
// it never was.
func (b BudgetSummary) MetText() string {
	if !b.Met {
		return "never met"
	}
	return strconv.FormatFloat(b.TimeToMeet.Round(100*time.Millisecond).Seconds(), 'f', 1, 64) + " s"
}

// EndedText is when the budget ended on the clock of zone, in layout, or
// that it was still in force when the run ended.
func (b BudgetSummary) EndedText(zone *time.Location, layout string) string {
	if b.Running {
		return "in force at the end"
	}
	return b.EndedSite.In(zone).Format(layout)
}

// shareText writes a share of full power, or a dash when it cannot be
// worked out.
func shareText(pct float64, ok bool) string {
	if !ok {
		return "-"
	}
	return strconv.FormatFloat(pct, 'f', 1, 64) + "%"
}
