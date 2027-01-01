// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

// The settings of the site: its name and the sizes of its power source.
// The sizes are stored in watts, watt-hours and percent; the pages show
// kW, kWh and percent.
const (
	_keySiteName    = "site.name"
	_keySitePVPeak  = "site.pv_peak"
	_keySiteRatedAC = "site.rated_ac"
	_keySiteBattery = "site.battery_capacity"
	_keySiteReserve = "site.battery_reserve"
	// The most the battery of a real solar site gives at once, in watts.
	_keySiteMaxDischarge = "site.battery_max_discharge"
	// What powers the site, and for a site on a grid connection the most
	// the connection may carry, in watts.
	_keySiteKind  = "site.kind"
	_keySiteLimit = "site.connection_limit"
	_keySitePeak  = "site.other_load_peak"
)

// The values of site.kind. A site with none stored is solar and battery.
const (
	_kindSolar = "solar_battery"
	_kindGrid  = "grid"
)

// _siteNameMax is the most characters of a site's name, as the inventory
// manager takes it.
const _siteNameMax = 60

// _reserveMaxPct is the highest battery reserve the pages take.
const _reserveMaxPct = 50

// siteSettings is what is stored of the site. A size of zero is not
// stored.
type siteSettings struct {
	Name                                    string
	PVPeakW, RatedACW, BatteryWh, Reserve   float64
	hasPV, hasRated, hasBattery, hasReserve bool
	// Kind is _kindSolar or _kindGrid. ConnectionLimitW is the limit of a
	// grid connection, zero when none is stored, and OtherLoadPeakW the
	// peak of everything else on it.
	Kind                             string
	ConnectionLimitW, OtherLoadPeakW float64
	// Place is where the GPUs are: the place stored, or with none the
	// place that matches the kind. Amps, Volts, SharePct and Supply are
	// what a room's or a venue's limit was worked out from; zero and
	// empty when not stored.
	Place                 place
	Amps, Volts, SharePct float64
	Supply                string
}

// Grid reports whether the site is on a grid connection.
func (st siteSettings) Grid() bool { return st.Kind == _kindGrid }

// siteOf reads the site's settings from every setting by its key.
func siteOf(settings map[string]*inventoryv1.Setting) siteSettings {
	st := siteSettings{Name: settings[_keySiteName].GetValue()}
	number := func(key string) (float64, bool) {
		v, err := strconv.ParseFloat(settings[key].GetValue(), 64)
		return v, err == nil
	}
	st.PVPeakW, st.hasPV = number(_keySitePVPeak)
	st.RatedACW, st.hasRated = number(_keySiteRatedAC)
	st.BatteryWh, st.hasBattery = number(_keySiteBattery)
	st.Reserve, st.hasReserve = number(_keySiteReserve)
	st.Kind = _kindSolar
	if settings[_keySiteKind].GetValue() == _kindGrid {
		st.Kind = _kindGrid
	}
	if w, ok := number(_keySiteLimit); ok && w > 0 {
		st.ConnectionLimitW = w
	}
	if w, ok := number(_keySitePeak); ok && w > 0 {
		st.OtherLoadPeakW = w
	}
	st.Place = placeOf(settings[_keySitePlace].GetValue(), st.Kind)
	st.Amps, _ = number(_keySiteAmps)
	st.Volts, _ = number(_keySiteVolts)
	st.SharePct, _ = number(_keySiteShare)
	st.Supply = settings[_keySiteSupply].GetValue()
	return st
}

// over puts the stored sizes in place of the simulator's own: what a
// replay and the calculated comparisons use.
func (st siteSettings) over(site simSite) simSite {
	if st.hasPV {
		site.PVPeakW = st.PVPeakW
	}
	if st.hasRated {
		site.RatedACW = st.RatedACW
	}
	if st.hasBattery {
		site.Battery.CapacityWh = st.BatteryWh
	}
	if st.hasReserve {
		site.Battery.ReservePct = st.Reserve
	}
	return site
}

// siteSizes returns the site a replay plays on: the simulator's site with
// the stored sizes in place of its own. The other values, such as the
// battery's charge and discharge power, stay as the simulator has them.
func (s *Server) siteSizes(ctx context.Context) (simSite, error) {
	site, err := s.sim.site(ctx)
	if err != nil {
		return simSite{}, err
	}
	settings, err := s.settings(ctx)
	if err != nil {
		return simSite{}, fmt.Errorf("list settings: %w", err)
	}
	return siteOf(settings).over(site), nil
}

// siteName is the name the pages show for the site.
func siteName(settings map[string]*inventoryv1.Setting) string {
	if name := settings[_keySiteName].GetValue(); name != "" {
		return name
	}
	return DefaultSiteName
}

// siteForm is the form of the site's name and sizes, on "Create your
// site" and on Settings. The values are as the person typed them or as
// stored, in kW, kWh and percent.
type siteForm struct {
	Name, PV, Inverter, Battery, Reserve string
	// Place is the answer to "Where are your GPUs?": a value of
	// site.place. Limit is the connection limit of a shared connection
	// and Rack the power for a rack, both in kW.
	Place, Limit, Rack string
	// Peak is the other load at its peak on a shared connection, in kW.
	// Empty for none: nothing else is then counted on the connection.
	Peak string
	// Amps, Volts, Supply and Share are what a room or a venue is asked
	// for: the breaker's amps, the voltage, _supplySingle or
	// _supplyThree, and the share of the breaker to use in percent.
	Amps, Volts, Supply, Share string
	// Errors holds a line for each field that is not right, by the
	// field's id: site-name, pv, inv, batt, reserve, limit, peak, rack,
	// amps, volts and share.
	Errors map[string]string
	// Problem is a line for the whole form, such as an inventory manager
	// that did not answer.
	Problem string
	// Saved says that Settings has just stored the values.
	Saved bool
	// NoHelp is unused by the pages of today; kept for a site of a type
	// the console no longer offers.
	NoHelp bool
	// Fixed is set on the Site page: the type was chosen when the site
	// was made, and is shown, not asked for.
	Fixed bool
	// Fleet is the GPUs and their servers, which the line under the
	// fields is worked out from.
	Fleet fleet
	// Source is the answer to "Simulated or real" on New site:
	// _sourceSimulation or _sourceLive. Real is set on the Site page of
	// a real site.
	Source string
	Real   bool
	// IdleRelease is how the switch "Reclaim power from idle GPUs"
	// stands on the Site page of a real site.
	IdleRelease bool
	// What a real solar site is asked for, which evcc cannot know: the
	// inverter and the most the battery gives at once in kW, the reserve
	// in percent, and the two night times as "HH:MM", which may be empty.
	// LiveBattery is the battery's size in kWh, asked for only when evcc
	// gives none. They are fields of their own: on a real site nothing
	// opens with a simulator's number.
	LiveInverter, BatteryPower, LiveReserve string
	Until, ReadyBy, LiveBattery             string
	// Evcc is the evcc address of a real solar site, and Zone the time
	// zone a real site of any type keeps its clock in.
	Evcc, Zone string
	// Box is the box "Inverter and battery" of a real solar site: what
	// evcc has at the address. Nil on a page that does not show it.
	// BoxURL is where the box alone is read for another address.
	Box    *evccBox
	BoxURL string
	// Cap is the part "External cap" on the Site page of a real site.
	Cap *capView
	// DeleteText is the line under "Delete site".
	DeleteText string
}

