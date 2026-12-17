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
	if s.Readings == 0 {
		p("readings\tnone\n")
		return tw.Flush()
	}
	p("site hours covered\t%.2f\t%s to %s\n", s.SiteHours,
		s.SiteStart.In(zone).Format("2006-01-02 15:04"), s.SiteEnd.In(zone).Format("2006-01-02 15:04"))
	p("dark time, site hours\t%.2f\n", s.DarkHours)
	p("GPU energy delivered, kWh\t%.2f\n", s.GPUEnergyKWh)
	for _, class := range classes(s) {
		p("  %s\t%.2f\n", class, s.EnergyByClassKWh[class])
	}
	p("lowest charge\t%.1f%%\tat %s\n", s.LowestChargePct, s.LowestChargeAt.In(zone).Format("2006-01-02 15:04"))
	p("limit changes\t%d\n", s.LimitChanges)
	p("readings over budget\t%d\tof %d with a budget\n", s.OverBudget, s.BudgetReadings)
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
