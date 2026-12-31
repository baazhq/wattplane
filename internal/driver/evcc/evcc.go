// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package evcc reads a site's solar and battery numbers from an evcc that
// runs next to WattPlane (https://docs.evcc.io). evcc is a separate
// program: this package holds none of its code. It asks one thing of it
// over HTTP, GET /api/state, and never writes to it.
//
// The paths are those of evcc 0.321.1, where the answer has no outer
// "result".
package evcc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/baazhq/wattplane/internal/site"
)

// The words a failed read starts with. Each is stable: the pages and the
// checks go by them.
const (
	// WordNotSet: the site's type needs evcc and no address is set.
	WordNotSet = "evcc_not_set"
	// WordUnreachable: an HTTP error, a timeout, a status other than 200,
	// JSON that does not parse, or a missing path.
	WordUnreachable = "evcc_unreachable"
	// WordDeviceFailed: the state has a fatal list that is not empty.
	// evcc could not start one of its devices.
	WordDeviceFailed = "evcc_device_failed"
	// WordNoSolar and WordNoBattery: evcc has no solar meter, or no
	// battery.
	WordNoSolar   = "evcc_no_solar"
	WordNoBattery = "evcc_no_battery"
	// WordInterval: evcc refreshes its numbers less often than a reading
	// may be old.
	WordInterval = "evcc_interval"
	// WordStale: the solar power is 0 or below and the battery power is 0
	// or below, which a running site with no grid cannot show.
	WordStale = "evcc_stale"
)

// Name is what a reading of evcc's state is named in what is stored: it
// is of no device WattPlane reads itself.
const Name = "evcc"

// DefaultTimeout is how long one read may take when none is configured.
const DefaultTimeout = 3 * time.Second

// _maxBody is the most of an answer that is read: a state is a few
// kilobytes.
const _maxBody = 4 << 20

// Error is a failed read. Its text starts with the word and a colon.
type Error struct {
	Word   string
	Detail string
}

func (e *Error) Error() string { return e.Word + ": " + e.Detail }

// WordOf returns the word a failed read starts with: the Word of an
// *Error, and otherwise the text before the error's first colon when it
// looks like a word. It returns "" for a nil error and for one with no
// word.
func WordOf(err error) string {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Word
	}
	word, _, found := strings.Cut(err.Error(), ":")
	if !found || word == "" || strings.ContainsAny(word, " \t\n") {
		return ""
	}
	return word
}

func failed(word, format string, args ...any) *Error {
	return &Error{Word: word, Detail: fmt.Sprintf(format, args...)}
}

// State is what one GET /api/state gave: the numbers WattPlane reads, and
// which of them evcc has.
type State struct {
	// At is when the answer arrived.
	At time.Time
	// Interval is how often evcc refreshes its numbers.
	Interval time.Duration
	// DeviceFailed is true when the state has a fatal list that is not
	// empty. Such a state has no solar and no battery.
	DeviceFailed bool
	// HasSolar is true when evcc has a solar meter, and PVW is then its
	// power in watts.
	HasSolar bool
	PVW      float64
	// HasBattery is true when evcc has a battery. BatteryW is then its
	// power in watts, positive when discharging, and SoCPct its charge.
	HasBattery bool
	BatteryW   float64
	SoCPct     float64
	// CapacityWh is the size of the batteries in watt-hours: the sizes
	// evcc lists for each of them, added up. Zero when evcc lists no
	// battery or gives no size for one of them. evcc's own total is not
	// read: with no size known it is the number of batteries.
	CapacityWh float64
}

// Check says what keeps the state from being a reading, the first that
// applies: a device evcc could not start, no solar meter, no battery, an
// interval longer than staleAfter, and the two powers at 0 or below. It
// returns nil for a state a running site can show. staleAfter at 0 or
// below skips the interval.
//
// The last rule has no threshold and no timer. A solar site has no grid,
// so it runs on the sun or on the battery: with no sun the battery must be
// discharging. Both powers at 0 or below is also what evcc 0.321.1 shows
// when the inverter stops answering.
func (s State) Check(staleAfter time.Duration) error {
	switch {
	case s.DeviceFailed:
		return failed(WordDeviceFailed, "evcc could not start one of its devices: its state has a fatal list")
	case !s.HasSolar:
		return failed(WordNoSolar, "evcc has no solar meter: its state has no pvPower")
	case !s.HasBattery:
		return failed(WordNoBattery, "evcc has no battery: its state's battery is null")
	case staleAfter > 0 && s.Interval > staleAfter:
		return failed(WordInterval, "evcc refreshes every %s, and a reading may be %s old at the most", s.Interval, staleAfter)
	case s.PVW <= 0 && s.BatteryW <= 0:
		return failed(WordStale, "solar power is %g W and battery power is %g W: a site that is running has one of them above 0", s.PVW, s.BatteryW)
	}
	return nil
}