// LiveSolar reports whether the form is of a real solar site.
func (f *siteForm) LiveSolar() bool { return f.Live() && f.Place == _placeSolar }

// NeedSize reports whether the form asks for the battery's size: evcc
// answers and gives none, or on the Site page one is stored.
func (f *siteForm) NeedSize() bool {
	return f.Box.NeedSize() || (f.Fixed && f.LiveBattery != "" && !(f.Box.Numbers() && f.Box.SizeKWh > 0))
}

// _noNightTimes is the line of a real solar site with neither night time
// typed.
const _noNightTimes = "No night times. The GPUs use the battery freely until its reserve."

// siteSource is one tile of "Simulated or real" on New site.
type siteSource struct {
	Value, Name, Line string
	Chosen, Disabled  bool
}

// Sources are the two tiles of "Simulated or real".
func (f *siteForm) Sources() []siteSource {
	live := siteSource{Value: _sourceLive, Name: "Real site", Line: "Follows the site's power as it is now.", Chosen: f.Live()}
	return []siteSource{
		{Value: _sourceSimulation, Name: "Simulated site", Line: "Replays a recorded day. Nothing real is read.", Chosen: !live.Chosen},
		live,
	}
}

// Live reports whether the form is of a real site.
func (f *siteForm) Live() bool { return f.Source == _sourceLive || f.Real }

// liveType reports whether a real site can be of the type a place is: a
// rack, a room or a venue, whose limit is fixed, and a solar and battery
// site, which is read through evcc.
func liveType(p place) bool { return p.Value == _placeRack || p.Breaker() || p.Value == _placeSolar }

// siteType is one tile of "Site type" on New site: a place.
type siteType struct {
	Value, Name, Line string
	// Disabled is set on a type a real site cannot be of.
	Disabled bool
	// SimulatedOnly is set on a type that is never a real site: its
	// tile says so while it cannot be chosen.
	SimulatedOnly bool
}

// siteTypeGroup is the tiles under one heading of "Site type".
type siteTypeGroup struct {
	// ID is the heading's id, and Title the heading.
	ID, Title string
	Types     []siteType
}

// TypeGroups are the five tiles of "Site type" in their two groups: the
// places whose limit is one number, and those whose limit moves through
// the day.
func (f *siteForm) TypeGroups() []siteTypeGroup {
	tiles := func(values ...string) []siteType {
		var out []siteType
		for _, v := range values {
			p, _ := placeNamed(v)
			out = append(out, siteType{Value: p.Value, Name: p.Name, Line: p.Line, Disabled: f.Live() && !liveType(p), SimulatedOnly: !liveType(p)})
		}
		return out
	}
	return []siteTypeGroup{
		{ID: "type-fixed", Title: "The limit is fixed", Types: tiles(_placeRack, _placeRoom, _placeVenue)},
		{ID: "type-moves", Title: "The limit moves", Types: tiles(_placeShared, _placeSolar)},
	}
}

// TypeName is the name of the form's site type.
func (f *siteForm) TypeName() string {
	p, _ := placeNamed(f.Place)
	return p.Name
}

// siteCheck is the one line under the fields: what the numbers mean for
// the GPUs. Warn is set on a line that warns: the form is stored with
// it. Error is set on a line the form is refused for.
type siteCheck struct {
	Text  string
	Warn  bool
	Error bool
}

// Look is the line's look: "plain" with its tick, "warn" with a warning
// mark, or "error" with an error mark and the colours of a field's
// error.
func (c siteCheck) Look() string {
	switch {
	case c.Error:
		return "error"
	case c.Warn:
		return "warn"
	}
	return "plain"
}

// tooLow is the line of a place whose limit is under what the servers and
// GPUs draw at their lowest limits: the form is refused for it.
func tooLow(source string, limit, low float64) siteCheck {
	return siteCheck{Text: fmt.Sprintf("%s gives only %s kW. The GPUs need %s kW at their lowest.", upperFirst(source), trim(limit, 1), trim(low, 1)), Error: true}
}

