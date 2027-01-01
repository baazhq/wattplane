// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ClassUnspecified is the class of a sample whose agent reported none.
const ClassUnspecified = "unspecified"

// Summary is the numbers of one run.
type Summary struct {
	Label string
	// RunLine says what the run was replayed on and how fast, such as
	// "Simulation. 8 × L40S. One day replayed in 10 min." Empty for a run
	// exported before that was kept.
	RunLine string
	// Readings is the number of good supply readings.
	Readings int
	// SiteStart and SiteEnd are the site time of the first and the last
	// good reading.
	SiteStart, SiteEnd time.Time
	// SiteHours is the site time the readings cover.
	SiteHours float64
	// DarkHours is the site time during which the inverters reported the
	// battery empty and no output.
	DarkHours float64
	// GPUEnergyKWh is what the GPUs drew, over site time, counting
	// nothing while dark. EnergyByClassKWh splits it by workload class.
	GPUEnergyKWh     float64
	EnergyByClassKWh map[string]float64
	// LowestChargePct is the lowest charge of any reading, and
	// LowestChargeAt the site time of the first reading that had it.
	LowestChargePct float64
	LowestChargeAt  time.Time
	// LimitChanges is the number of times a GPU's limit was changed.
	LimitChanges int
	// BudgetReadings is the number of readings that have a budget, and
	// OverBudget how many of them had base power plus the sum of the
	// GPUs' limits above it.
	BudgetReadings int
	OverBudget     int
	// Workloads is where the GPU energy went, one entry per workload,
	// the one with the most energy first.
	Workloads []Workload
	// IdleBelowPct is the use below which a GPU counted as idle: the
	// run's controller.idle_below setting, or DefaultIdleBelowPct.
	IdleBelowPct float64
	// IdleGPUHours is the site time GPUs were idle, added up over the
	// GPUs, and IdleEnergyKWh what they drew in that time. Both count
	// GPUs with no workload too, and nothing while dark.
	IdleGPUHours  float64
	IdleEnergyKWh float64
	// Wakes counts the times a GPU whose power had been released went
	// back to work and was raised again. LongestWakeMinutes is the
	// longest of them, in site minutes from the reading at which the GPU
	// first worked again to the one at which it enforced the limit it
	// was raised to, and LongestWakeWorkload the workload it was.
	Wakes               int
	LongestWakeMinutes  float64
	LongestWakeWorkload string
	// Budgets is the budgets from outside that were in force during the
	// run, oldest first. Empty for a run that had none.
	Budgets []BudgetSummary
	// Grid is the numbers of a run on a grid connection: nil for a run
	// with no reading of a meter. Such a run has no dark time and no
	// charge: DarkHours and LowestChargePct count the readings of
	// inverters only.
	Grid *GridSummary
}

// The reasons of the site controller's decisions about idle GPUs.
const (
	reasonIdleRelease = "idle_release"
	reasonIdleWake    = "idle_wake"
)

// wakes counts the wakes of released GPUs on a timeline and finds the
// longest. A wake starts at the first reading, after a decision released
// the GPU, at which the GPU's use is at or above idleBelow. It ends at the
// first reading, from the decision that raised it on, at which the GPU
// enforces the limit of that decision or more.
func (s *Summary) wakes(run *Run, tl timeline, gpus map[string][]*Sample) {
	type decided struct{ released, raised []*Decision }
	at := map[int64]map[string]*decided{}
	for i := range run.Decisions {
		d := &run.Decisions[i]
		if d.Reason != reasonIdleRelease && d.Reason != reasonIdleWake {
			continue
		}
		if at[d.ReadingID] == nil {
			at[d.ReadingID] = map[string]*decided{}
		}
		key := d.GPU
		if at[d.ReadingID][key] == nil {
			at[d.ReadingID][key] = &decided{}
		}
		if d.Reason == reasonIdleRelease {
			at[d.ReadingID][key].released = append(at[d.ReadingID][key].released, d)
		} else {
			at[d.ReadingID][key].raised = append(at[d.ReadingID][key].raised, d)
		}
	}
	if len(at) == 0 {
		return
	}
	type state struct {
		released bool
		// since is when the released GPU first worked again, and target
		// the limit it was raised to. Zero before either.
		since  time.Time
		target int64
	}
	states := map[string]*state{}
	for _, p := range tl {
		for key, samples := range gpus {
			st := states[key]
			if st == nil {
				st = &state{}
				states[key] = st
			}
			if d := at[p.r.ID][key]; d != nil {
				if len(d.released) > 0 {
					*st = state{released: true}
				}
				for _, raise := range d.raised {
					if st.released {
						st.target = raise.NewLimitMW
					}
				}
			}
			sm := sampleAt(samples, p.r.RecordedAt)
			if sm == nil || !st.released {
				continue
			}
			if st.since.IsZero() && sm.UtilizationPct >= s.IdleBelowPct {
				st.since = p.site
			}
			if st.target > 0 && sm.EnforcedLimitMW >= st.target {
				if st.since.IsZero() {
					st.since = p.site
				}
				s.Wakes++
				if minutes := p.site.Sub(st.since).Minutes(); s.Wakes == 1 || minutes > s.LongestWakeMinutes {
					s.LongestWakeMinutes = minutes
					s.LongestWakeWorkload = Workload{Namespace: sm.PodNamespace, Pod: sm.PodName}.Name()
				}
				*st = state{}
			}
		}
	}
}

