// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import "time"

// GridSummary is the numbers of a run on a grid connection: what the
// meter's readings say about the connection limit and the power under it.
type GridSummary struct {
	// Readings is the good readings of a meter, and NoLimit how many of
	// them had no connection limit: nothing can be said about those.
	Readings int
	NoLimit  int
	// ConnectionLimitMW is the connection limit of the last reading that
	// had one. Zero if none had.
	ConnectionLimitMW int64
	// Over is the readings at which the other load, the nodes' base power
	// and the limits the GPUs enforced were together above the connection
	// limit. Spells is the same readings as stretches of time, oldest
	// first.
	Over   int
	Spells []OverSpell
	// SpareKWh is the energy the connection had left once the other load
	// was taken off its limit, over site time. ComputeKWh is what the
	// GPUs and their nodes' base power drew in the same time. Neither
	// counts a reading with no connection limit.
	SpareKWh   float64
	ComputeKWh float64
	// OtherKWh is what the other load drew over the run.
	OtherKWh float64
}

// OverSpell is one stretch of readings over the connection limit.
type OverSpell struct {
	// Start is the site time of its first reading. End is the site time
	// of the first reading after it that was not over, or of the run's
	// last reading if the run ended over the limit.
	Start, End time.Time
	// StartAt and EndAt are when those two readings were stored, on the
	// wall clock: how fast the site came back under its limit is the
	// same on a real site as in a replay, whatever the replay's speed.
	StartAt, EndAt time.Time
	Readings       int
	// PeakOverMW is the most any of its readings was above the limit.
	PeakOverMW int64
	// OtherBeforeMW is the other load at the reading before the spell,
	// or at its first reading if the run began over the limit, and
	// OtherMW the most the other load was during it.
	OtherBeforeMW, OtherMW int64
}

// Duration is how long the spell lasted, in site time.
func (o OverSpell) Duration() time.Duration { return o.End.Sub(o.Start) }

// Wall is how long the spell lasted on the wall clock.
func (o OverSpell) Wall() time.Duration { return max(o.EndAt.Sub(o.StartAt), 0) }

// SharePct is the share of the spare energy that compute used, in
// percent. ok is false if the run had no spare energy.
func (g GridSummary) SharePct() (pct float64, ok bool) {
	return sharePct(g.ComputeKWh, g.SpareKWh, true)
}

// LongestSpell is the longest spell over the limit, or zero if none.
func (g GridSummary) LongestSpell() time.Duration {
	var longest time.Duration
	for _, o := range g.Spells {
		longest = max(longest, o.Duration())
	}
	return longest
}

// LongestWall is the longest spell over the limit on the wall clock, and
// TotalWall all of them together. Zero if none.
func (g GridSummary) LongestWall() (longest time.Duration) {
	for _, o := range g.Spells {
		longest = max(longest, o.Wall())
	}
	return longest
}

// TotalWall is the time over the limit on the wall clock, all overshoots
// together.
func (g GridSummary) TotalWall() (total time.Duration) {
	for _, o := range g.Spells {
		total += o.Wall()
	}
	return total
}

// gridSummary works out the GridSummary of a run, or nil if the run has no
// reading of a meter. gpus is the run's samples by GPU.
func gridSummary(run *Run, tl timeline, gpus map[string][]*Sample) *GridSummary {
	var g *GridSummary
	base := basePower(run, tl)
	var spell *OverSpell
	end := func(p point) {
		if spell != nil {
			spell.End, spell.EndAt = p.site, p.r.RecordedAt
			g.Spells = append(g.Spells, *spell)
			spell = nil
		}
	}
	// before is the other load at the last reading that was not over.
	before, hasBefore := int64(0), false
	for i, p := range tl {
		if !p.r.Meter() {
			if g != nil {
				end(p)
			}
			continue
		}
		if g == nil {
			g = &GridSummary{}
		}
		g.Readings++
		other := max(*p.r.OtherLoadMW, 0)
		var enforced, drawn int64
		for _, samples := range gpus {
			if sm := sampleAt(samples, p.r.RecordedAt); sm != nil {
				enforced += sm.EnforcedLimitMW
				drawn += sm.PowerDrawMW
			}
		}
		// A reading stands until the next one.
		var hours float64
		if i+1 < len(tl) {
			hours = tl[i+1].site.Sub(p.site).Hours()
		}
		g.OtherKWh += float64(other) / 1e6 * hours
		if p.r.ConnectionLimitMW == nil {
			g.NoLimit++
			end(p)
			before, hasBefore = other, true
			continue
		}
		limit := *p.r.ConnectionLimitMW
		g.ConnectionLimitMW = limit
		g.SpareKWh += float64(max(limit-other, 0)) / 1e6 * hours
		g.ComputeKWh += float64(base[i]+drawn) / 1e6 * hours

		over := other + base[i] + enforced - limit
		if over <= 0 {
			end(p)
			before, hasBefore = other, true
			continue
		}
		g.Over++
		if spell == nil {
			spell = &OverSpell{Start: p.site, StartAt: p.r.RecordedAt, OtherBeforeMW: other}
			if hasBefore {
				spell.OtherBeforeMW = before
			}
		}
		spell.Readings++
		spell.PeakOverMW = max(spell.PeakOverMW, over)
		spell.OtherMW = max(spell.OtherMW, other)
	}
	if g != nil {
		end(tl[len(tl)-1])
	}
	return g
}