// Check works the line under the fields out from the fleet and what the
// fields hold. Empty while a field it needs holds no number, or while no
// GPU server is connected.
func (f *siteForm) Check() siteCheck {
	kw := func(raw string) (float64, bool) {
		v, err := strconv.ParseFloat(raw, 64)
		return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
	}
	fields := []string{f.PV, f.Inverter}
	if f.LiveSolar() {
		fields = []string{f.LiveInverter, f.BatteryPower}
	}
	switch f.Place {
	case _placeShared:
		fields = []string{f.Limit, f.Peak}
	case _placeRack:
		fields = []string{f.Rack}
	case _placeRoom, _placeVenue:
		fields = nil
	}
	for _, raw := range fields {
		if v, ok := kw(raw); ok && v >= 1000 {
			return siteCheck{Text: fmt.Sprintf("That is %s MW. These fields are in kW.", trim(v/1000, 1)), Warn: true}
		}
	}
	if f.Fleet.GPUs == 0 {
		if f.LiveSolar() && f.Until == "" && f.ReadyBy == "" {
			return siteCheck{Text: _noNightTimes, Warn: true}
		}
		return siteCheck{}
	}
	low, full := float64(f.Fleet.LowestDrawMW())/1e6, float64(f.Fleet.FullDrawMW())/1e6
	draw := fmt.Sprintf("%s and their servers draw %s to %s kW.", plural(f.Fleet.GPUs, "GPU", "GPUs"), trim(low, 1), trim(full, 1))
	if f.Place == _placeShared {
		limit, ok := kw(f.Limit)
		if !ok {
			return siteCheck{}
		}
		p, _ := placeNamed(f.Place)
		peak, _ := kw(f.Peak)
		left := math.Max(limit-peak, 0)
		switch {
		case limit < low:
			return tooLow(p.source, limit, low)
		case left < low:
			return siteCheck{Text: fmt.Sprintf("At charger peak only %s kW is left. The GPUs need %s kW at their lowest, so the site goes over in those hours.", trim(left, 1), trim(low, 1)), Warn: true}
		case left >= full:
			return siteCheck{Text: fmt.Sprintf("Your GPUs draw at most %s kW, so this connection never holds them back.", trim(full, 1)), Warn: true}
		}
		return siteCheck{Text: fmt.Sprintf("%s At charger peak, %s kW is left for them.", draw, trim(left, 1))}
	}
	if p, _ := placeNamed(f.Place); p.Kind == _kindGrid {
		// A rack, a room or a venue: one limit, the place's own.
		limit, ok := kw(f.Rack)
		if p.Breaker() {
			amps, volts, share, good := f.breaker()
			limit, ok = math.Round(breakerLimitW(amps, volts, share, f.Supply)/100)/10, good
		}
		if !ok {
			return siteCheck{}
		}
		source := upperFirst(p.source)
		switch {
		case limit < low:
			return tooLow(p.source, limit, low)
		case limit >= full:
			return siteCheck{Text: fmt.Sprintf("Your GPUs draw at most %s kW, so %s never holds them back.", trim(full, 1), p.source), Warn: true}
		}
		return siteCheck{Text: fmt.Sprintf("%s %s gives them %s kW.", draw, source, trim(limit, 1))}
	}
	if f.Place != _placeSolar {
		return siteCheck{}
	}
	if f.Live() {
		return f.liveSolarCheck(low, full, draw)
	}
	// A solar site's limit is its inverter.
	if inv, ok := kw(f.Inverter); ok && inv < low {
		return tooLow("the inverter", inv, low)
	}
	batt, ok := kw(f.Battery)
	reserve, err := strconv.ParseFloat(f.Reserve, 64)
	if !ok || err != nil || reserve < 0 || reserve >= 100 || full <= 0 {
		return siteCheck{}
	}
	hours := batt * (1 - reserve/100) / full
	return siteCheck{Text: fmt.Sprintf("%s A full battery runs them at full power for about %s.", draw, plural(int(math.Round(hours)), "hour", "hours"))}
}

// liveSolarCheck is the line under the fields of a real solar site. Two
// things are refused: an inverter, and a battery, that gives less than
// the GPUs need at their lowest. With neither night time typed the line
// warns. Otherwise it is the solar site's line, worked out from the
// battery size in force, evcc's or the one typed, and the reserve typed.
func (f *siteForm) liveSolarCheck(low, full float64, draw string) siteCheck {
	kw := func(raw string) (float64, bool) {
		v, err := strconv.ParseFloat(raw, 64)
		return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
	}
	if inv, ok := kw(f.LiveInverter); ok && inv < low {
		return tooLow("the inverter", inv, low)
	}
	if power, ok := kw(f.BatteryPower); ok && power < low {
		return tooLow("the battery", power, low)
	}
	if !f.Fixed && !f.Box.Numbers() {
		// The box says what is missing.
		return siteCheck{}
	}
	if f.Until == "" && f.ReadyBy == "" {
		return siteCheck{Text: _noNightTimes, Warn: true}
	}
	var size float64
	if f.Box.Numbers() && f.Box.SizeKWh > 0 {
		size = f.Box.SizeKWh
	} else if v, ok := kw(f.LiveBattery); ok {
		size = v
	}
	reserve, err := strconv.ParseFloat(f.LiveReserve, 64)
	if size <= 0 || err != nil || reserve < 0 || reserve >= 100 || full <= 0 {
		return siteCheck{}
	}
	hours := size * (1 - reserve/100) / full
	return siteCheck{Text: fmt.Sprintf("%s A full battery runs them at full power for about %s.", draw, plural(int(math.Round(hours)), "hour", "hours"))}
}

// siteInput is one field of the form as its template draws it.
type siteInput struct {
	// ID is the input's id, Name its form name, Value what it holds and
	// Error the line under it, empty when it is right. Help is the id of
	// the hint under it; empty when it has none.
	ID, Name, Value, Error, Help string
	// Unit is written at the field's right edge: "kW", "kWh" or "%".
	// Empty for none.
	Unit string
	// Decimal asks a phone for its number keys.
	Decimal bool
}

// Places are the five places the form offers.
func (f *siteForm) Places() []place { return _places }

// Breaker reports whether the place chosen is asked for a breaker.
func (f *siteForm) Breaker() bool {
	p, _ := placeNamed(f.Place)
	return p.Breaker()
}

// ThreePhase reports whether the supply chosen is three-phase.
func (f *siteForm) ThreePhase() bool { return f.Supply == _supplyThree }

// breaker reads the four inputs of a breaker. ok is false when one of
// them is not a number in its range.
func (f *siteForm) breaker() (amps, volts, share float64, ok bool) {
	amps, errA := strconv.ParseFloat(f.Amps, 64)
	volts, errV := strconv.ParseFloat(f.Volts, 64)
	share, errS := strconv.ParseFloat(f.Share, 64)
	ok = errA == nil && errV == nil && errS == nil && amps > 0 && amps <= 1e6 && volts > 0 && volts <= 1e6 && share >= 1 && share <= 100
	return amps, volts, share, ok
}

// Sum is the line under a breaker's fields: the sum that gives the
// limit, such as "16 A × 230 V × 80% = 2.9 kW for your GPUs and
// servers". Empty until the fields hold numbers that can be summed.
func (f *siteForm) Sum() string {
	amps, volts, share, ok := f.breaker()
	if !ok {
		return ""
	}
	return breakerSum(amps, volts, share, f.Supply)
}