// Workload is one workload's part of a run: a pod, whatever GPUs it was
// on. The GPUs that had no pod are one entry with no namespace and no pod.
type Workload struct {
	Namespace string
	Pod       string
	// Class is the class of the workload's latest sample.
	Class string
	// EnergyKWh is what the workload's GPUs drew, and SharePct its share
	// of all GPU energy, in percent.
	EnergyKWh float64
	SharePct  float64
	// HeldHours is the site time the workload held a GPU, added up over
	// its GPUs. IdleHours is the part of it in which the GPU was idle,
	// and IdleEnergyKWh what the GPU drew then.
	HeldHours     float64
	IdleHours     float64
	IdleEnergyKWh float64
}

// NoWorkload is the name of the entry for the GPUs that had no pod.
const NoWorkload = "no workload"

// Name is the workload's namespace and pod, or NoWorkload.
func (w Workload) Name() string {
	if w.Pod == "" {
		return NoWorkload
	}
	return w.Namespace + "/" + w.Pod
}

// KeyIdleBelow is the setting that says below which use a GPU is idle.
const KeyIdleBelow = "controller.idle_below"

// DefaultIdleBelowPct is the use below which a GPU is idle when the run
// has no controller.idle_below setting.
const DefaultIdleBelowPct = 5.0

// idleBelow returns the run's controller.idle_below, the stored value
// before the default, or DefaultIdleBelowPct if the run has neither.
func idleBelow(run *Run) float64 {
	for _, s := range run.Settings {
		if s.Key != KeyIdleBelow {
			continue
		}
		for _, text := range []string{s.Value, s.Default} {
			v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "%")), 64)
			if err == nil && v >= 0 {
				return v
			}
		}
	}
	return DefaultIdleBelowPct
}

// point is one good supply reading on the run's two clocks.
type point struct {
	r    *Reading
	site time.Time
	dark bool
}

// timeline is the run's good readings in the order they were stored. It
// turns real time into site time: rows of other tables are joined to the
// reading stored nearest to them, on recorded_at, the clock they share.
type timeline []point

func newTimeline(run *Run) timeline { return timelineOf(run, false) }

// timelineOf is the run's readings in the order they were stored: the
// good ones, and with failed those of a read that failed too.
func timelineOf(run *Run, failed bool) timeline {
	tl := make(timeline, 0, len(run.Readings))
	for i := range run.Readings {
		r := &run.Readings[i]
		if r.Error != "" && !failed {
			continue
		}
		site := r.SiteTime
		if site.IsZero() {
			// An inverter with no clock: the site's time is real time.
			site = r.ReadAt
		}
		tl = append(tl, point{r: r, site: site, dark: isDark(r)})
	}
	sort.SliceStable(tl, func(i, j int) bool {
		if !tl[i].r.RecordedAt.Equal(tl[j].r.RecordedAt) {
			return tl[i].r.RecordedAt.Before(tl[j].r.RecordedAt)
		}
		return tl[i].r.ID < tl[j].r.ID
	})
	return tl
}

// isDark reports whether every inverter said its battery was empty and the
// site put out nothing.
func isDark(r *Reading) bool {
	if len(r.BatteryStates) == 0 || r.LoadMW != 0 {
		return false
	}
	for _, s := range r.BatteryStates {
		if s != BatteryEmpty {
			return false
		}
	}
	return true
}

