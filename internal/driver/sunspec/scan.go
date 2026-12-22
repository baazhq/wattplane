// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package sunspec

import (
	"errors"
	"fmt"
	"strings"
)

// Reader reads holding registers (function code 3) at wire addresses.
type Reader interface {
	ReadHoldingRegisters(addr, quantity uint16) ([]uint16, error)
}

// MaxRegistersPerRead is the most registers one Modbus read may return.
const MaxRegistersPerRead = 125

const (
	// "SunS": the two registers at the start of a SunSpec map.
	_markerHi = 0x5375
	_markerLo = 0x6E53
	// ID of the block that ends the model chain.
	_endID = 0xFFFF
)

// baseAddresses are where a SunSpec map may start, in the order tried.
func baseAddresses() []uint16 { return []uint16{40000, 0, 50000} }

// ErrNoSunSpec means no base address held the SunSpec marker.
var ErrNoSunSpec = errors.New("sunspec: no SunS marker at any base address")

// Location is where one model sits in the register map.
type Location struct {
	ID     int
	Addr   uint16 // wire address of the model's ID register
	Length int    // L
}

// Scan finds the SunSpec marker and walks the model chain until the end
// block (ID 0xFFFF). It returns the base address and every model's location.
func Scan(r Reader) (uint16, []Location, error) {
	base, ok := uint16(0), false
	var tried []string
	for _, b := range baseAddresses() {
		w, err := r.ReadHoldingRegisters(b, 2)
		if err == nil && len(w) == 2 && w[0] == _markerHi && w[1] == _markerLo {
			base, ok = b, true
			break
		}
		switch {
		case err != nil:
			tried = append(tried, fmt.Sprintf("%d: %v", b, err))
		default:
			tried = append(tried, fmt.Sprintf("%d: %04x", b, w))
		}
	}
	if !ok {
		return 0, nil, fmt.Errorf("%w (%s)", ErrNoSunSpec, strings.Join(tried, "; "))
	}

	var locs []Location
	addr := int(base) + 2
	for {
		if addr+2 > 0x10000 {
			return base, locs, fmt.Errorf("sunspec: model chain runs past the end of the address space at %d", addr)
		}
		w, err := r.ReadHoldingRegisters(uint16(addr), 2)
		if err != nil {
			return base, locs, fmt.Errorf("sunspec: reading model header at %d: %w", addr, err)
		}
		if len(w) != 2 {
			return base, locs, fmt.Errorf("sunspec: model header at %d: got %d registers", addr, len(w))
		}
		if w[0] == _endID {
			return base, locs, nil
		}
		locs = append(locs, Location{ID: int(w[0]), Addr: uint16(addr), Length: int(w[1])})
		addr += 2 + int(w[1])
	}
}

// ReadRange reads n registers from addr, split into reads of at most
// MaxRegistersPerRead.
func ReadRange(r Reader, addr uint16, n int) ([]uint16, error) {
	out := make([]uint16, 0, n)
	for done := 0; done < n; {
		q := n - done
		if q > MaxRegistersPerRead {
			q = MaxRegistersPerRead
		}
		a := int(addr) + done
		w, err := r.ReadHoldingRegisters(uint16(a), uint16(q))
		if err != nil {
			return nil, fmt.Errorf("sunspec: reading %d registers at %d: %w", q, a, err)
		}
		if len(w) != q {
			return nil, fmt.Errorf("sunspec: reading %d registers at %d: got %d", q, a, len(w))
		}
		out = append(out, w...)
		done += q
	}
	return out, nil
}

// ReadModel reads and decodes the model at loc. For a model with no embedded
// definition it returns a Model with no points.
func ReadModel(r Reader, loc Location) (*Model, error) {
	def, ok := Def(loc.ID)
	if !ok {
		return &Model{ID: loc.ID, Addr: loc.Addr, Length: loc.Length, Group: &Group{}}, nil
	}
	words, err := ReadRange(r, loc.Addr, loc.Length+2)
	if err != nil {
		return nil, err
	}
	return Decode(def, loc.Addr, words)
}

// Device is every model found on a device.
type Device struct {
	Base   uint16
	Models []*Model
}

// ReadDevice scans the device and decodes every model on it.
func ReadDevice(r Reader) (*Device, error) {
	base, locs, err := Scan(r)
	if err != nil {
		return nil, err
	}
	d := &Device{Base: base}
	for _, loc := range locs {
		m, err := ReadModel(r, loc)
		if err != nil {
			return nil, err
		}
		d.Models = append(d.Models, m)
	}
	return d, nil
}

// Model returns the first model with this ID, or nil.
func (d *Device) Model(id int) *Model {
	for _, m := range d.Models {
		if m.ID == id {
			return m
		}
	}
	return nil
}