// Input returns the field id: site-name, pv, inv, batt, reserve, limit,
// rack, amps, volts or share.
func (f *siteForm) Input(id string) siteInput {
	in := siteInput{ID: id, Error: f.Errors[id], Help: id + "-help", Decimal: id != "site-name"}
	switch id {
	case "site-name":
		in.Name, in.Value, in.Help = "name", f.Name, ""
	case "pv":
		in.Name, in.Value = "pv", f.PV
	case "inv":
		in.Name, in.Value = "inverter", f.Inverter
	case "batt":
		in.Name, in.Value, in.Help = "battery", f.Battery, ""
	case "reserve":
		in.Name, in.Value = "reserve", f.Reserve
	case "limit":
		in.Name, in.Value = "limit", f.Limit
	case "peak":
		in.Name, in.Value = "peak_kw", f.Peak
	case "rack":
		in.Name, in.Value = "rack_kw", f.Rack
	case "amps":
		in.Name, in.Value, in.Help = "amps", f.Amps, ""
	case "volts":
		in.Name, in.Value = "volts", f.Volts
	case "share":
		in.Name, in.Value = "share", f.Share
	case "live-inv":
		in.Name, in.Value = "live_inverter", f.LiveInverter
	case "bp":
		in.Name, in.Value = "battery_power", f.BatteryPower
	case "live-reserve":
		in.Name, in.Value = "live_reserve", f.LiveReserve
	case "until":
		in.Name, in.Value, in.Decimal = "battery_until", f.Until, false
	case "ready":
		in.Name, in.Value, in.Decimal = "ready_by", f.ReadyBy, false
	case "live-batt":
		in.Name, in.Value = "live_battery", f.LiveBattery
	case "evcc":
		in.Name, in.Value, in.Decimal = "evcc_url", f.Evcc, false
	case "tz":
		in.Name, in.Value, in.Decimal = "time_zone", f.Zone, false
	}
	switch id {
	case "pv", "inv", "limit", "peak", "rack", "live-inv", "bp":
		in.Unit = "kW"
	case "batt", "live-batt":
		in.Unit = "kWh"
	case "reserve", "share", "live-reserve":
		in.Unit = "%"
	}
	// A solar site's sizes have a hint under them on New site only. The
	// battery has none.
	switch id {
	case "pv", "inv", "reserve":
		if f.Fixed {
			in.Help = ""
		}
	}
	return in
}

// newSiteForm fills the form from the stored values, and from the
// simulator's site where a size is not stored. site is the zero value
// when the simulator did not answer.
func newSiteForm(st siteSettings, site simSite) *siteForm {
	known := site.Battery.CapacityWh > 0
	site = st.over(site)
	f := &siteForm{Name: st.Name, Place: st.Place.Value, Supply: st.Supply, Share: number(_defaultSharePct)}
	if f.Place == "" {
		f.Place = _placeSolar
	}
	if f.Supply != _supplyThree {
		f.Supply = _supplySingle
	}
	// The limit stored fills both fields that are a limit in kW, so a
	// rack changed to a shared connection opens with its number.
	if st.ConnectionLimitW > 0 {
		f.Limit = number(st.ConnectionLimitW / 1000)
		f.Rack = f.Limit
	}
	if st.OtherLoadPeakW > 0 {
		f.Peak = number(st.OtherLoadPeakW / 1000)
	}
	if st.Amps > 0 {
		f.Amps = number(st.Amps)
	}
	if st.Volts > 0 {
		f.Volts = number(st.Volts)
	}
	if st.SharePct > 0 {
		f.Share = number(st.SharePct)
	}
	if site.PVPeakW > 0 {
		f.PV = number(site.PVPeakW / 1000)
	}
	if site.RatedACW > 0 {
		f.Inverter = number(site.RatedACW / 1000)
	}
	if site.Battery.CapacityWh > 0 {
		f.Battery = number(site.Battery.CapacityWh / 1000)
	}
	if st.hasReserve || known {
		f.Reserve = number(site.Battery.ReservePct)
	}
	return f
}

// liveSolarOf fills the fields of a real solar site from what is stored.
// Nothing comes from a simulator.
func (f *siteForm) liveSolarOf(settings map[string]*inventoryv1.Setting) {
	stored := func(key string, per float64) string {
		v, err := strconv.ParseFloat(settings[key].GetValue(), 64)
		if err != nil {
			return ""
		}
		return number(v / per)
	}
	f.LiveInverter = stored(_keySiteRatedAC, 1000)
	f.BatteryPower = stored(_keySiteMaxDischarge, 1000)
	f.LiveReserve = stored(_keySiteReserve, 1)
	f.LiveBattery = stored(_keySiteBattery, 1000)
	f.Until = settings[_keyBatteryUntil].GetValue()
	f.ReadyBy = settings[_keyReadyBy].GetValue()
}

// liveOf fills what every real site stores: its time zone, and for a
// solar site its evcc address. A site made before it had a time zone of
// its own opens with offered, the install's.
func (f *siteForm) liveOf(settings map[string]*inventoryv1.Setting, offered string) {
	f.Evcc = settings[_keySiteEvccURL].GetValue()
	if f.Zone = settings[_keySiteTimeZone].GetValue(); f.Zone == "" {
		f.Zone = offered
	}
}

// number writes a value with at most three decimals and no zeros at the
// end, such as "10", "2.5" or "0.125".
func number(v float64) string {
	return strconv.FormatFloat(math.Round(v*1000)/1000, 'f', -1, 64)
}

