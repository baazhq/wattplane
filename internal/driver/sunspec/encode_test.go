// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package sunspec_test

import (
	"strings"
	"testing"

	"github.com/baazhq/wattplane/internal/driver/sunspec"
)

func mustDef(t *testing.T, id int) *sunspec.ModelDef {
	t.Helper()
	def, ok := sunspec.Def(id)
	if !ok {
		t.Fatalf("no definition of model %d", id)
	}
	return def
}

// What Encode writes, Decode reads back: values, scale factors, strings,
// repeating groups, and "not implemented" for every point left out.
func TestEncodeIsReadBackByDecode(t *testing.T) {
	def := mustDef(t, 160)
	words, err := sunspec.Encode(def, sunspec.Values{
		Points: map[string]any{"DCW_SF": -1, "N": 2},
		Groups: map[string][]sunspec.Values{"module": {
			{Points: map[string]any{"ID": 1, "IDStr": "PV 1", "DCW": 4275.5, "Tms": uint32(6_962_436)}},
			{Points: map[string]any{"ID": 2, "DCW": 0.0}},
		}},
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	// ID, L, 8 registers of the model's own points and 2 inputs of 20.
	if len(words) != 50 || words[0] != 160 || words[1] != 48 {
		t.Fatalf("got %d registers starting %v, want 50 starting [160 48]", len(words), words[:2])
	}

	m, err := sunspec.Decode(def, 40176, words)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	inputs := m.Instances("module")
	if len(inputs) != 2 {
		t.Fatalf("got %d inputs, want 2", len(inputs))
	}
	if p := inputs[0].Point("DCW"); !p.Valid() || p.Value != 4275.5 || p.Raw != 42755 || p.SF != -1 {
		t.Errorf("input 1 DCW = %+v, want 4275.5 as 42755 x 10^-1", p)
	}
	if p := inputs[0].Point("Tms"); !p.Valid() || p.Raw != 6_962_436 {
		t.Errorf("input 1 Tms = %+v, want 6962436", p)
	}
	if p := inputs[0].Point("IDStr"); p.Str != "PV 1" {
		t.Errorf("input 1 IDStr = %q, want %q", p.Str, "PV 1")
	}
	if p := inputs[1].Point("DCW"); !p.Valid() || p.Value != 0 {
		t.Errorf("input 2 DCW = %+v, want a valid 0", p)
	}
	// Left out: not implemented, each in its type's own way.
	for _, name := range []string{"Tms", "DCA", "DCWH", "Tmp", "DCSt", "IDStr"} {
		if p := inputs[1].Point(name); p == nil || p.Valid() {
			t.Errorf("input 2 %s = %+v, want not implemented", name, p)
		}
	}
	if p := m.Point("DCA_SF"); p.Implemented {
		t.Errorf("DCA_SF = %+v, want not implemented", p)
	}
}

func TestEncodeSignedAndFixedGroups(t *testing.T) {
	def := mustDef(t, 103)
	words, err := sunspec.Encode(def, sunspec.Values{Points: map[string]any{"W": -1234.0, "W_SF": 1, "St": 4}})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	m, err := sunspec.Decode(def, 40070, words)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	// -1234 at 10^1 rounds to -123 tens.
	if p := m.Point("W"); !p.Valid() || p.Raw != -123 || p.Value != -1230 {
		t.Errorf("W = %+v, want -1230 as -123 x 10^1", p)
	}
	if p := m.Point("St"); !p.Valid() || p.Raw != 4 {
		t.Errorf("St = %+v, want 4", p)
	}
	if m.Length != 50 {
		t.Errorf("L = %d, want 50, the length of model 103", m.Length)
	}
}

func TestEncodeTurnsDownWhatItCannotWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		model  int
		values sunspec.Values
		want   string
	}{
		"no such point":      {124, sunspec.Values{Points: map[string]any{"Charge": 50.0}}, "no point Charge"},
		"no scale factor":    {124, sunspec.Values{Points: map[string]any{"ChaState": 50.0}}, "ChaState_SF"},
		"too large":          {124, sunspec.Values{Points: map[string]any{"ChaState": 700.0, "ChaState_SF": -2}}, "does not fit"},
		"negative unsigned":  {124, sunspec.Values{Points: map[string]any{"ChaState": -1.0, "ChaState_SF": 0}}, "does not fit"},
		"string in a number": {124, sunspec.Values{Points: map[string]any{"ChaSt": "full"}}, "needs a number"},
		"number in a string": {1, sunspec.Values{Points: map[string]any{"Mn": 7}}, "needs a string"},
		"string too long":    {1, sunspec.Values{Points: map[string]any{"Vr": "a version far too long"}}, "longer than"},
		"no such group":      {124, sunspec.Values{Groups: map[string][]sunspec.Values{"module": {{}}}}, "no group module"},
	} {
		_, err := sunspec.Encode(mustDef(t, tc.model), tc.values)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tc.want)
		}
	}
}

func TestFitSFKeepsTheMostDecimalsThatFit(t *testing.T) {
	for _, tc := range []struct {
		pointType string
		largest   float64
		want      int
	}{
		{"uint16", 100, -2},    // 10000
		{"uint16", 6000, -1},   // 60000
		{"uint16", 6554, 0},    // 65540 would not fit
		{"uint16", 32000, 0},   // 32000
		{"uint16", 700000, 2},  // 7000
		{"int16", 5000, 0},     // 50000 would not fit in a signed register
		{"int16", 15000, 0},    // 15000
		{"int16", 40000, 1},    // 4000
		{"uint32", 1e9, 0},     // well inside
		{"int16", -3000, -1},   // by size, not sign
		{"uint16", 0, -2},      // nothing to fit
		{"uint16", 655.34, -2}, // 65534, the largest raw value
	} {
		got, err := sunspec.FitSF(tc.pointType, tc.largest)
		if err != nil || got != tc.want {
			t.Errorf("FitSF(%s, %v) = %d, %v; want %d", tc.pointType, tc.largest, got, err, tc.want)
		}
	}
	if _, err := sunspec.FitSF("uint16", 1e12); err == nil {
		t.Error("FitSF(uint16, 1e12): want an error")
	}
	if _, err := sunspec.FitSF("string", 1); err == nil {
		t.Error("FitSF(string, 1): want an error")
	}
}