// Reading is the state as a reading of the site, with what evcc gives and
// nothing else: the inverter's rating, the battery's reserve and the most
// it can give are typed by a person, and whoever holds the settings lays
// them over it. CapacityWh is zero when evcc gives no size.
//
// The load is the solar power plus the battery power, and never below 0:
// on a site with no grid that is what the site draws. evcc's homePower is
// not read.
func (s State) Reading() site.Reading {
	r := site.Reading{
		Name:       Name,
		Time:       s.At,
		PVW:        s.PVW,
		BatteryW:   s.BatteryW,
		SoCPct:     s.SoCPct,
		LoadW:      math.Max(s.PVW+s.BatteryW, 0),
		CapacityWh: s.CapacityWh,
	}
	switch {
	case s.BatteryW > 0:
		r.BatteryState = site.BatteryDischarging
	case s.BatteryW < 0:
		r.BatteryState = site.BatteryCharging
	default:
		r.BatteryState = site.BatteryHolding
	}
	return r
}

// Client reads one evcc.
type Client struct {
	// URL is where evcc answers, such as http://192.168.1.20:7070.
	URL string
	// Timeout is how long one read may take. Zero means DefaultTimeout.
	Timeout time.Duration
	// HTTP is the client the reads go through. Nil means one with no
	// proxy: evcc is on the site's own network.
	HTTP *http.Client
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// CheckURL says whether address can be the address of an evcc: an http or
// https address with a host.
func CheckURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q is not an address such as \"http://evcc.example:7070\"", address)
	}
	return nil
}

// _direct is the client of a Client with none of its own. It follows no
// proxy and no redirect.
var _direct = &http.Client{
	Transport: &http.Transport{Proxy: nil, MaxIdleConns: 2, IdleConnTimeout: time.Minute},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// the paths of evcc's state that are read. A pointer tells an absent
// path from a zero.
type wireState struct {
	Interval *float64          `json:"interval"`
	Fatal    []json.RawMessage `json:"fatal"`
	PVPower  *float64          `json:"pvPower"`
	Battery  *struct {
		Power   *float64 `json:"power"`
		Soc     *float64 `json:"soc"`
		Devices []struct {
			Capacity *float64 `json:"capacity"`
		} `json:"devices"`
	} `json:"battery"`
}

// Read asks evcc for its state once. It fails with WordNotSet when the
// client has no address and with WordUnreachable when evcc gives no state
// that can be read. Whether the state can be a reading is State.Check's.
func (c *Client) Read(ctx context.Context) (State, error) {
	if c == nil || strings.TrimSpace(c.URL) == "" {
		return State{}, failed(WordNotSet, "no address of an evcc is given")
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	address := strings.TrimRight(strings.TrimSpace(c.URL), "/") + "/api/state"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return State{}, failed(WordUnreachable, "GET %s: %v", address, err)
	}
	req.Header.Set("Accept", "application/json")
	client := c.HTTP
	if client == nil {
		client = _direct
	}
	resp, err := client.Do(req)
	if err != nil {
		return State{}, failed(WordUnreachable, "GET %s: %v", address, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return State{}, failed(WordUnreachable, "GET %s: status %d, want 200", address, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, _maxBody))
	if err != nil {
		return State{}, failed(WordUnreachable, "GET %s: %v", address, err)
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	state, err := parse(body)
	if err != nil {
		return State{}, failed(WordUnreachable, "GET %s: %v", address, err)
	}
	state.At = now()
	return state, nil
}

// parse reads the paths of one state.
func parse(body []byte) (State, error) {
	var w wireState
	if err := json.Unmarshal(body, &w); err != nil {
		return State{}, fmt.Errorf("the answer is not a state: %w", err)
	}
	var s State
	if len(w.Fatal) > 0 {
		// evcc could not start a device: the state has no site.
		if w.Interval != nil && !math.IsNaN(*w.Interval) && !math.IsInf(*w.Interval, 0) && *w.Interval > 0 && *w.Interval <= float64(math.MaxInt64/int64(time.Second)) {
			s.Interval = time.Duration(*w.Interval * float64(time.Second))
		}
		s.DeviceFailed = true
		return s, nil
	}
	if w.Interval == nil || math.IsNaN(*w.Interval) || math.IsInf(*w.Interval, 0) || *w.Interval <= 0 || *w.Interval > float64(math.MaxInt64/int64(time.Second)) {
		return State{}, errors.New("the state has no valid interval")
	}
	s.Interval = time.Duration(*w.Interval * float64(time.Second))
	if w.PVPower != nil {
		s.HasSolar, s.PVW = true, *w.PVPower
	}
	if b := w.Battery; b != nil {
		if b.Power == nil {
			return State{}, errors.New("the state's battery has no power")
		}
		if b.Soc == nil {
			return State{}, errors.New("the state's battery has no soc")
		}
		if math.IsNaN(*b.Soc) || math.IsInf(*b.Soc, 0) || *b.Soc < 0 || *b.Soc > 100 {
			return State{}, fmt.Errorf("the state's battery soc %g is not from 0 to 100", *b.Soc)
		}
		s.HasBattery, s.BatteryW, s.SoCPct = true, *b.Power, *b.Soc
		// The size is known only when evcc knows it of every battery.
		var kwh float64
		sized := len(b.Devices) > 0
		for _, d := range b.Devices {
			if d.Capacity == nil || *d.Capacity <= 0 {
				sized = false
				break
			}
			kwh += *d.Capacity
		}
		if sized {
			s.CapacityWh = kwh * 1000
		}
	}
	return s, nil
}
