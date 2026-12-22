// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package dcgm

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestEveryKindFleetHasItsRow: the GPU a fleet of the kind cluster names
// is a row of the built-in profiles, with the fleet's range of limits.
// Under another name the agent would use the default row without a word.
func TestEveryKindFleetHasItsRow(t *testing.T) {
	files, err := filepath.Glob("../../../deploy/kind/fleets/*.env")
	if err != nil || len(files) < 2 {
		t.Fatalf("fleet files: %v, %v", files, err)
	}
	profiles, err := BuiltinProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		fleet := map[string]string{}
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if k, v, ok := strings.Cut(sc.Text(), "="); ok && !strings.HasPrefix(k, "#") {
				fleet[k] = v
			}
		}
		f.Close()
		if want := strings.TrimSuffix(filepath.Base(file), ".env"); fleet["FLEET"] != want {
			t.Errorf("%s: FLEET is %q, want the file's name %q", file, fleet["FLEET"], want)
		}
		p, ok := profiles[fleet["GPU_PRODUCT"]]
		if !ok {
			t.Errorf("%s: GPU_PRODUCT %q is no row of profiles.yaml", file, fleet["GPU_PRODUCT"])
			continue
		}
		minW, _ := strconv.ParseInt(fleet["GPU_MIN_W"], 10, 64)
		maxW, _ := strconv.ParseInt(fleet["GPU_MAX_W"], 10, 64)
		if p.MinLimitMW != minW*1000 || p.MaxLimitMW != maxW*1000 {
			t.Errorf("%s: limits %d to %d W, and the row of %s has %d to %d mW",
				file, minW, maxW, fleet["GPU_PRODUCT"], p.MinLimitMW, p.MaxLimitMW)
		}
	}
}
