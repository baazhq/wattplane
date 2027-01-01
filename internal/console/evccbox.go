// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The words a failed read of a real site starts with, as the site
// controller writes them (docs/settings.md).
const (
	_wordEvccNotSet       = "evcc_not_set"
	_wordEvccUnreachable  = "evcc_unreachable"
	_wordEvccDeviceFailed = "evcc_device_failed"
	_wordEvccNoSolar      = "evcc_no_solar"
	_wordEvccNoBattery    = "evcc_no_battery"
	_wordEvccInterval     = "evcc_interval"
	_wordEvccStale        = "evcc_stale"
	_wordNumberMissing    = "number_missing"
)

// _evccPage is the docs page "Connect evcc".
const _evccPage = "evcc.md"

// evccSays is the "evcc" of the site controller's GET /status: what the
// controller last read of evcc. Only the controller talks to evcc.
type evccSays struct {
	URLSet bool `json:"url_set"`
	// OK is nil before the controller has asked evcc.
	OK              *bool     `json:"ok"`
	Word            string    `json:"word"`
	ReadAt          time.Time `json:"read_at"`
	IntervalSeconds float64   `json:"interval_seconds"`
	DeviceFailed    bool      `json:"device_failed"`
	// HasSolar and HasBattery are nil when evcc gave no state.
	HasSolar   *bool    `json:"has_solar"`
	HasBattery *bool    `json:"has_battery"`
	PVW        *float64 `json:"pv_w"`
	BatteryW   *float64 `json:"battery_w"`
	SoCPct     *float64 `json:"soc_pct"`
	// CapacityWh is nil when evcc gives no size for the battery.
	CapacityWh *float64 `json:"capacity_wh"`
}

// The states of the box "Inverter and battery".
const (
	_boxConnected = "connected"
	_boxNotFound  = "not-found"
	_boxFailed    = "failed"
	_boxDown      = "down"
	_boxUnset     = "unset"
)

// evccBox is the box "Inverter and battery" of New site and of the Site
// page: what evcc has, as the site controller last read it.
type evccBox struct {
	// State is one of the _box values, Title the words beside the dot and
	// Line the sentence of a box with no numbers.
	State, Title, Line string
	// OpenURL is where "Open evcc" leads: empty when none is set.
	// ConnectURL is where "Connect evcc" leads, on a box of an install
	// with no evcc.
	OpenURL, ConnectURL string
	// Solar, Battery and Size are "Solar now", "Battery now" and
	// "Battery size", on a connected box. Size is empty when evcc gives
	// none: the form then asks for it.
	Solar, Battery, Size string
	// SizeKWh is the size evcc gives, zero when it gives none.
	SizeKWh float64
}

// Numbers reports whether the box has numbers: evcc answers, with solar
// and a battery. Without them a site is not made.
func (b *evccBox) Numbers() bool { return b != nil && b.State == _boxConnected }

// NeedSize reports whether the form asks for the battery's size: evcc
// answers and gives none.
func (b *evccBox) NeedSize() bool { return b.Numbers() && b.SizeKWh <= 0 }

