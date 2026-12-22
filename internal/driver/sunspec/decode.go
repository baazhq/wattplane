// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package sunspec

import (
	"fmt"
	"math"
	"strings"
)

// Point is one decoded point.
type Point struct {
	Name  string
	Type  string
	Units string
	Addr  uint16 // wire address of the point's first register
	Size  int    // registers

	// Raw is the register value as an integer of the point's type (signed
	// for int and sunssf types). For float32 it holds the IEEE bits.
	Raw int64
	// Str holds the value of string points (and a hex dump of types this
	// package does not interpret, such as ipaddr).
	Str string
	// Implemented is false when the device returned the type's
	// "not implemented" value, or for pad points.
	Implemented bool

	// SF is the exponent applied, from the point's scale factor. HasSF says
	// whether the point has a scale factor at all.
	SF    int
	HasSF bool
	// Value is Raw x 10^SF. NaN when the point is not implemented or its
	// scale factor is not implemented.
	Value float64

	def *PointDef
}

// Valid reports whether the point has a usable value.
func (p *Point) Valid() bool {
	if !p.Implemented {
		return false
	}
	return p.Type == "string" || !math.IsNaN(p.Value)
}

// Group is one decoded instance of a group.
type Group struct {
	Name   string
	Index  int // 1-based instance number for nested groups, 0 for the model's top level
	Points []*Point
	Groups []*Group

	parent *Group
}

