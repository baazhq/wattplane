// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every trace file the console lists says where it is from: an https
// link, a caption of ten words or fewer, and a licence. sample-day.csv is
// made up; it is for the tests and is not listed.
func TestEveryListedTraceFileSaysWhereItIsFrom(t *testing.T) {
	files, err := filepath.Glob("../../testdata/traces/*.csv")
	if err != nil || len(files) < 30 {
		t.Fatalf("%d trace files, %v", len(files), err)
	}
	for _, path := range files {
		name := filepath.Base(path)
		if name == "sample-day.csv" {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := map[string]string{}
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(line, "# ") {
				break
			}
			key, value, _ := strings.Cut(strings.TrimPrefix(line, "# "), ": ")
			lines[key] = value
		}
		if link := lines["source_url"]; !strings.HasPrefix(link, "https://") || sourceURL(link) != link {
			t.Errorf("%s: source_url %q, want an https link", name, link)
		}
		if c := lines["caption"]; c == "" || len(strings.Fields(c)) > 10 {
			t.Errorf("%s: caption %q, want one of ten words or fewer", name, c)
		}
		if lines["licence"] == "" {
			t.Errorf("%s: no licence line", name)
		}
	}
}
