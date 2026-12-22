// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package mock serves the scenarios of the SunSpec mock data file over
// Modbus TCP, the way a hybrid inverter would.
package mock

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Data is the mock data file.
type Data struct {
	Schema       int          `yaml:"schema" json:"schema"`
	HowToServe   HowToServe   `yaml:"how_to_serve" json:"how_to_serve"`
	Site         SiteInfo     `yaml:"site" json:"site"`
	Layout       []LayoutItem `yaml:"layout" json:"layout"`
	StaticPoints []PointSpec  `yaml:"static_points" json:"static_points"`
	Scenarios    []Scenario   `yaml:"scenarios" json:"scenarios"`
}

// HowToServe says how the registers are served.
type HowToServe struct {
	Protocol       string         `yaml:"protocol" json:"protocol"`
	Port           int            `yaml:"port" json:"port"`
	UnitID         uint8          `yaml:"unit_id" json:"unit_id"`
	FunctionCodes  []int          `yaml:"function_codes" json:"function_codes"`
	NotImplemented map[string]any `yaml:"not_implemented" json:"not_implemented"`
}

// SiteInfo holds the site's fixed numbers.
type SiteInfo struct {
	Inverter struct {
		RatedACW float64 `yaml:"rated_ac_w" json:"rated_ac_w"`
	} `yaml:"inverter" json:"inverter"`
	Battery struct {
		CapacityWh    float64 `yaml:"capacity_wh" json:"capacity_wh"`
		MaxDischargeW float64 `yaml:"max_discharge_w" json:"max_discharge_w"`
		ReservePct    float64 `yaml:"reserve_pct" json:"reserve_pct"`
	} `yaml:"battery" json:"battery"`
}

// LayoutItem is one block of the register map. Model is a number, or "end".
type LayoutItem struct {
	Model  any    `yaml:"model" json:"model"`
	Name   string `yaml:"name" json:"name,omitempty"`
	IDAddr int    `yaml:"id_addr" json:"id_addr"`
	Length int    `yaml:"length" json:"length"`
}

// PointSpec is one point as the data file expects it to decode.
type PointSpec struct {
	Model    int    `yaml:"model" json:"model"`
	Instance int    `yaml:"instance" json:"instance,omitempty"`
	Point    string `yaml:"point" json:"point"`
	Addr     uint16 `yaml:"addr" json:"addr"`
	Type     string `yaml:"type" json:"type"`
	Size     int    `yaml:"size" json:"size"`
	SFPoint  string `yaml:"sf_point" json:"sf_point,omitempty"`
	Units    string `yaml:"units" json:"units,omitempty"`
	Raw      *int64 `yaml:"raw" json:"raw,omitempty"`
	// Value is a string for string points, a number otherwise.
	Value any `yaml:"value" json:"value"`
}

// Scenario is one site situation and the registers that describe it.
type Scenario struct {
	ID        string             `yaml:"id" json:"id"`
	Note      string             `yaml:"note" json:"note"`
	Site      map[string]float64 `yaml:"site" json:"site"`
	Expected  Expected           `yaml:"expected" json:"expected"`
	Points    []PointSpec        `yaml:"points" json:"-"`
	Registers Registers          `yaml:"registers" json:"-"`
}

// Expected holds the numbers tests check against.
type Expected struct {
	LoadW                float64  `yaml:"load_w" json:"load_w"`
	UsableWhAboveReserve float64  `yaml:"usable_wh_above_reserve" json:"usable_wh_above_reserve"`
	AvailableNowW        float64  `yaml:"available_now_w" json:"available_now_w"`
	HoursAtThisLoad      *float64 `yaml:"hours_at_this_load" json:"hours_at_this_load"`
}

// Registers is the block of holding registers to serve.
type Registers struct {
	Start uint16   `yaml:"start"`
	Count int      `yaml:"count"`
	Words []uint16 `yaml:"words"`
}

// Load reads and checks the data file.
func Load(path string) (*Data, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var d Data
	if err := yaml.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(d.Scenarios) == 0 {
		return nil, fmt.Errorf("%s: no scenarios", path)
	}
	seen := make(map[string]bool)
	for _, s := range d.Scenarios {
		if s.ID == "" || seen[s.ID] {
			return nil, fmt.Errorf("%s: scenario id %q missing or repeated", path, s.ID)
		}
		seen[s.ID] = true
		r := s.Registers
		if len(r.Words) != r.Count {
			return nil, fmt.Errorf("%s: scenario %s: registers.count is %d but %d words given", path, s.ID, r.Count, len(r.Words))
		}
		if int(r.Start)+r.Count > 0x10000 {
			return nil, fmt.Errorf("%s: scenario %s: registers run past address 65535", path, s.ID)
		}
	}
	return &d, nil
}

// Scenario returns the scenario with this id.
func (d *Data) Scenario(id string) (*Scenario, bool) {
	for i := range d.Scenarios {
		if d.Scenarios[i].ID == id {
			return &d.Scenarios[i], true
		}
	}
	return nil, false
}
