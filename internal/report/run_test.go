// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package report

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"testing"
)

// A sample's pod is written to gpu_samples.csv and read back, and a sample
// with no pod reads back with none.
func TestASamplesPodIsWrittenAndReadBack(t *testing.T) {
	run := handWorked()
	run.Samples[0].PodNamespace, run.Samples[0].PodName = "demo", "work-1"
	dir := t.TempDir()
	if err := Write(dir, run); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(got.Samples) != len(run.Samples) {
		t.Fatalf("%d samples, want %d", len(got.Samples), len(run.Samples))
	}
	if s := got.Samples[0]; s.PodNamespace != "demo" || s.PodName != "work-1" {
		t.Errorf("first sample = %+v, want the pod demo/work-1", s)
	}
	if s := got.Samples[1]; s.PodNamespace != "" || s.PodName != "" {
		t.Errorf("second sample = %+v, want no pod", s)
	}

	// The two columns are the last of the file.
	header := readCSV(t, filepath.Join(dir, FileGPUSamples))[0]
	if n := len(header); header[n-2] != "pod_namespace" || header[n-1] != "pod_name" {
		t.Errorf("header ends with %q, want pod_namespace and pod_name", header[n-2:])
	}
}

// A run exported before samples carried the pod has no such columns. It
// still loads, with no pod on any sample and every other cell as it was.
func TestARunExportedBeforeThePodColumnsLoads(t *testing.T) {
	run := handWorked()
	dir := t.TempDir()
	if err := Write(dir, run); err != nil {
		t.Fatalf("write: %v", err)
	}
	path := filepath.Join(dir, FileGPUSamples)
	rows := readCSV(t, path)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := csv.NewWriter(f)
	for _, row := range rows {
		if err := w.Write(row[:len(row)-2]); err != nil {
			t.Fatal(err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := Load(dir)
	if err != nil {
		t.Fatalf("load a run with no pod columns: %v", err)
	}
	if len(got.Samples) != len(run.Samples) {
		t.Fatalf("%d samples, want %d", len(got.Samples), len(run.Samples))
	}
	for i, s := range got.Samples {
		if s.PodNamespace != "" || s.PodName != "" {
			t.Errorf("sample %d = %+v, want no pod", i, s)
		}
		if s.GPU != run.Samples[i].GPU || s.PowerDrawMW != run.Samples[i].PowerDrawMW || s.Class != run.Samples[i].Class {
			t.Errorf("sample %d = %+v, want the GPU, draw and class of %+v", i, s, run.Samples[i])
		}
	}
}

func readCSV(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
