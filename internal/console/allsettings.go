// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// _keySafeLimit is the site's safe limit: one value for every GPU, fitted
// into the range each accepts. "0", or none stored, means each GPU model's
// own.
const _keySafeLimit = "gpu.safe_limit"

// allSettings is the read-only part of Settings: every setting the
// inventory manager lists, and the limits of each GPU model in the fleet.
type allSettings struct {
	Groups []settingGroup
	Models []modelLimits
	// ModelsProblem says why the table of GPU models is not there. Empty
	// when it is.
	ModelsProblem string
	// Site is the real site whose settings these are, said in front of
	// the line under the heading. Empty on the simulated side.
	Site string
	// SiteFlag is what names that site to wattplane-ctl, such as
	// "--site 3". Empty for the simulated side, which needs none.
	SiteFlag string
}

// settingGroup is the settings whose keys start with the same part, such
// as "controller".
type settingGroup struct {
	Title string
	Rows  []settingRow
}

// settingRow is one setting as the page shows it.
type settingRow struct {
	// Name is the setting's description, and Key its key.
	Name, Key string
	// Value is the value in force, such as "2 s" or "350 W": "None" when
	// there is none. Empty when the console does not know it, because it
	// is set in a program's own config file and that program has not
	// reported it; Default is then the key's default, to show beside
	// Source.
	Value, Default string
	// Source says where the value comes from, and At when it was stored:
	// At is the zero time unless the value is a stored one.
	Source string
	At     time.Time
	// Range is the values the setting takes, such as "100 ms to 1 min".
	// Empty when any value is taken.
	Range string
}

// AtText is when the value was stored, such as "18 Dec 2026, 15:04 UTC".
func (r settingRow) AtText() string { return r.At.UTC().Format("2 Jan 2006, 15:04 UTC") }

// AtStamp is the same time for a <time> element.
func (r settingRow) AtStamp() string { return r.At.UTC().Format(time.RFC3339) }

// modelLimits is one row of "GPU power limits": the GPUs of one model
// that take the same limits.
type modelLimits struct {
	Model string
	GPUs  int
	// Lowest, Highest and Safe are limits such as "100 W".
	Lowest, Highest, Safe string
}

// _groupTitles names the groups by the first part of the key. A part that
// is not here gets its own group, named after it.
var _groupTitles = map[string]string{
	"site":       "Site",
	"controller": "Controller",
	"agent":      "GPU agents",
	"gpu":        "GPU agents",
	"inventory":  "Inventory",
}

// _groupOrder is the order of the groups on the page. Any other group
// follows, by its title.
var _groupOrder = []string{"Site", "Controller", "GPU agents", "Inventory"}

// _programs names the program that uses the settings of a first part of
// the key, for "From the site controller's config file".
var _programs = map[string]string{
	"controller": "the site controller",
	"agent":      "each agent",
	"inventory":  "the inventory manager",
	"gpu":        "the inventory manager",
}