// Zone returns the time zone the simulator's site keeps its clock in, from
// the site time in its /state, or UTC if there is none.
func (m Meta) Zone() *time.Location {
	var state struct {
		SiteTime time.Time `json:"site_time"`
	}
	if len(m.Sim) == 0 || json.Unmarshal(m.Sim, &state) != nil || state.SiteTime.IsZero() {
		return time.UTC
	}
	return state.SiteTime.Location()
}

// Summarize works out the numbers of a run.
func Summarize(run *Run) Summary {
	s := Summary{Label: run.Meta.Label, RunLine: run.Meta.RunLine(), EnergyByClassKWh: map[string]float64{}}
	tl := newTimeline(run)
	s.Readings = len(tl)
	for _, d := range run.Decisions {
		if d.NewLimitMW != d.OldLimitMW {
			s.LimitChanges++
		}
	}
	if len(tl) == 0 {
		return s
	}

	s.SiteStart, s.SiteEnd = tl[0].site, tl[len(tl)-1].site
	s.SiteHours = s.SiteEnd.Sub(s.SiteStart).Hours()
	s.LowestChargePct = math.Inf(1)
	for i, p := range tl {
		// A reading stands until the next one.
		if p.dark && i+1 < len(tl) {
			s.DarkHours += tl[i+1].site.Sub(p.site).Hours()
		}
		if !p.r.Meter() && p.r.MinSoCPct < s.LowestChargePct {
			s.LowestChargePct, s.LowestChargeAt = p.r.MinSoCPct, p.site
		}
	}
	if math.IsInf(s.LowestChargePct, 1) {
		// Every reading was of a meter.
		s.LowestChargePct = 0
	}

	s.IdleBelowPct = idleBelow(run)
	type podKey struct{ namespace, pod string }
	workloads := map[podKey]*Workload{}
	gpus := samplesByGPU(run)
	for i := 0; i+1 < len(tl); i++ {
		if tl[i].dark {
			continue
		}
		// A reading stands until the next one, and so does what each GPU
		// drew when it was taken.
		hours := tl[i+1].site.Sub(tl[i].site).Hours()
		for _, samples := range gpus {
			sm := sampleAt(samples, tl[i].r.RecordedAt)
			if sm == nil {
				continue
			}
			kwh := float64(sm.PowerDrawMW) / 1e6 * hours
			s.GPUEnergyKWh += kwh
			s.EnergyByClassKWh[classOf(sm.Class)] += kwh

			key := podKey{sm.PodNamespace, sm.PodName}
			if sm.PodName == "" {
				key = podKey{}
			}
			w := workloads[key]
			if w == nil {
				w = &Workload{Namespace: key.namespace, Pod: key.pod}
				workloads[key] = w
			}
			// The readings are in order, so the last one seen is the
			// latest.
			w.Class = classOf(sm.Class)
			w.EnergyKWh += kwh
			w.HeldHours += hours
			if sm.UtilizationPct < s.IdleBelowPct {
				w.IdleHours += hours
				w.IdleEnergyKWh += kwh
				s.IdleGPUHours += hours
				s.IdleEnergyKWh += kwh
			}
		}
	}
	for _, w := range workloads {
		if s.GPUEnergyKWh > 0 {
			w.SharePct = w.EnergyKWh / s.GPUEnergyKWh * 100
		}
		s.Workloads = append(s.Workloads, *w)
	}
	sort.Slice(s.Workloads, func(i, j int) bool {
		a, b := s.Workloads[i], s.Workloads[j]
		if a.EnergyKWh != b.EnergyKWh {
			return a.EnergyKWh > b.EnergyKWh
		}
		return a.Name() < b.Name()
	})

	s.wakes(run, tl, gpus)
	totals := limitTotals(run, tl)
	s.Grid = gridSummary(run, tl, gpus)
	s.BudgetReadings, s.OverBudget = overBudget(tl, totals)
	s.Budgets = outsideBudgets(run, tl, gpus, totals)
	return s
}

func classOf(class string) string {
	if class == "" {
		return ClassUnspecified
	}
	return class
}

// _sampleMaxAge is how far in real time a GPU's sample may be from a
// reading and still say what the GPU drew then. A GPU whose agent stopped
// reporting is not counted on.
const _sampleMaxAge = 30 * time.Second