// Point finds a point of this group by name, or nil.
func (g *Group) Point(name string) *Point {
	for _, p := range g.Points {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// Instances returns the instances of the nested group with this name.
func (g *Group) Instances(name string) []*Group {
	var out []*Group
	for _, sg := range g.Groups {
		if sg.Name == name {
			out = append(out, sg)
		}
	}
	return out
}

// lookup finds a point by name in this group or the groups that enclose it.
func (g *Group) lookup(name string) *Point {
	for cur := g; cur != nil; cur = cur.parent {
		if p := cur.Point(name); p != nil {
			return p
		}
	}
	return nil
}

// Model is one decoded model.
type Model struct {
	ID     int
	Name   string
	Addr   uint16 // wire address of the model's ID register
	Length int    // L: registers after ID and L
	*Group
}

// Decode decodes a model from its registers. words starts with the model's
// ID and L registers and must hold at least L+2 words; addr is the wire
// address of words[0].
//
// If the device sends fewer registers than the definition has, the points
// that do not fit are left out.
func Decode(def *ModelDef, addr uint16, words []uint16) (*Model, error) {
	if len(words) < 2 {
		return nil, fmt.Errorf("sunspec: model at %d: need at least 2 registers, got %d", addr, len(words))
	}
	if int(words[0]) != def.ID {
		return nil, fmt.Errorf("sunspec: model at %d: ID register is %d, definition is for %d", addr, words[0], def.ID)
	}
	length := int(words[1])
	if len(words) < length+2 {
		return nil, fmt.Errorf("sunspec: model %d at %d: L is %d but only %d registers given", def.ID, addr, length, len(words)-2)
	}
	d := decoder{words: words[:length+2], base: int(addr)}
	top := d.group(&def.Group, nil, 0)
	if d.err != nil {
		return nil, fmt.Errorf("sunspec: model %d at %d: %w", def.ID, addr, d.err)
	}
	scale(top)
	return &Model{ID: def.ID, Name: def.Group.Name, Addr: addr, Length: length, Group: top}, nil
}

type decoder struct {
	words []uint16
	base  int
	pos   int
	err   error
}

func (d *decoder) group(gd *GroupDef, parent *Group, index int) *Group {
	g := &Group{Name: gd.Name, Index: index, parent: parent}
	for i := range gd.Points {
		pd := &gd.Points[i]
		if d.pos+pd.Size > len(d.words) {
			return g // model is shorter than the definition
		}
		p := decodePoint(pd, d.words[d.pos:d.pos+pd.Size])
		p.Addr = uint16(d.base + d.pos)
		g.Points = append(g.Points, p)
		d.pos += pd.Size
	}
	for i := range gd.Groups {
		sg := &gd.Groups[i]
		n, err := d.repeats(sg, g)
		if err != nil {
			d.err = err
			return g
		}
		for k := 0; k < n && d.pos < len(d.words); k++ {
			g.Groups = append(g.Groups, d.group(sg, g, k+1))
			if d.err != nil {
				return g
			}
		}
	}
	return g
}

func (d *decoder) repeats(sg *GroupDef, parent *Group) (int, error) {
	if n, ok := sg.fixedCount(); ok {
		return n, nil
	}
	if sg.Count.Point != "" {
		p := parent.lookup(sg.Count.Point)
		if p == nil || !p.Implemented {
			return 0, fmt.Errorf("group %s: count point %s missing", sg.Name, sg.Count.Point)
		}
		return int(p.Raw), nil
	}
	// Count 0: as many instances as fill the rest of the model.
	l, ok := sg.fixedLen()
	if !ok || l == 0 {
		return 0, fmt.Errorf("group %s: cannot size repeating group", sg.Name)
	}
	return (len(d.words) - d.pos) / l, nil
}

func decodePoint(pd *PointDef, w []uint16) *Point {
	p := &Point{Name: pd.Name, Type: pd.Type, Units: pd.Units, Size: pd.Size, Value: math.NaN(), def: pd}
	u32 := func() uint32 { return uint32(w[0])<<16 | uint32(w[1]) }
	u64 := func() uint64 {
		return uint64(w[0])<<48 | uint64(w[1])<<32 | uint64(w[2])<<16 | uint64(w[3])
	}
	switch pd.Type {
	case "int16", "sunssf":
		p.Raw = int64(int16(w[0]))
		p.Implemented = w[0] != 0x8000
	case "uint16", "enum16", "bitfield16", "count":
		p.Raw = int64(w[0])
		p.Implemented = w[0] != 0xFFFF
	case "acc16":
		p.Raw = int64(w[0])
		p.Implemented = w[0] != 0
	case "pad":
		p.Raw = int64(w[0])
	case "int32":
		p.Raw = int64(int32(u32()))
		p.Implemented = u32() != 0x80000000
	case "uint32", "enum32", "bitfield32":
		p.Raw = int64(u32())
		p.Implemented = u32() != 0xFFFFFFFF
	case "acc32":
		p.Raw = int64(u32())
		p.Implemented = u32() != 0
	case "int64":
		p.Raw = int64(u64())
		p.Implemented = u64() != 0x8000000000000000
	case "uint64", "bitfield64":
		p.Raw = int64(u64())
		p.Implemented = u64() != 0xFFFFFFFFFFFFFFFF
	case "acc64":
		p.Raw = int64(u64())
		p.Implemented = u64() != 0
	case "float32":
		bits := u32()
		p.Raw = int64(bits)
		f := math.Float32frombits(bits)
		p.Implemented = !math.IsNaN(float64(f))
		if p.Implemented {
			p.Value = float64(f)
		}
		return p
	case "string":
		b := make([]byte, 0, 2*len(w))
		for _, x := range w {
			b = append(b, byte(x>>8), byte(x))
		}
		p.Str = strings.TrimRight(string(b), "\x00 ")
		p.Implemented = p.Str != ""
		return p
	default: // ipaddr, ipv6addr, eui48 and anything new: keep the bytes
		var sb strings.Builder
		zero := true
		for _, x := range w {
			fmt.Fprintf(&sb, "%04x", x)
			zero = zero && x == 0
		}
		p.Str = sb.String()
		p.Implemented = !zero
		return p
	}
	if p.Implemented {
		p.Value = float64(p.Raw)
	}
	return p
}

// scale applies scale factors once all points of the model are decoded:
// a point's scale factor can come after it, or from an enclosing group.
func scale(g *Group) {
	for _, p := range g.Points {
		if !p.def.SF.IsSet || p.Type == "string" || p.Type == "float32" {
			continue
		}
		p.HasSF = true
		if p.def.SF.Point == "" {
			p.SF = p.def.SF.Const
		} else if sf := g.lookup(p.def.SF.Point); sf != nil && sf.Implemented {
			p.SF = int(sf.Raw)
		} else {
			p.Value = math.NaN()
			continue
		}
		if p.Implemented {
			p.Value = applySF(p.Raw, p.SF)
		}
	}
	for _, sg := range g.Groups {
		scale(sg)
	}
}

// applySF returns raw x 10^sf. Negative exponents divide, so 783 with -2
// gives exactly the float64 nearest to 7.83.
func applySF(raw int64, sf int) float64 {
	if sf < 0 {
		return float64(raw) / math.Pow10(-sf)
	}
	return float64(raw) * math.Pow10(sf)
}