// newAllSettings builds the list from the settings as ListSettings gave
// them, whatever keys they are. running is true while a replay runs: the
// settings of _runSettings are then the run's.
func newAllSettings(settings map[string]*inventoryv1.Setting, running bool) allSettings {
	keys := make([]string, 0, len(settings))
	for key := range settings {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	groups := map[string]*settingGroup{}
	var titles []string
	for _, key := range keys {
		part, _, _ := strings.Cut(key, ".")
		title, ok := _groupTitles[part]
		if !ok {
			title = strings.ToUpper(part[:min(1, len(part))]) + part[min(1, len(part)):]
			if title == "" {
				title = "Other"
			}
		}
		g := groups[title]
		if g == nil {
			g = &settingGroup{Title: title}
			groups[title] = g
			if !slices.Contains(_groupOrder, title) {
				titles = append(titles, title)
			}
		}
		g.Rows = append(g.Rows, newSettingRow(settings[key], part, running && slices.Contains(_runSettings, key)))
	}

	var out allSettings
	for _, title := range append(slices.Clone(_groupOrder), titles...) {
		if g := groups[title]; g != nil {
			out.Groups = append(out.Groups, *g)
		}
	}
	return out
}

// newSettingRow works out the value in force of one setting and where it
// comes from. part is the first part of its key, and byRun is true when
// the replay that is running stored it.
func newSettingRow(st *inventoryv1.Setting, part string, byRun bool) settingRow {
	row := settingRow{Name: st.GetDescription(), Key: st.GetKey(), Range: settingRange(st)}
	if row.Name == "" {
		row.Name = st.GetKey()
	}
	program := _programs[part]
	if program == "" {
		program = "the program"
	}
	kind := st.GetKind()
	switch stored, reported, def := st.GetValue(), st.GetRunningValue(), st.GetDefaultValue(); {
	case byRun:
		// A run also takes a stored value away, such as a held limit.
		row.Value, row.Source = settingValue(kind, stored), "Set by the replay that is running"
	case stored != "":
		row.Value, row.Source = settingValue(kind, stored), "Stored"
		if at := st.GetUpdatedAt(); at != nil {
			row.At = at.AsTime()
		}
	case st.GetDefaultFromFlag() && reported != "":
		// The program said what it runs with.
		row.Value, row.Source = settingValue(kind, reported), "Default"
		if settingValue(kind, reported) != settingValue(kind, def) {
			row.Source = "From " + program + "'s config file"
		}
	case st.GetDefaultFromFlag():
		// Only the program knows, and it has not said.
		row.Source = "Set in " + program + "'s config file"
		if def != "" {
			row.Default = settingValue(kind, def)
		}
	case def == "":
		row.Value, row.Source = "None", "Nothing stored"
	case st.GetDefaultFromConfig():
		row.Value, row.Source = settingValue(kind, def), "From "+program+"'s config file"
	default:
		row.Value, row.Source = settingValue(kind, def), "Default"
	}
	return row
}

// settingValue writes a setting's value by its kind: "2 s", "350 W",
// "32 kWh", "10%", "07:30" or the word of a choice. An empty value is
// "None", and one that does not read as its kind is shown as it is.
func settingValue(kind inventoryv1.SettingKind, raw string) string {
	if raw == "" {
		return "None"
	}
	switch kind {
	case inventoryv1.SettingKind_SETTING_KIND_DURATION:
		if d, err := time.ParseDuration(raw); err == nil {
			return durationText(d)
		}
	case inventoryv1.SettingKind_SETTING_KIND_WATTS:
		if v, err := strconv.ParseFloat(raw, 64); err == nil {
			return powerText(v, "W")
		}
	case inventoryv1.SettingKind_SETTING_KIND_WATT_HOURS:
		if v, err := strconv.ParseFloat(raw, 64); err == nil {
			return powerText(v, "Wh")
		}
	case inventoryv1.SettingKind_SETTING_KIND_PERCENT:
		if v, err := strconv.ParseFloat(raw, 64); err == nil {
			return number(v) + "%"
		}
	}
	return raw
}

// settingRange writes the values a setting takes: "100 ms to 1 min",
// "0 W or more", "Above 0 W", "off or on", "Up to 60 characters". Empty
// when the setting has no bound.
func settingRange(st *inventoryv1.Setting) string {
	kind, lo, hi := st.GetKind(), st.GetMinValue(), st.GetMaxValue()
	switch kind {
	case inventoryv1.SettingKind_SETTING_KIND_CHOICE:
		return orList(st.GetChoices())
	case inventoryv1.SettingKind_SETTING_KIND_TEXT:
		if hi != "" {
			return "Up to " + hi + " characters"
		}
		return ""
	case inventoryv1.SettingKind_SETTING_KIND_TIME_OF_DAY:
		return "00:00 to 23:59"
	}
	switch {
	case lo != "" && hi != "" && st.GetMinExclusive():
		return "Above " + settingValue(kind, lo) + ", up to " + settingValue(kind, hi)
	case lo != "" && hi != "":
		return settingValue(kind, lo) + " to " + settingValue(kind, hi)
	case lo != "" && st.GetMinExclusive():
		return "Above " + settingValue(kind, lo)
	case lo != "":
		return settingValue(kind, lo) + " or more"
	case hi != "":
		return "Up to " + settingValue(kind, hi)
	default:
		return ""
	}
}

// orList joins words as "off or on" or "a, b or c".
func orList(words []string) string {
	switch n := len(words); n {
	case 0:
		return ""
	case 1:
		return words[0]
	default:
		return strings.Join(words[:n-1], ", ") + " or " + words[n-1]
	}
}

// powerText writes watts or watt-hours: "350 W" below 10,000, and "32 kWh"
// from there on.
func powerText(v float64, unit string) string {
	if math.Abs(v) >= 10000 {
		return number(math.Round(v)/1000) + " k" + unit
	}
	return number(v) + " " + unit
}

// durationText writes a length of time as its parts: "500 ms", "2 s",
// "1 min 30 s", "24 h".
func durationText(d time.Duration) string {
	if d == 0 {
		return "0 s"
	}
	sign := ""
	if d < 0 {
		sign, d = "-", -d
	}
	var parts []string
	for _, u := range []struct {
		size time.Duration
		name string
	}{{time.Hour, "h"}, {time.Minute, "min"}} {
		if n := d / u.size; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, u.name))
			d -= n * u.size
		}
	}
	switch {
	case d == 0:
	case d%time.Second == 0:
		parts = append(parts, fmt.Sprintf("%d s", d/time.Second))
	case d < time.Second && d%time.Millisecond == 0:
		parts = append(parts, fmt.Sprintf("%d ms", d/time.Millisecond))
	default:
		parts = append(parts, number(d.Seconds())+" s")
	}
	return sign + strings.Join(parts, " ")
}