// siteFormOf reads the form a person sent.
func siteFormOf(r *http.Request) *siteForm {
	// A form with no place, as one sent before places were asked for,
	// names the kind: a grid connection is then a shared one.
	p, ok := placeNamed(r.PostFormValue("place"))
	if !ok {
		p = placeOf("", r.PostFormValue("kind"))
	}
	supply := _supplySingle
	if r.PostFormValue("supply") == _supplyThree {
		supply = _supplyThree
	}
	source := _sourceSimulation
	if r.PostFormValue("source") == _sourceLive {
		source = _sourceLive
	}
	return &siteForm{
		Source:   source,
		Place:    p.Value,
		Rack:     strings.TrimSpace(r.PostFormValue("rack_kw")),
		Amps:     strings.TrimSpace(r.PostFormValue("amps")),
		Volts:    strings.TrimSpace(r.PostFormValue("volts")),
		Supply:   supply,
		Share:    strings.TrimSpace(r.PostFormValue("share")),
		Limit:    strings.TrimSpace(r.PostFormValue("limit")),
		Peak:     strings.TrimSpace(r.PostFormValue("peak_kw")),
		Name:     strings.TrimSpace(r.PostFormValue("name")),
		PV:       strings.TrimSpace(r.PostFormValue("pv")),
		Inverter: strings.TrimSpace(r.PostFormValue("inverter")),
		Battery:  strings.TrimSpace(r.PostFormValue("battery")),
		Reserve:  strings.TrimSpace(r.PostFormValue("reserve")),

		LiveInverter: strings.TrimSpace(r.PostFormValue("live_inverter")),
		BatteryPower: strings.TrimSpace(r.PostFormValue("battery_power")),
		LiveReserve:  strings.TrimSpace(r.PostFormValue("live_reserve")),
		Until:        strings.TrimSpace(r.PostFormValue("battery_until")),
		ReadyBy:      strings.TrimSpace(r.PostFormValue("ready_by")),
		LiveBattery:  strings.TrimSpace(r.PostFormValue("live_battery")),
		Evcc:         strings.TrimSpace(r.PostFormValue("evcc_url")),
		Zone:         strings.TrimSpace(r.PostFormValue("time_zone")),
	}
}

// changes checks the form and returns the settings to store, or nil with
// a line under each field that is not right.
func (f *siteForm) changes() []*inventoryv1.SettingChange {
	f.Errors = map[string]string{}
	switch {
	case f.Name == "":
		f.Errors["site-name"] = "Give the site a name."
	case utf8.RuneCountInString(f.Name) > _siteNameMax:
		f.Errors["site-name"] = fmt.Sprintf("Keep the name to %d characters.", _siteNameMax)
	case strings.IndexFunc(f.Name, unicode.IsControl) >= 0:
		f.Errors["site-name"] = "Write the name on one line."
	}
	above := func(id, raw, unit string) float64 {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 1e9 {
			f.Errors[id] = "Enter a number of " + unit + " above 0."
			return 0
		}
		return v
	}
	// The place is stored with its kind. What another place asked for
	// stays stored: the site may go back to it.
	p, _ := placeNamed(f.Place)
	site := []*inventoryv1.SettingChange{
		{Key: _keySiteName, Value: f.Name},
		{Key: _keySitePlace, Value: p.Value},
		{Key: _keySiteKind, Value: p.Kind},
	}
	if f.Live() {
		// A real site keeps its own clock, and a solar one is read at
		// its own evcc.
		switch _, err := time.LoadLocation(f.Zone); {
		case f.Zone == "":
			f.Errors["tz"] = "Enter the site's time zone, such as Europe/Berlin."
		case err != nil || f.Zone == "Local":
			f.Errors["tz"] = "Enter a time zone such as Europe/Berlin or UTC."
		default:
			site = append(site, &inventoryv1.SettingChange{Key: _keySiteTimeZone, Value: f.Zone})
		}
		if p.Value == _placeSolar {
			switch {
			case f.Evcc == "":
				f.Errors["evcc"] = "Enter this site's evcc address."
			case !goodEvccURL(f.Evcc):
				f.Errors["evcc"] = "Enter an address such as http://192.168.1.20:7070."
			default:
				site = append(site, &inventoryv1.SettingChange{Key: _keySiteEvccURL, Value: f.Evcc})
			}
		}
	}
	switch {
	case p.Breaker():
		// The person gives what they know, and the limit is the sum.
		amps := above("amps", f.Amps, "amps")
		volts := above("volts", f.Volts, "volts")
		share, err := strconv.ParseFloat(f.Share, 64)
		if err != nil || math.IsNaN(share) || share < 1 || share > 100 {
			f.Errors["share"] = "Enter a percentage from 1 to 100."
		}
		if len(f.Errors) > 0 {
			return nil
		}
		limit := math.Round(breakerLimitW(amps, volts, share, f.Supply))
		if limit < 1 {
			f.Errors["amps"] = "These numbers leave less than 1 W for your GPUs and servers."
			return nil
		}
		return append(site,
			&inventoryv1.SettingChange{Key: _keySiteAmps, Value: number(amps)},
			&inventoryv1.SettingChange{Key: _keySiteVolts, Value: number(volts)},
			&inventoryv1.SettingChange{Key: _keySiteSupply, Value: f.Supply},
			&inventoryv1.SettingChange{Key: _keySiteShare, Value: number(share)},
			&inventoryv1.SettingChange{Key: _keySiteLimit, Value: number(limit)},
		)
	case p.Kind == _kindGrid:
		// One number: the power for a rack, or the limit of a shared
		// connection.
		id, raw := "limit", f.Limit
		if p.Value == _placeRack {
			id, raw = "rack", f.Rack
		}
		limit := above(id, raw, "kW")
		// Only a shared connection has another load. Left empty, none is
		// stored: a recorded day then has nothing to be scaled to.
		peak := &inventoryv1.SettingChange{Key: _keySitePeak}
		if p.Shared() && f.Peak != "" {
			peakKW := above("peak", f.Peak, "kW")
			peak.Value = number(peakKW * 1000)
			if limit > 0 && peakKW > limit {
				f.Errors["peak"] = "Charger peak cannot be above the grid connection."
			}
		}
		if len(f.Errors) > 0 {
			return nil
		}
		site = append(site, &inventoryv1.SettingChange{Key: _keySiteLimit, Value: number(limit * 1000)})
		if p.Shared() {
			site = append(site, peak)
		}
		return site
	}
	if f.Live() {
		// A real solar site: what evcc cannot know.
		inv := above("live-inv", f.LiveInverter, "kW")
		power := above("bp", f.BatteryPower, "kW")
		// Nothing fills the reserve: an empty one is refused.
		reserve, err := strconv.ParseFloat(f.LiveReserve, 64)
		if err != nil || math.IsNaN(reserve) || reserve < 0 || reserve > _reserveMaxPct {
			f.Errors["live-reserve"] = fmt.Sprintf("Enter a percentage from 0 to %d.", _reserveMaxPct)
		}
		// The two times may be left empty.
		minutes := func(id, raw string) int {
			t, err := time.Parse("15:04", raw)
			if err != nil {
				f.Errors[id] = "Enter a time such as 07:30."
				return -1
			}
			return t.Hour()*60 + t.Minute()
		}
		until, ready := -1, -1
		if f.Until != "" {
			until = minutes("until", f.Until)
		}
		if f.ReadyBy != "" {
			ready = minutes("ready", f.ReadyBy)
		}
		switch {
		case f.ReadyBy != "" && f.Until == "":
			f.Errors["ready"] = "Enter \"Battery must last until\" too."
		case until >= 0 && ready >= 0 && ready-until < 60:
			f.Errors["ready"] = "Enter a time at least an hour after \"Battery must last until\"."
		}
		var size float64
		if f.Box.NeedSize() || f.LiveBattery != "" {
			// evcc gives no size, or one is typed anyway: it is used
			// only while evcc gives none.
			size = above("live-batt", f.LiveBattery, "kWh")
		}
		if len(f.Errors) > 0 {
			return nil
		}
		site = append(site,
			&inventoryv1.SettingChange{Key: _keySiteRatedAC, Value: number(inv * 1000)},
			&inventoryv1.SettingChange{Key: _keySiteMaxDischarge, Value: number(power * 1000)},
			&inventoryv1.SettingChange{Key: _keySiteReserve, Value: number(reserve)},
			&inventoryv1.SettingChange{Key: _keyBatteryUntil, Value: f.Until},
			&inventoryv1.SettingChange{Key: _keyReadyBy, Value: f.ReadyBy},
		)
		if size > 0 {
			site = append(site, &inventoryv1.SettingChange{Key: _keySiteBattery, Value: number(size * 1000)})
		}
		return site
	}
	pv := above("pv", f.PV, "kW")
	inv := above("inv", f.Inverter, "kW")
	batt := above("batt", f.Battery, "kWh")
	reserve, err := strconv.ParseFloat(f.Reserve, 64)
	if err != nil || math.IsNaN(reserve) || reserve < 0 || reserve > _reserveMaxPct {
		f.Errors["reserve"] = fmt.Sprintf("Enter a percentage from 0 to %d.", _reserveMaxPct)
	}
	if len(f.Errors) > 0 {
		return nil
	}
	return append(site,
		&inventoryv1.SettingChange{Key: _keySitePVPeak, Value: number(pv * 1000)},
		&inventoryv1.SettingChange{Key: _keySiteRatedAC, Value: number(inv * 1000)},
		&inventoryv1.SettingChange{Key: _keySiteBattery, Value: number(batt * 1000)},
		&inventoryv1.SettingChange{Key: _keySiteReserve, Value: number(reserve)},
	)
}

