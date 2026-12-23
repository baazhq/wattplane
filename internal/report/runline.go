// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

// What a run was replayed on, as run.json keeps it.
const (
	GPUModeSimulation = "simulation"
	GPUModeReal       = "real"
	// GPUModeRealTestSwitch: the servers reported real GPUs by the
	// agent's test switch, on simulated ones.
	GPUModeRealTestSwitch = "real_test_switch"
)

// The tag of a run. A run on real GPUs still has its power replayed from
// a recorded day, and its tag says so.
const (
	TagSimulation = "Simulation"
	TagRealRun    = "Real GPUs, recorded day"
	// TagTestSwitchRun is the tag of a run on simulated GPUs that
	// reported their power as real.
	TagTestSwitchRun = "Real GPUs (test switch), recorded day"
)

// ModelCount is one GPU model of a run's fleet with its count.
type ModelCount struct {
	Model string `json:"model"`
	Count int    `json:"count"`
}

// RunTag is the tag of a run on GPUs of mode: "Simulation" or "Real GPUs,
// recorded day". Empty for a run that kept no mode.
func RunTag(mode string) string {
	switch mode {
	case GPUModeSimulation:
		return TagSimulation
	case GPUModeReal:
		return TagRealRun
	case GPUModeRealTestSwitch:
		return TagTestSwitchRun
	default:
		return ""
	}
}

// ShortModel is a GPU model as the run line names it, without its maker:
// "L40S" for "NVIDIA L40S" and for "NVIDIA-L40S".
func ShortModel(model string) string {
	model = strings.TrimSpace(model)
	for _, maker := range []string{"NVIDIA", "Nvidia", "nvidia"} {
		if rest, ok := strings.CutPrefix(model, maker); ok {
			if rest = strings.TrimLeft(rest, " -_"); rest != "" {
				return rest
			}
		}
	}
	if model == "" {
		return "GPU"
	}
	return model
}

// CountModels counts the GPUs of each model, ordered by model.
func CountModels(models []string) []ModelCount {
	counts := map[string]int{}
	for _, m := range models {
		counts[m]++
	}
	out := make([]ModelCount, 0, len(counts))
	for model, n := range counts {
		out = append(out, ModelCount{Model: model, Count: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
	return out
}

// RunLine is the sentences after a run's tag: the fleet and the speed,
// such as "8 × L40S. One day replayed in 10 min." gpus is the number of
// GPUs of a run that kept no models, and speed the site seconds per real
// second. What a run did not keep is left out.
func RunLine(models []ModelCount, gpus int, speed float64) string {
	var parts []string
	switch {
	case len(models) > 0:
		var fleet []string
		for _, m := range models {
			fleet = append(fleet, fmt.Sprintf("%d × %s", m.Count, ShortModel(m.Model)))
		}
		parts = append(parts, strings.Join(fleet, ", ")+".")
	case gpus == 1:
		parts = append(parts, "1 GPU.")
	case gpus > 1:
		parts = append(parts, fmt.Sprintf("%d GPUs.", gpus))
	}
	if took := dayTakes(speed); took != "" {
		parts = append(parts, "One day replayed in "+took+".")
	}
	return strings.Join(parts, " ")
}

// dayTakes says how long a day of site time takes at speed: "10 min", "2
// h", "1 h 30 min" or, at the speed of the clock, "real time". Empty for
// no speed.
func dayTakes(speed float64) string {
	switch {
	case speed <= 0 || math.IsNaN(speed) || math.IsInf(speed, 0):
		return ""
	case speed == 1:
		return "real time"
	}
	minutes := int(math.Round(24 * 60 / speed))
	switch h, m := minutes/60, minutes%60; {
	case minutes < 1:
		return "under a minute"
	case h == 0:
		return fmt.Sprintf("%d min", m)
	case m == 0:
		return fmt.Sprintf("%d h", h)
	default:
		return fmt.Sprintf("%d h %d min", h, m)
	}
}

// RunLine is the run line of an exported run: its tag, then its fleet and
// its speed. The mode and the models are the servers' when the run was
// exported, and the speed the simulator's then.
func (m Meta) RunLine() string {
	var state struct {
		Speed float64 `json:"speed"`
	}
	if len(m.Sim) > 0 {
		_ = json.Unmarshal(m.Sim, &state)
	}
	gpus := 0
	for _, mc := range m.GPUModels {
		gpus += mc.Count
	}
	parts := []string{}
	if tag := RunTag(m.GPUMode); tag != "" {
		parts = append(parts, tag+".")
	}
	if line := RunLine(m.GPUModels, gpus, state.Speed); line != "" {
		parts = append(parts, line)
	}
	return strings.Join(parts, " ")
}
