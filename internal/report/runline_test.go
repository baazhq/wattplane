// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"encoding/json"
	"testing"
)

func TestRunLine(t *testing.T) {
	l40s := []ModelCount{{Model: "NVIDIA L40S", Count: 8}}
	for _, tc := range []struct {
		name   string
		models []ModelCount
		gpus   int
		speed  float64
		want   string
	}{
		{"one model, ten minutes", l40s, 8, 144, "8 × L40S. One day replayed in 10 min."},
		{"two models", []ModelCount{{Model: "NVIDIA-A100", Count: 4}, {Model: "NVIDIA L40S", Count: 4}}, 8, 144, "4 × A100, 4 × L40S. One day replayed in 10 min."},
		{"real time", l40s, 8, 1, "8 × L40S. One day replayed in real time."},
		{"half an hour", l40s, 8, 48, "8 × L40S. One day replayed in 30 min."},
		{"an hour", l40s, 8, 24, "8 × L40S. One day replayed in 1 h."},
		{"an hour and a half", l40s, 8, 16, "8 × L40S. One day replayed in 1 h 30 min."},
		{"no models kept", nil, 8, 144, "8 GPUs. One day replayed in 10 min."},
		{"one GPU, no model", nil, 1, 144, "1 GPU. One day replayed in 10 min."},
		{"nothing kept", nil, 0, 0, ""},
		{"a model of another maker", []ModelCount{{Model: "Example X1", Count: 2}}, 2, 144, "2 × Example X1. One day replayed in 10 min."},
	} {
		if got := RunLine(tc.models, tc.gpus, tc.speed); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRunTag(t *testing.T) {
	for mode, want := range map[string]string{
		GPUModeSimulation: "Simulation", GPUModeReal: "Real GPUs, recorded day",
		GPUModeRealTestSwitch: "Real GPUs (test switch), recorded day", "": "", "other": "",
	} {
		if got := RunTag(mode); got != want {
			t.Errorf("RunTag(%q): got %q, want %q", mode, got, want)
		}
	}
}

func TestCountModels(t *testing.T) {
	got := CountModels([]string{"NVIDIA L40S", "NVIDIA A100", "NVIDIA L40S"})
	if len(got) != 2 || got[0] != (ModelCount{"NVIDIA A100", 1}) || got[1] != (ModelCount{"NVIDIA L40S", 2}) {
		t.Errorf("got %+v", got)
	}
}

func TestMetaRunLine(t *testing.T) {
	m := Meta{
		Sim: json.RawMessage(`{"speed": 144}`), GPUMode: GPUModeReal,
		GPUModels: []ModelCount{{Model: "NVIDIA L40S", Count: 8}},
	}
	if got, want := m.RunLine(), "Real GPUs, recorded day. 8 × L40S. One day replayed in 10 min."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// A run exported before any of it was kept says nothing.
	if got := (Meta{}).RunLine(); got != "" {
		t.Errorf("an old export: got %q, want nothing", got)
	}
}

func TestMetaRunLineWithTheTestSwitch(t *testing.T) {
	m := Meta{
		Sim: json.RawMessage(`{"speed": 144}`), GPUMode: GPUModeRealTestSwitch,
		GPUModels: []ModelCount{{Model: "NVIDIA L40S", Count: 8}},
	}
	if got, want := m.RunLine(), "Real GPUs (test switch), recorded day. 8 × L40S. One day replayed in 10 min."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