// newSiteDefaults fills New site: a solar site with the simulator's own
// sizes, which the fields of that type open with.
func (s *Server) newSiteDefaults(ctx context.Context) *siteForm {
	site, err := s.sim.site(ctx)
	form := newSiteForm(siteSettings{Place: placeOf(_placeSolar, _kindSolar)}, site)
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
	}
	return form
}

// refused reports whether the line under a form's fields is an error
// with the GPU servers known now: a limit under what they draw at their
// lowest. The form is then drawn again and nothing is stored. With no
// GPU server known there is nothing to compare the limit with.
func (s *Server) refused(ctx context.Context, form *siteForm) bool {
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
		return false
	}
	form.Fleet = f
	return form.Check().Error
}

func (s *Server) handleNewSite(w http.ResponseWriter, r *http.Request, sess session) {
	form := s.newSiteDefaults(r.Context())
	form.Source = _sourceSimulation
	// A link may name the type the page opens with.
	if p, ok := placeNamed(r.URL.Query().Get("type")); ok {
		form.Place = p.Value
	}
	// A real site is offered the install's own evcc address and time
	// zone, and the address offered is checked when the page opens.
	form.Evcc, form.Zone = s.cfg.EvccURL, s.chartZone(r.Context())
	s.renderNewSite(w, r, sess, http.StatusOK, form)
}

func (s *Server) handleNewSitePost(w http.ResponseWriter, r *http.Request, sess session) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	form := siteFormOf(r)
	if p, _ := placeNamed(form.Place); form.Live() && !liveType(p) {
		// A real site is not an EV charging site yet: the page does not
		// offer it.
		form.Place = _placeRack
		form.Errors = map[string]string{}
		s.renderNewSite(w, r, sess, http.StatusBadRequest, form)
		return
	}
	if form.LiveSolar() {
		// What evcc has at the address typed. A site is made whatever
		// answers there, and reads nothing until evcc does.
		form.Box = s.checkEvcc(r.Context(), form.Evcc, false)
	}
	if r.PostFormValue("check") != "" {
		// "Check" without a script: the page again, with the box.
		form.Errors = map[string]string{}
		s.renderNewSite(w, r, sess, http.StatusOK, form)
		return
	}
	changes := form.changes()
	// A real site has no GPU server when it is made: nothing is known of
	// what its GPUs draw, and no limit is refused for it.
	if changes == nil || (!form.Live() && s.refused(r.Context(), form)) {
		s.renderNewSite(w, r, sess, http.StatusBadRequest, form)
		return
	}
	s.opMu.Lock()
	id, err := s.addSite(r.Context(), form.Source, changes)
	s.opMu.Unlock()
	switch {
	case status.Code(err) == codes.FailedPrecondition:
		form.Problem = _runGoing
		s.renderNewSite(w, r, sess, http.StatusConflict, form)
		return
	case err != nil:
		s.cfg.Logger.Printf("console: store the site: %v", err)
		form.Problem = "The site could not be saved: the inventory manager did not take it. Try again."
		s.renderNewSite(w, r, sess, http.StatusBadGateway, form)
		return
	}
	if form.Live() {
		// Next the site's GPU servers are added, with its own token.
		s.forgetRealSites()
		http.Redirect(w, r, pageOf(id, "/gpus/add"), http.StatusSeeOther)
		return
	}
	// The install's token is made with the first site. Should the
	// inventory manager not answer now, "Add your GPU servers" makes it.
	if _, err := s.siteToken(r.Context()); err != nil {
		s.cfg.Logger.Printf("console: %v", err)
	}
	http.Redirect(w, r, "/replay", http.StatusSeeOther)
}

// limitsSet reports whether limits are being set on real GPUs: a real
// site is then neither made nor deleted. False when the inventory
// manager does not answer: it keeps the rule itself.
func (s *Server) limitsSet(ctx context.Context) bool {
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
		return false
	}
	settings, err := s.settings(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list settings: %v", err)
		return false
	}
	return f.Mode() == _modeReal && limitStateOf(f, settings) == _limitsSet
}

