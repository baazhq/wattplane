// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"text/tabwriter"
	"time"
)

// WriteText prints the numbers of a run. Site times are shown on the
// clock of zone.
func WriteText(w io.Writer, s Summary, zone *time.Location) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(tw, format, args...) }

	p("run\t%s\n", s.Label)
	if s.RunLine != "" {
		p("replayed on\t%s\n", s.RunLine)
	}
	if s.Readings == 0 {
		p("readings\tnone\n")
		return tw.Flush()
	}
	p("site hours covered\t%.2f\t%s to %s\n", s.SiteHours,
		s.SiteStart.In(zone).Format("2006-01-02 15:04"), s.SiteEnd.In(zone).Format("2006-01-02 15:04"))
	// A run on a grid connection has no dark time and no charge.
	solar := s.Grid == nil || s.Grid.Readings < s.Readings
	if solar {
		p("dark time, site hours\t%.2f\n", s.DarkHours)
	}
	p("GPU energy delivered, kWh\t%.2f\n", s.GPUEnergyKWh)
	for _, class := range classes(s) {
		p("  %s\t%.2f\n", class, s.EnergyByClassKWh[class])
	}
	if solar {
		p("lowest charge\t%.1f%%\tat %s\n", s.LowestChargePct, s.LowestChargeAt.In(zone).Format("2006-01-02 15:04"))
	}
	p("limit changes\t%d\n", s.LimitChanges)
	p("readings over budget\t%d\tof %d with a budget\n", s.OverBudget, s.BudgetReadings)
	if g := s.Grid; g != nil {
		limit := "none stored"
		if g.ConnectionLimitMW > 0 {
			limit = number(float64(g.ConnectionLimitMW)/1000) + " W"
		}
		p("connection limit\t%s\n", limit)
		p("readings over the connection limit\t%d\tof %d with a limit\n", g.Over, g.Readings-g.NoLimit)
		for _, o := range g.Spells {
			readings := "readings"
			if o.Readings == 1 {
				readings = "reading"
			}
			p("  over from %s\t%s\t%d %s, at most %s W over\n", o.Start.In(zone).Format("2006-01-02 15:04"),
				spellText(o.Duration()), o.Readings, readings, number(float64(o.PeakOverMW)/1000))
		}
		if g.NoLimit > 0 {
			p("readings with no connection limit\t%d\n", g.NoLimit)
		}
		p("other load, kWh\t%.2f\n", g.OtherKWh)
		p("spare energy, kWh\t%.2f\tthe connection limit less the other load\n", g.SpareKWh)
		p("compute used, kWh\t%.2f\t%s of the spare energy\n", g.ComputeKWh, shareText(g.SharePct()))
	}
	if len(s.Budgets) > 0 {
		// A table of its own, as the workloads are.
		if err := tw.Flush(); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(w)
		p("budget from outside\treceived\tended\twatts\tmet after\treadings over it\tfirm, kWh\tof full power\tflexible, kWh\tof full power\n")
		for _, b := range s.Budgets {
			p("  %s\t%s\t%s\t%s\t%s\t%d of %d\t%.2f\t%s\t%.2f\t%s\n", b.Name(),
				b.ReceivedSite.In(zone).Format("2006-01-02 15:04"), b.EndedText(zone, "2006-01-02 15:04"),
				number(float64(b.BudgetMW)/1000), b.MetText(), b.Over, b.Readings,
				b.FirmKWh, shareText(b.FirmSharePct()), b.FlexibleKWh, shareText(b.FlexibleSharePct()))
		}
	}
	if len(s.Workloads) == 0 {
		return tw.Flush()
	}
	// The list is a table of its own, so that a long pod name does not
	// move the numbers above.
	if err := tw.Flush(); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(w)
	p("energy by workload\tclass\tkWh\tshare\theld, hours\tidle, hours\n")
	for _, wl := range s.Workloads {
		p("  %s\t%s\t%.2f\t%.1f%%\t%.2f\t%.2f\n", wl.Name(), wl.Class, wl.EnergyKWh, wl.SharePct, wl.HeldHours, wl.IdleHours)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "idle GPU-hours  %.2f  the GPUs drew %.2f kWh while idle (use below %s%%)\n",
		s.IdleGPUHours, s.IdleEnergyKWh, strconv.FormatFloat(s.IdleBelowPct, 'f', -1, 64))
	if err != nil || s.Wakes == 0 {
		return err
	}
	_, err = fmt.Fprintf(w, "longest wake, site minutes  %.1f  of %d, from a released GPU's first work to its raised limit (%s)\n",
		s.LongestWakeMinutes, s.Wakes, s.LongestWakeWorkload)
	return err
}

// classes returns the classes a run has energy for: firm, flexible, then
// any other by name.
func classes(s Summary) []string {
	rank := map[string]int{"firm": 0, "flexible": 1}
	out := make([]string, 0, len(s.EnergyByClassKWh))
	for class := range s.EnergyByClassKWh {
		out = append(out, class)
	}
	sort.Slice(out, func(i, j int) bool {
		ri, iok := rank[out[i]]
		rj, jok := rank[out[j]]
		switch {
		case iok && jok:
			return ri < rj
		case iok != jok:
			return iok
		default:
			return out[i] < out[j]
		}
	})
	return out
}
