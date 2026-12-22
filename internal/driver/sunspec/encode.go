// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package sunspec

import (
	"fmt"
	"math"
)

// Values is what to put in one instance of a group when encoding it.
type Values struct {
	// Points holds values by point name. A number is the point's value in
	// its units, as Point.Value is after decoding: the encoder divides it
	// by the point's scale factor. A string is for a string point. A scale
	// factor point takes its exponent. A point with no entry is encoded as
	// not implemented. ID and L are filled in by the encoder.
	Points map[string]any
	// Groups holds the instances of each nested group, by group name.
	Groups map[string][]Values
}

// Encode builds the registers of a model from the definition the decoder
// uses, so that Decode of the result gives the values back. The result
// starts with the model's ID and L registers.
//
// A value that needs a scale factor is an error unless the scale factor has
// a value too, in the same group or one that encloses it.
func Encode(def *ModelDef, v Values) ([]uint16, error) {
	e := encoder{}
	e.group(&def.Group, v, nil, true)
	if e.err != nil {
		return nil, fmt.Errorf("sunspec: encode model %d: %w", def.ID, e.err)
	}
	e.words[0] = uint16(def.ID)
	e.words[1] = uint16(len(e.words) - 2)
	return e.words, nil
}

type encoder struct {
	words []uint16
	err   error
}

// scope is the values of a group and of the groups that enclose it, for
// finding a scale factor.
type scope struct {
	values Values
	parent *scope
}

func (s *scope) lookup(name string) (any, bool) {
	for cur := s; cur != nil; cur = cur.parent {
		if v, ok := cur.values.Points[name]; ok {
			return v, true
		}
	}
	return nil, false
}

func (e *encoder) group(gd *GroupDef, v Values, parent *scope, top bool) {
	sc := &scope{values: v, parent: parent}

	known := make(map[string]struct{}, len(gd.Points))
	for i := range gd.Points {
		pd := &gd.Points[i]
		known[pd.Name] = struct{}{}
		val, given := v.Points[pd.Name]
		if top && i < 2 {
			// ID and L: Encode fills them in once the length is known.
			given = false
		}
		w, err := encodePoint(pd, val, given, sc)
		if err != nil && e.err == nil {
			e.err = fmt.Errorf("point %s: %w", pd.Name, err)
		}
		e.words = append(e.words, w...)
	}
	for name := range v.Points {
		if _, ok := known[name]; !ok && e.err == nil {
			e.err = fmt.Errorf("group %s has no point %s", gd.Name, name)
		}
	}

	groups := make(map[string]struct{}, len(gd.Groups))
	for i := range gd.Groups {
		sg := &gd.Groups[i]
		groups[sg.Name] = struct{}{}
		instances := v.Groups[sg.Name]
		if n, fixed := sg.fixedCount(); fixed && len(instances) != n && e.err == nil {
			e.err = fmt.Errorf("group %s: %d instances given, the definition has %d", sg.Name, len(instances), n)
		}
		for _, inst := range instances {
			e.group(sg, inst, sc, false)
		}
	}
	for name := range v.Groups {
		if _, ok := groups[name]; !ok && e.err == nil {
			e.err = fmt.Errorf("group %s has no group %s", gd.Name, name)
		}
	}
}

// encodePoint returns the registers of one point: its value, or the type's
// "not implemented" value when none is given.
func encodePoint(pd *PointDef, val any, given bool, sc *scope) ([]uint16, error) {
	if pd.Type == "string" {
		s, isString := val.(string)
		if given && !isString {
			return make([]uint16, pd.Size), fmt.Errorf("needs a string, got %T", val)
		}
		if len(s) > 2*pd.Size {
			return make([]uint16, pd.Size), fmt.Errorf("%q is longer than %d characters", s, 2*pd.Size)
		}
		b := make([]byte, 2*pd.Size)
		copy(b, s)
		w := make([]uint16, pd.Size)
		for i := range w {
			w[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		}
		return w, nil
	}

	lim, ok := _intTypes[pd.Type]
	if !ok || lim.size != pd.Size {
		if given {
			return make([]uint16, pd.Size), fmt.Errorf("type %s cannot be encoded", pd.Type)
		}
		// A type this package does not interpret, left empty.
		return make([]uint16, pd.Size), nil
	}
	if !given {
		return split(lim.notImplemented, pd.Size), nil
	}

	value, err := number(val)
	if err != nil {
		return split(lim.notImplemented, pd.Size), err
	}
	if pd.SF.IsSet {
		sf := pd.SF.Const
		if pd.SF.Point != "" {
			raw, ok := sc.lookup(pd.SF.Point)
			if !ok {
				return split(lim.notImplemented, pd.Size), fmt.Errorf("its scale factor %s has no value", pd.SF.Point)
			}
			exp, err := number(raw)
			if err != nil {
				return split(lim.notImplemented, pd.Size), fmt.Errorf("scale factor %s: %w", pd.SF.Point, err)
			}
			sf = int(exp)
		}
		value /= math.Pow10(sf)
	}
	raw := math.Round(value)
	if math.IsNaN(raw) || raw < lim.min || raw > lim.max {
		return split(lim.notImplemented, pd.Size), fmt.Errorf("%v does not fit in %s", val, pd.Type)
	}
	if raw < 0 {
		return split(uint64(int64(raw)), pd.Size), nil
	}
	return split(uint64(raw), pd.Size), nil
}

// _intTypes is the integer point types: their size in registers, the raw
// values they hold, and the raw value that means "not implemented", which
// is outside min and max where the type has one.
var _intTypes = map[string]struct {
	size           int
	min, max       float64
	notImplemented uint64
}{
	"int16":      {1, -32767, 32767, 0x8000},
	"sunssf":     {1, -10, 10, 0x8000},
	"uint16":     {1, 0, 65534, 0xFFFF},
	"enum16":     {1, 0, 65534, 0xFFFF},
	"bitfield16": {1, 0, 65534, 0xFFFF},
	"count":      {1, 0, 65534, 0xFFFF},
	"acc16":      {1, 0, 65535, 0},
	"pad":        {1, 0, 0, 0x8000},
	"int32":      {2, -2147483647, 2147483647, 0x80000000},
	"uint32":     {2, 0, 4294967294, 0xFFFFFFFF},
	"enum32":     {2, 0, 4294967294, 0xFFFFFFFF},
	"bitfield32": {2, 0, 4294967294, 0xFFFFFFFF},
	"acc32":      {2, 0, 4294967295, 0},
}

// split returns the low size registers of v, high word first.
func split(v uint64, size int) []uint16 {
	w := make([]uint16, size)
	for i := range w {
		w[i] = uint16(v >> (16 * (size - 1 - i)))
	}
	return w
}

func number(v any) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case int:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case uint32:
		return float64(n), nil
	default:
		return 0, fmt.Errorf("needs a number, got %T", v)
	}
}

// FitSF returns the scale factor, from -2 to 4, that keeps the most decimal
// places while largest still fits in a point of the given type. A device
// picks it once: a scale factor that moved with the value would make two
// readings hard to compare.
func FitSF(pointType string, largest float64) (int, error) {
	lim, ok := _intTypes[pointType]
	if !ok {
		return 0, fmt.Errorf("sunspec: type %s has no scale factor", pointType)
	}
	for sf := -2; sf <= 4; sf++ {
		if math.Round(math.Abs(largest)/math.Pow10(sf)) <= lim.max {
			return sf, nil
		}
	}
	return 0, fmt.Errorf("sunspec: %v does not fit in %s at any scale factor", largest, pointType)
}
