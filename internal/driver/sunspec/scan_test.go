// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package sunspec

import (
	"errors"
	"math"
	"testing"
)

// memReader serves a block of registers and fails outside it.
type memReader struct {
	start uint16
	words []uint16
	reads []uint16 // quantities requested
}

var errAddr = errors.New("illegal data address")

func (m *memReader) ReadHoldingRegisters(addr, q uint16) ([]uint16, error) {
	m.reads = append(m.reads, q)
	if q > MaxRegistersPerRead {
		return nil, errors.New("too many registers")
	}
	s, e := int(addr)-int(m.start), int(addr)-int(m.start)+int(q)
	if s < 0 || e > len(m.words) {
		return nil, errAddr
	}
	return append([]uint16(nil), m.words[s:e]...), nil
}

func block(id, length int, body ...uint16) []uint16 {
	w := []uint16{uint16(id), uint16(length)}
	w = append(w, body...)
	for len(w) < length+2 {
		w = append(w, 0)
	}
	return w
}

func TestScanFallsBackToBaseZero(t *testing.T) {
	words := []uint16{0x5375, 0x6E53}
	words = append(words, block(1, 66)...)
	words = append(words, block(999, 3)...) // no definition: skipped over
	words = append(words, 0xFFFF, 0)
	r := &memReader{start: 0, words: words}
	base, locs, err := Scan(r)
	if err != nil {
		t.Fatal(err)
	}
	if base != 0 {
		t.Errorf("base %d, want 0", base)
	}
	want := []Location{{ID: 1, Addr: 2, Length: 66}, {ID: 999, Addr: 70, Length: 3}}
	if len(locs) != len(want) || locs[0] != want[0] || locs[1] != want[1] {
		t.Errorf("locations %v, want %v", locs, want)
	}
}

func TestScanNoMarker(t *testing.T) {
	r := &memReader{start: 40000, words: []uint16{1, 2, 3}}
	if _, _, err := Scan(r); !errors.Is(err, ErrNoSunSpec) {
		t.Errorf("err %v, want ErrNoSunSpec", err)
	}
}

func TestReadRangeSplits(t *testing.T) {
	words := make([]uint16, 300)
	for i := range words {
		words[i] = uint16(i)
	}
	r := &memReader{start: 100, words: words}
	got, err := ReadRange(r, 100, 300)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 300 || got[299] != 299 {
		t.Fatalf("got %d words", len(got))
	}
	if len(r.reads) != 3 || r.reads[0] != 125 || r.reads[1] != 125 || r.reads[2] != 50 {
		t.Errorf("reads %v, want [125 125 50]", r.reads)
	}
}

func TestDecodeScaleAndMissing(t *testing.T) {
	def, ok := Def(124)
	if !ok {
		t.Fatal("no model 124")
	}
	// 24 registers after ID/L; see the model 124 definition for order.
	body := make([]uint16, 24)
	for i := range body {
		body[i] = 0xFFFF
	}
	body[6] = 620     // ChaState
	body[20] = 0xFFFF // ChaState_SF = -1
	body[19] = 0x8000 // MinRsvPct_SF not implemented
	body[5] = 100     // MinRsvPct
	m, err := Decode(def, 40150, block(124, 24, body...))
	if err != nil {
		t.Fatal(err)
	}
	if v := m.Point("ChaState").Value; v != 62.0 {
		t.Errorf("ChaState %v, want 62", v)
	}
	if p := m.Point("MinRsvPct"); !p.Implemented || p.Valid() || !math.IsNaN(p.Value) {
		t.Errorf("MinRsvPct with missing SF: implemented=%v valid=%v value=%v", p.Implemented, p.Valid(), p.Value)
	}
	if p := m.Point("WChaMax"); p.Implemented {
		t.Errorf("WChaMax 0xFFFF should be not implemented")
	}
	if p := m.Point("ChaState"); p.Addr != 40158 {
		t.Errorf("ChaState addr %d, want 40158", p.Addr)
	}
}

func TestDecodeRepeatingGroupFromLength(t *testing.T) {
	def, _ := Def(160)
	body := make([]uint16, 8+3*20)
	body[5] = 3 // N
	m, err := Decode(def, 40176, block(160, len(body), body...))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(m.Instances("module")); n != 3 {
		t.Errorf("%d modules, want 3", n)
	}
	if m.Groups[2].Index != 3 || m.Groups[2].Point("DCW").Addr != 40237 {
		t.Errorf("module 3: index %d, DCW addr %d", m.Groups[2].Index, m.Groups[2].Point("DCW").Addr)
	}
}

func TestEmbeddedModels(t *testing.T) {
	for _, id := range []int{1, 103, 120, 124, 160, 203, 802} {
		if _, ok := Def(id); !ok {
			t.Errorf("model %d not embedded", id)
		}
	}
}
