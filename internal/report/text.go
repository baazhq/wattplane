package report

import (
	"fmt"
	"io"
	"sort"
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
	return tw.Flush()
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