// renderNewSite shows New site.
func (s *Server) renderNewSite(w http.ResponseWriter, r *http.Request, sess session, code int, form *siteForm) {
	f, err := s.fleet(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	p := s.newPage(r, sess, "sites", "New site", &f)
	p.Shell.InSite = false
	p.Parent, p.ParentURL = "", ""
	form.Fleet = f
	if form.Live() {
		// A real site has no GPU servers until it is made: the page
		// says nothing of what GPUs draw.
		form.Fleet = fleet{}
	}
	if form.Box == nil {
		// The box is on the page whatever is chosen: choosing "Real
		// site" and "Solar + battery" shows it.
		form.Box = s.checkEvcc(r.Context(), form.Evcc, false)
	}
	form.BoxURL = "/sites/new/evcc"
	p.Site = form
	p.CancelURL = "/sites"
	s.render(w, r, code, s.pages["new-site"], "layout", p)
}

func (s *Server) handleSitePage(w http.ResponseWriter, r *http.Request, sess session) {
	f, err := s.fleet(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	p := s.newPage(r, sess, "site", "Site", &f)
	if p.settings == nil {
		p.Site = &siteForm{Fixed: true, Problem: "The inventory manager did not answer, so the site cannot be shown. Reload the page to try again."}
		s.render(w, r, http.StatusBadGateway, s.pages["site"], "layout", p)
		return
	}
	// A size not stored yet is shown as the simulator has it.
	site, err := s.sim.site(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
	}
	p.Site = newSiteForm(siteOf(p.settings), site)
	p.Site.Fixed, p.Site.Fleet = true, f
	p.Site.Real = isLive(p.settings)
	p.Site.IdleRelease = p.settings[_keyIdleRelease].GetValue() == _on
	p.Site.Saved = r.URL.Query().Get("saved") == "1"
	if p.Site.Real {
		p.Site.liveOf(p.settings, s.chartZone(r.Context()))
	}
	if p.Site.LiveSolar() {
		p.Site.liveSolarOf(p.settings)
		p.Site.Box = s.checkEvcc(r.Context(), p.Site.Evcc, true)
	}
	s.sitePageParts(r, p.Site)
	s.render(w, r, http.StatusOK, s.pages["site"], "layout", p)
}

func (s *Server) handleSitePagePost(w http.ResponseWriter, r *http.Request, sess session) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	form := siteFormOf(r)
	f, err := s.fleet(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	p := s.newPage(r, sess, "site", "Site", &f)
	code := http.StatusBadRequest
	if p.settings == nil {
		form.Problem, code = "The changes could not be saved: the inventory manager did not answer. Try again.", http.StatusBadGateway
	} else {
		// The type was chosen when the site was made: it is not the
		// form's to change.
		form.Place = siteOf(p.settings).Place.Value
		form.Fleet = f
		form.Real = isLive(p.settings)
		form.IdleRelease = r.PostFormValue("idle_release") == _on
		form.Fixed = true
		if form.LiveSolar() {
			form.Box = s.checkEvcc(r.Context(), form.Evcc, true)
		}
		if r.PostFormValue("check") != "" {
			// "Check" without a script: the page again, with the box.
			form.Errors = map[string]string{}
			s.sitePageParts(r, form)
			p.Site = form
			s.render(w, r, http.StatusOK, s.pages["site"], "layout", p)
			return
		}
		if changes := form.changes(); changes != nil && !form.Check().Error {
			if form.Real {
				// A real site has the switch a replay has on its page.
				release := _off
				if form.IdleRelease {
					release = _on
				}
				changes = append(changes, &inventoryv1.SettingChange{Key: _keyIdleRelease, Value: release})
			}
			err := s.storeSettings(r.Context(), changes)
			if err == nil {
				s.forgetRealSites()
				http.Redirect(w, r, sitePage(r, "/site?saved=1"), http.StatusSeeOther)
				return
			}
			s.cfg.Logger.Printf("console: store the site: %v", err)
			form.Problem, code = "The changes could not be saved: the inventory manager did not take them. Try again.", http.StatusBadGateway
		}
	}
	form.Fixed, form.Fleet = true, f
	s.sitePageParts(r, form)
	p.Site = form
	s.render(w, r, code, s.pages["site"], "layout", p)
}

// serversView is the part of "Add your GPU servers" that reloads: the
// servers found and whether the next step can start.
type serversView struct {
	Rows []serverRow
	// Ready is the line beside "Continue to data", such as "8 GPUs on 2
	// servers"; empty while no server reports. ReadyVerb is "is" or
	// "are", to go with it.
	Ready, ReadyVerb string
	// ReadyLine is the line beside "Continue": "2 servers ready."
	ReadyLine string
	// Error says that the inventory manager did not answer.
	Error string
	// Mode is the installation's tag beside the page's title, empty
	// until a server is known. Real says that the servers have real GPUs
	// or that none is known yet: the page then says that the agents
	// start in Recommend only.
	Mode string
	Real bool
	// Mixed is said while simulated and real servers are connected.
	Mixed string
	// Next is where "Continue" leads: New site with no site, else the
	// Replay page. Remove is the command that takes the agents off.
	Next, Remove string
	// Site is the name of the real site the page adds servers to: empty
	// on the simulated side. Shared is true when "A cluster shared with
	// other sites" is chosen, and Label is then the command that labels
	// the site's servers.
	Site   string
	Shared bool
	Label  string
}

// serverRow is one server of the table.
type serverRow struct {
	Name      string
	GPUs      string
	Range     string
	Reporting bool
	// Mode is "Recommend only", "Setting limits" or "Cannot set limits".
	Mode string
}

// newServersView builds the table from the fleet.
func newServersView(f fleet) serversView {
	var v serversView
	var gpus, servers int
	for _, sv := range f.Servers {
		row := serverRow{Name: sv.Name, Reporting: sv.Reporting, Mode: sv.ModeText()}
		models := map[string]int{}
		var lo, hi int64
		for i, g := range sv.GPUs {
			models[g.Model]++
			if i == 0 || g.MinMW < lo {
				lo = g.MinMW
			}
			hi = max(hi, g.MaxMW)
		}
		var names []string
		for model := range models {
			names = append(names, model)
		}
		sort.Strings(names)
		var parts []string
		for _, model := range names {
			parts = append(parts, fmt.Sprintf("%d × %s", models[model], report.ShortModel(model)))
		}
		row.GPUs = strings.Join(parts, ", ")
		if len(sv.GPUs) == 0 {
			row.GPUs = "No GPUs"
		} else {
			row.Range = fmt.Sprintf("%d to %d W", (lo+500)/1000, (hi+500)/1000)
		}
		if sv.Reporting {
			servers++
			gpus += len(sv.GPUs)
		}
		v.Rows = append(v.Rows, row)
	}
	if servers > 0 {
		v.Ready = plural(gpus, "GPU", "GPUs") + " on " + plural(servers, "server", "servers")
		v.ReadyVerb = "are"
		v.ReadyLine = plural(servers, "server", "servers") + " ready."
		if gpus == 1 {
			v.ReadyVerb = "is"
		}
	}
	mode := f.Mode()
	v.Mode, v.Real = f.Tag(), mode == _modeReal || mode == _modeNone
	if mode == _modeMixed {
		v.Mixed = _mixedServers
	}
	v.Next, v.Remove = "/replay", removeCommand()
	return v
}

// serversView reads the servers for "Add your GPU servers".
func (s *Server) serversView(ctx context.Context) (serversView, fleet) {
	f, err := s.fleet(ctx)
	view := newServersView(f)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
		view.Error = "The inventory manager did not answer. Trying again."
	}
	all, open, err := s.sites(ctx)
	switch {
	case err != nil:
	case len(all) == 0:
		// With no site the next step is to make one.
		view.Next = "/sites/new"
	case siteIn(ctx) != 0 && open != nil:
		// A real site: its own servers, and Live after them.
		view.Site, view.Next = newSiteCard(open, 0, nil).Name, "/live"
		view.Mode, view.Mixed = "", ""
	}
	return view, f
}

// _siteLabel is the node label that sets a real site's servers apart on a
// cluster shared with other sites.
const _siteLabel = "wattplane-site"

// siteSlug is what names the real site id in its node label and in the
// name of its agents' release: its name in lower-case letters, digits and
// dashes, and "site-ID" when that is empty or another real site's too.
func siteSlug(id int64, all []*inventoryv1.Site) string {
	slug := func(st *inventoryv1.Site) string {
		var b strings.Builder
		dash := false
		for _, r := range strings.ToLower(st.GetSettings()[_keySiteName]) {
			switch {
			case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
				if dash && b.Len() > 0 {
					b.WriteByte('-')
				}
				dash = false
				b.WriteRune(r)
			default:
				dash = true
			}
		}
		out := b.String()
		// A Helm release name holds 53 characters.
		if limit := 53 - len(_installRelease) - 1; len(out) > limit {
			out = strings.TrimRight(out[:limit], "-")
		}
		return out
	}
	fallback := "site-" + strconv.FormatInt(id, 10)
	var mine string
	for _, st := range all {
		if st.GetId() == id {
			mine = slug(st)
		}
	}
	if mine == "" {
		return fallback
	}
	for _, st := range all {
		if st.GetReal() && st.GetId() != id && slug(st) == mine {
			return fallback
		}
	}
	return mine
}

func (s *Server) handleAddServers(w http.ResponseWriter, r *http.Request, sess session) {
	ctx := r.Context()
	view, f := s.serversView(ctx)
	p := s.newPage(r, sess, "gpus", "Add servers", &f)
	p.Parent, p.ParentURL = "GPUs", "/gpus"
	if !p.Shell.InSite {
		// With no site the page stands alone, as New site does.
		p.Page, p.Parent, p.ParentURL = "sites", "", ""
	}
	p.Servers = &view
	s.withInstall(ctx, &p)
	if view.Site != "" {
		// A real site: its own command, with its own token.
		p.Title, p.Parent, p.ParentURL = "Add GPU servers", "", ""
		if r.URL.Query().Get("cluster") == "shared" && p.Install != "" {
			all, _, _ := s.sites(ctx)
			slug := siteSlug(siteIn(ctx), all)
			release := _installRelease + "-" + slug
			view.Shared = true
			view.Label = fmt.Sprintf("kubectl label node <server> <server> %s=%s", _siteLabel, slug)
			view.Remove = removeCommandOf(release)
			p.Install = strings.Replace(p.Install, "helm install "+_installRelease+" ", "helm install "+release+" ", 1) +
				fmt.Sprintf(" \\\n  --set nodeSelector.%s=%s", _siteLabel, slug)
		}
	}
	s.render(w, r, http.StatusOK, s.pages["add-servers"], "layout", p)
}

func (s *Server) handleAddServersLive(w http.ResponseWriter, r *http.Request, _ session) {
	view, _ := s.serversView(r.Context())
	s.render(w, r, http.StatusOK, s.pages["add-servers"], "live", page{Servers: &view})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request, sess session) {
	f, fleetErr := s.fleet(r.Context())
	if fleetErr != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", fleetErr)
	}
	p := s.newPage(r, sess, "settings", "Settings", &f)
	if p.settings == nil {
		p.Problem = "The inventory manager did not answer, so the settings cannot be shown. Reload the page to try again."
		s.render(w, r, http.StatusBadGateway, s.pages["settings"], "layout", p)
		return
	}
	// A replay is the simulated side's: a real site's settings are as
	// stored while one runs.
	real := siteIn(r.Context()) != 0
	p.All = s.allSettings(p.settings, f, fleetErr, !real && s.live() != nil)
	if real {
		p.All.Site = p.Shell.Site
		p.All.SiteFlag = "--site " + strconv.FormatInt(siteIn(r.Context()), 10)
	}
	s.render(w, r, http.StatusOK, s.pages["settings"], "layout", p)
}

// allSettings builds the read-only part of Settings from the settings and
// the fleet as they were just read. fleetErr is why the fleet could not be
// read, nil if it was.
func (s *Server) allSettings(settings map[string]*inventoryv1.Setting, f fleet, fleetErr error, running bool) *allSettings {
	all := newAllSettings(settings, running)
	switch {
	case fleetErr != nil:
		all.ModelsProblem = "The inventory manager did not answer, so the GPUs cannot be listed. Reload the page to try again."
	case f.GPUs == 0:
		all.ModelsProblem = "No GPU server has reported yet."
	default:
		all.Models = newModelLimits(f, siteSafeLimitMW(settings))
	}
	return &all
}
