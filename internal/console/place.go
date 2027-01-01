// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"fmt"
	"math"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// Where the GPUs are. A place decides which power source the site has,
// what "Create your site" asks for and how the pages name the limit. The
// site controller never reads it: it reads the site's kind and the
// connection limit.

// The settings a place stores besides site.kind and site.connection_limit:
// the place itself, and for a room or a venue the four inputs its limit
// is worked out from.
const (
	_keySitePlace    = "site.place"
	_keySiteEvccURL  = "site.evcc_url"
	_keySiteTimeZone = "site.time_zone"
	_keySiteAmps     = "site.breaker_amps"
	_keySiteVolts    = "site.voltage"
	_keySiteSupply   = "site.supply"
	_keySiteShare    = "site.breaker_share"
)

// The values of site.place.
const (
	_placeRack   = "rack"
	_placeRoom   = "room"
	_placeVenue  = "venue"
	_placeShared = "shared"
	_placeSolar  = "solar_battery"
)

// The values of site.supply.
const (
	_supplySingle = "single_phase"
	_supplyThree  = "three_phase"
)

const (
	// _defaultSharePct is the share of a breaker the form opens with.
	_defaultSharePct = 80
	// _threePhase is the square root of three as the page writes it: the
	// power of a three-phase supply is this times the voltage between
	// phases times the amps.
	_threePhase = 1.732
)

// place is one answer to "Where are your GPUs?".
type place struct {
	// Value is what site.place stores, Name what the pages show, Line the
	// line under it, and Kind the site's kind with it.
	Value, Name, Line, Kind string
	// LimitName is what the limit is called on this place's pages, as a
	// label, limit the same inside a sentence after "under" or "over",
	// and limitNoun the same after "no" or "the".
	LimitName, limit, limitNoun string
	// source is what the limit belongs to: "the rack", "the breaker" or
	// "the connection".
	source string
	// Tag is the result's tag when no reading was over the limit.
	Tag string
}

// _places are the five places in the order the form lists them.
var _places = []place{
	{
		Value: _placeRack, Name: "Data center rack", Line: "A set amount of power per rack.", Kind: _kindGrid,
		LimitName: "Rack power", limit: "the rack's power", limitNoun: "rack power", source: "the rack",
		Tag: "Stayed under the rack's power",
	},
	{
		Value: _placeRoom, Name: "Room or closet", Line: "One wall circuit behind a breaker.", Kind: _kindGrid,
		LimitName: "Breaker", limit: "the breaker", limitNoun: "breaker", source: "the breaker",
		Tag: "Stayed under the breaker",
	},
	{
		Value: _placeVenue, Name: "Temporary venue", Line: "The power you are given.", Kind: _kindGrid,
		LimitName: "Breaker", limit: "the breaker", limitNoun: "breaker", source: "the breaker",
		Tag: "Stayed under the breaker",
	},
	{
		Value: _placeShared, Name: "EV charging site", Line: "What the chargers leave unused.", Kind: _kindGrid,
		LimitName: "Grid connection", limit: "the grid connection", limitNoun: "grid connection", source: "the grid connection",
		Tag: "Limit held",
	},
	{
		Value: _placeSolar, Name: "Solar + battery", Line: "What the sun and battery can give.", Kind: _kindSolar,
	},
}

// placeOf returns the place stored as value on a site of the kind given.
// A value that is none of the five, or one of the other kind, gives the
// place that matches the kind: a solar site is "Solar and battery" and a
// grid site a shared connection. So a site made before places were
// stored keeps working.
func placeOf(value, kind string) place {
	if kind != _kindGrid {
		kind = _kindSolar
	}
	for _, p := range _places {
		if p.Value == value && p.Kind == kind {
			return p
		}
	}
	if kind == _kindGrid {
		return placeOf(_placeShared, _kindGrid)
	}
	return placeOf(_placeSolar, _kindSolar)
}

// placeNamed returns the place a form names, and whether it is one of
// the five.
func placeNamed(value string) (place, bool) {
	for _, p := range _places {
		if p.Value == value {
			return p, true
		}
	}
	return place{}, false
}

// runPlace is the place a run was replayed on.
func runPlace(run *inventoryv1.Run) place {
	return placeOf(run.GetSite().GetPlace(), run.GetSite().GetKind())
}

// Breaker reports whether the place's limit is worked out from a
// breaker: a room or a venue.
func (p place) Breaker() bool { return p.Value == _placeRoom || p.Value == _placeVenue }

// Shared reports whether something else draws on the place's connection.
func (p place) Shared() bool { return p.Value == _placeShared }

// others names what else draws on the place's connection: as a label,
// and inside a sentence.
func (p place) others() (label, noun string) {
	if p.Shared() {
		return "Charger load", "the chargers"
	}
	return "Rest of the load", "the rest of the load"
}

// missing says why every GPU is at its safe limit on a site of this
// place with no limit stored.
func (p place) missing() string {
	return fmt.Sprintf("No %s is stored, so every GPU is held at its safe limit.", p.limitNoun)
}

// breakerLimitW is the limit a breaker gives, in watts: for a
// single-phase supply amps times volts times the share, and for a
// three-phase one 1.732 times the volts between phases times the amps
// times the share. sharePct is in percent.
func breakerLimitW(amps, volts, sharePct float64, supply string) float64 {
	w := amps * volts * sharePct / 100
	if supply == _supplyThree {
		w *= _threePhase
	}
	return w
}

// breakerSum writes the sum as the page shows it under the fields, such
// as "16 A × 230 V × 80% = 2.9 kW for your GPUs and servers".
func breakerSum(amps, volts, sharePct float64, supply string) string {
	kW := trim(math.Round(breakerLimitW(amps, volts, sharePct, supply)/100)/10, 1)
	if supply == _supplyThree {
		return fmt.Sprintf("%.3f × %s V × %s A × %s%% = %s kW for your GPUs and servers",
			_threePhase, number(volts), number(amps), number(sharePct), kW)
	}
	return fmt.Sprintf("%s A × %s V × %s%% = %s kW for your GPUs and servers", number(amps), number(volts), number(sharePct), kW)
}