// sampleAt returns the sample stored nearest to t, the earlier one of two
// equally near, or nil if none is within _sampleMaxAge. samples are in the
// order they were stored.
func sampleAt(samples []*Sample, t time.Time) *Sample {
	if len(samples) == 0 {
		return nil
	}
	i := sort.Search(len(samples), func(i int) bool { return !samples[i].RecordedAt.Before(t) })
	switch {
	case i == len(samples):
		i--
	case i > 0 && samples[i].RecordedAt.Sub(t) >= t.Sub(samples[i-1].RecordedAt):
		i--
	}
	if d := samples[i].RecordedAt.Sub(t); d > _sampleMaxAge || d < -_sampleMaxAge {
		return nil
	}
	return samples[i]
}

// samplesByGPU returns each GPU's samples in the order they were stored.
func samplesByGPU(run *Run) map[string][]*Sample {
	out := make(map[string][]*Sample)
	for i := range run.Samples {
		sm := &run.Samples[i]
		out[sm.GPU] = append(out[sm.GPU], sm)
	}
	for _, samples := range out {
		sort.SliceStable(samples, func(i, j int) bool {
			if !samples[i].RecordedAt.Equal(samples[j].RecordedAt) {
				return samples[i].RecordedAt.Before(samples[j].RecordedAt)
			}
			return samples[i].ID < samples[j].ID
		})
	}
	return out
}

// overBudget counts the readings that have a budget, and those of them
// where the nodes' base power plus the sum of the limits wanted for the
// GPUs, once the decisions made on the reading are counted, was above the
// budget. totals is limitTotals of the same timeline.
func overBudget(tl timeline, totals []int64) (withBudget, over int) {
	for i, p := range tl {
		if p.r.BudgetMW == nil {
			continue
		}
		withBudget++
		if totals[i] > *p.r.BudgetMW {
			over++
		}
	}
	return withBudget, over
}

// limitTotals returns, for each reading of the timeline, the nodes' base
// power plus the sum of the limits wanted for the GPUs once the decisions
// made on the reading are counted, in milliwatts.
func limitTotals(run *Run, tl timeline) []int64 {
	// The limit each GPU starts the run with: what its first decision
	// changed it from, or with no decision what its first sample says.
	limits := make(map[string]int64)
	decisions := make([]*Decision, len(run.Decisions))
	for i := range run.Decisions {
		decisions[i] = &run.Decisions[i]
	}
	sort.SliceStable(decisions, func(i, j int) bool { return decisions[i].ID < decisions[j].ID })
	for _, d := range decisions {
		if _, ok := limits[d.GPU]; !ok {
			limits[d.GPU] = d.OldLimitMW
		}
	}
	for gpu, samples := range samplesByGPU(run) {
		if _, ok := limits[gpu]; ok || len(samples) == 0 {
			continue
		}
		limits[gpu] = samples[0].DesiredLimitMW
		if limits[gpu] == 0 {
			limits[gpu] = samples[0].EnforcedLimitMW
		}
	}

	base := basePower(run, tl)
	totals := make([]int64, len(tl))
	var nextDecision int
	for i, p := range tl {
		for ; nextDecision < len(decisions) && decisions[nextDecision].ReadingID <= p.r.ID; nextDecision++ {
			limits[decisions[nextDecision].GPU] = decisions[nextDecision].NewLimitMW
		}
		totals[i] = base[i]
		for _, mw := range limits {
			totals[i] += mw
		}
	}
	return totals
}

// basePower returns, for each reading of the timeline, the sum of the
// nodes' base power as it was stored then, in milliwatts. A node's first
// reading counts from the start of the run.
func basePower(run *Run, tl timeline) []int64 {
	power := make([]*NodePower, len(run.NodePower))
	for i := range run.NodePower {
		power[i] = &run.NodePower[i]
	}
	sort.SliceStable(power, func(i, j int) bool { return power[i].RecordedAt.Before(power[j].RecordedAt) })
	base := make(map[string]int64)
	for _, p := range power {
		if _, ok := base[p.Cluster+"/"+p.Node]; !ok {
			base[p.Cluster+"/"+p.Node] = p.BasePowerMW
		}
	}
	out := make([]int64, len(tl))
	var next int
	for i, p := range tl {
		for ; next < len(power) && !power[next].RecordedAt.After(p.r.RecordedAt); next++ {
			base[power[next].Cluster+"/"+power[next].Node] = power[next].BasePowerMW
		}
		for _, mw := range base {
			out[i] += mw
		}
	}
	return out
}