// newModelLimits counts the fleet's GPUs by model and limits, in the order
// of the model's name. siteSafeMW is the site's safe limit, zero for each
// GPU's own.
func newModelLimits(f fleet, siteSafeMW int64) []modelLimits {
	type kind struct {
		model            string
		minMW, maxMW, mW int64
	}
	counts := map[kind]int{}
	for _, g := range f.each() {
		safe := g.SafeMW
		if siteSafeMW > 0 {
			safe = siteSafeMW
		}
		if safe <= 0 {
			// As the agents have it: no safe limit of its own means the
			// lowest.
			safe = g.MinMW
		}
		if g.MaxMW >= g.MinMW {
			safe = min(max(safe, g.MinMW), g.MaxMW)
		}
		counts[kind{g.Model, g.MinMW, g.MaxMW, safe}]++
	}
	kinds := make([]kind, 0, len(counts))
	for k := range counts {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(i, j int) bool {
		a, b := kinds[i], kinds[j]
		switch {
		case a.model != b.model:
			return a.model < b.model
		case a.minMW != b.minMW:
			return a.minMW < b.minMW
		case a.maxMW != b.maxMW:
			return a.maxMW < b.maxMW
		default:
			return a.mW < b.mW
		}
	})
	out := make([]modelLimits, len(kinds))
	for i, k := range kinds {
		model := k.model
		if model == "" {
			model = "Unknown model"
		}
		out[i] = modelLimits{Model: model, GPUs: counts[k], Lowest: watts(k.minMW), Highest: watts(k.maxMW), Safe: watts(k.mW)}
	}
	return out
}

// siteSafeLimitMW is the site's safe limit as the settings have it, in
// milliwatts: zero when none is stored or it is 0.
func siteSafeLimitMW(settings map[string]*inventoryv1.Setting) int64 {
	v, err := strconv.ParseFloat(settings[_keySafeLimit].GetValue(), 64)
	if err != nil || v <= 0 {
		return 0
	}
	return int64(math.Round(v * 1000))
}