// newEvccBox words what the controller read of evcc. up is false when
// the controller did not answer. staleAfter is the controller's
// supply_stale_after duration, used to word an evcc_interval error.
func newEvccBox(says evccSays, up bool, openURL, docsURL, staleAfter string) *evccBox {
	b := &evccBox{OpenURL: openURL}
	has := func(v *bool) bool { return v != nil && *v }
	switch {
	case !up:
		b.State, b.Title, b.Line = _boxDown, "Not answering", "The site controller is not responding."
	case !says.URLSet:
		b.State, b.Title, b.Line = _boxUnset, "Not connected", "evcc is not connected to this install."
		b.OpenURL = ""
		if docsURL != "" {
			b.ConnectURL = strings.TrimSuffix(docsURL, "/") + "/" + _evccPage
		}
	case says.DeviceFailed:
		b.State, b.Title, b.Line = _boxFailed, "Not working", "evcc could not start a device. Open evcc to see which."
	case says.OK == nil || says.HasSolar == nil || says.HasBattery == nil:
		// Not asked yet, or no state came back.
		b.State, b.Title, b.Line = _boxDown, "Not answering", "evcc is not answering."
	case !has(says.HasSolar) && !has(says.HasBattery):
		b.State, b.Title, b.Line = _boxNotFound, "Not found yet", "Add your inverter and battery in evcc. WattPlane reads them from there."
	case !has(says.HasBattery):
		b.State, b.Title, b.Line = _boxNotFound, "Not found yet", "Add your battery in evcc. WattPlane reads it from there."
	case !has(says.HasSolar):
		b.State, b.Title, b.Line = _boxNotFound, "Not found yet", "Add your solar in evcc. WattPlane reads it from there."
	case says.Word == _wordEvccInterval:
		b.State, b.Title, b.Line = _boxFailed, "Too slow", "evcc refreshes too slowly."
		if after, err := time.ParseDuration(staleAfter); err == nil && says.IntervalSeconds > 0 {
			b.Line = "evcc refreshes every " + trim(says.IntervalSeconds, 1) + " s. WattPlane needs " + trim(after.Seconds(), 1) + " s or less."
		}
	default:
		b.State, b.Title = _boxConnected, "Connected"
		if says.PVW != nil {
			b.Solar = kw(*says.PVW)
		}
		if says.SoCPct != nil {
			b.Battery = trim(*says.SoCPct, 0) + "%"
		}
		if says.CapacityWh != nil && *says.CapacityWh > 0 {
			b.SizeKWh = *says.CapacityWh / 1000
			b.Size = trim(b.SizeKWh, 1) + " kWh"
		}
	}
	return b
}

// goodEvccURL reports whether address can be the address of an evcc: an
// http or https address with a host.
func goodEvccURL(address string) bool {
	u, err := url.Parse(address)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// evccOpenURL is where "Open evcc" leads for a site whose evcc address is
// address: the install's evcc_link when the address is the install's own
// evcc_url, and else the address itself. Empty with no address.
func (s *Server) evccOpenURL(address string) string {
	switch {
	case address == "" || !goodEvccURL(address):
		return ""
	case address == s.cfg.EvccURL && s.cfg.EvccLink != "":
		return s.cfg.EvccLink
	}
	return address
}

// checkEvcc reads the evcc at address once and words the answer for the
// box "Inverter and battery". Only the site controller talks to evcc: the
// console sends it the address (POST /evcc/check). fixed is true on the
// Site page, whose site exists already.
func (s *Server) checkEvcc(ctx context.Context, address string, fixed bool) *evccBox {
	address = strings.TrimSpace(address)
	switch {
	case address == "":
		return &evccBox{State: _boxUnset, Title: "Not checked yet", Line: "Type this site's evcc address and press Check."}
	case !goodEvccURL(address):
		return &evccBox{State: _boxUnset, Title: "Not checked yet", Line: "That is not an address such as http://192.168.1.20:7070."}
	}
	var out struct {
		Evcc       evccSays `json:"evcc"`
		StaleAfter string   `json:"supply_stale_after"`
	}
	body, _ := json.Marshal(map[string]string{"url": address})
	cctx, cancel := context.WithTimeout(ctx, 2*s.cfg.Timeout)
	defer cancel()
	up := false
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, s.cfg.ControllerURL+"/evcc/check", bytes.NewReader(body))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		if resp, err := s.cfg.HTTPClient.Do(req); err == nil {
			raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			up = rerr == nil && resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &out) == nil
		}
	}
	box := newEvccBox(out.Evcc, up, s.evccOpenURL(address), s.cfg.DocsURL, out.StaleAfter)
	if up && box.State == _boxDown {
		box.Line = "Nothing answers at this address. The site can still be made, and it reads nothing until evcc answers."
		if fixed {
			box.Line = "Nothing answers at this address. The site reads nothing until evcc answers."
		}
	}
	return box
}

// handleEvccBox serves the box alone, for the address in its "url":
// "Check" on New site and on the Site page reads it.
func (s *Server) handleEvccBox(w http.ResponseWriter, r *http.Request, _ session) {
	fixed := r.URL.Path == "/site/evcc"
	s.render(w, r, http.StatusOK, s.pages["new-site"], "evcc-box", s.checkEvcc(r.Context(), r.URL.Query().Get("url"), fixed))
}
