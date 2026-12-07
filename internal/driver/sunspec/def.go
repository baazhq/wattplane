// Package sunspec finds SunSpec models on a Modbus device and decodes their
// points from the official SunSpec JSON model definitions.
package sunspec

import (
	"embed"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync"
)

// The official model definitions from github.com/sunspec/models (Apache-2.0).
//
//go:embed models/model_*.json
var modelFS embed.FS

// ModelDef is one SunSpec model definition.
type ModelDef struct {
	ID    int      `json:"id"`
	Group GroupDef `json:"group"`
}

// GroupDef is a group of points. The top-level group of a model holds ID and
// L as its first two points. Nested groups may repeat.
type GroupDef struct {
	Name   string     `json:"name"`
	Label  string     `json:"label"`
	Count  Count      `json:"count"`
	Points []PointDef `json:"points"`
	Groups []GroupDef `json:"groups"`
}

// PointDef is one point of a group.
type PointDef struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Type  string `json:"type"`
	Size  int    `json:"size"`
	SF    SFRef  `json:"sf"`
	Units string `json:"units"`
}

// Count says how often a group repeats: a fixed number, the name of a point
// that holds the number, or 0 meaning "as many as fit in the model length".
// A group with no count appears once.
type Count struct {
	N     int
	Point string
	IsSet bool
}

func (c *Count) UnmarshalJSON(b []byte) error {
	c.IsSet = true
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		if n, err := strconv.Atoi(s); err == nil {
			c.N = n
		} else {
			c.Point = s
		}
		return nil
	}
	return json.Unmarshal(b, &c.N)
}

// SFRef is a scale factor reference: either the name of a sunssf point or a
// constant exponent.
type SFRef struct {
	Point string
	Const int
	IsSet bool
}

func (s *SFRef) UnmarshalJSON(b []byte) error {
	s.IsSet = true
	var name string
	if err := json.Unmarshal(b, &name); err == nil {
		if n, err := strconv.Atoi(name); err == nil {
			s.Const = n
		} else {
			s.Point = name
		}
		return nil
	}
	return json.Unmarshal(b, &s.Const)
}

var (
	defsOnce sync.Once
	defs     map[int]*ModelDef
	defsErr  error
)

func loadDefs() {
	defs = map[int]*ModelDef{}
	entries, err := modelFS.ReadDir("models")
	if err != nil {
		defsErr = err
		return
	}
	for _, e := range entries {
		b, err := modelFS.ReadFile("models/" + e.Name())
		if err != nil {
			defsErr = err
			return
		}
		var d ModelDef
		if err := json.Unmarshal(b, &d); err != nil {
			defsErr = fmt.Errorf("%s: %w", e.Name(), err)
			return
		}
		defs[d.ID] = &d
	}
}

// Def returns the embedded definition for a model ID.
func Def(id int) (*ModelDef, bool) {
	defsOnce.Do(loadDefs)
	if defsErr != nil {
		panic("sunspec: embedded model definitions are broken: " + defsErr.Error())
	}
	d, ok := defs[id]
	return d, ok
}

// KnownModels lists the IDs of the embedded definitions.
func KnownModels() []int {
	defsOnce.Do(loadDefs)
	ids := make([]int, 0, len(defs))
	for id := range defs {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}

// fixedLen is the register length of one instance of g, if it can be known
// without data (no nested groups whose count depends on a point).
func (g *GroupDef) fixedLen() (int, bool) {
	n := 0
	for _, p := range g.Points {
		n += p.Size
	}
	for i := range g.Groups {
		sg := &g.Groups[i]
		reps, fixed := sg.fixedCount()
		if !fixed {
			return 0, false
		}
		l, ok := sg.fixedLen()
		if !ok {
			return 0, false
		}
		n += l * reps
	}
	return n, true
}

// fixedCount is how often the group repeats when that is known from the
// definition alone.
func (g *GroupDef) fixedCount() (int, bool) {
	switch {
	case !g.Count.IsSet:
		return 1, true
	case g.Count.Point != "" || g.Count.N == 0:
		return 0, false
	default:
		return g.Count.N, true
	}
}
