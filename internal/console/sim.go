// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// _simBody is the most the console reads of one answer of the simulator:
// a day of 1-second rows is under it.
const _simBody = 4 << 20

// simSite is the simulator's site, as its GET /site gives it. The console
// reads the sizes the pages show.
type simSite struct {
	RatedACW float64 `json:"rated_ac_w"`
	PVPeakW  float64 `json:"pv_peak_w"`
	Battery  struct {
		CapacityWh       float64 `json:"capacity_wh"`
		ReservePct       float64 `json:"reserve_pct"`
		StartSoCPct      float64 `json:"start_soc_pct"`
		RestartMarginPct float64 `json:"restart_margin_pct"`
	} `json:"battery"`
}

// simTrace is one trace of the simulator's GET /traces.
type simTrace struct {
	Name   string            `json:"name"`
	Error  string            `json:"error"`
	Fields map[string]string `json:"fields"`
	// Load is true for a recorded day of other load, which only a site
	// on a shared connection replays.
	Load  bool      `json:"load"`
	Facts *simFacts `json:"facts"`
	// Days is the facts of each day of the trace, in order.
	Days []simFacts `json:"days"`
}

// simFacts is a day's facts as GET /traces gives them.
type simFacts struct {
	FullOutputHours    float64 `json:"full_output_hours"`
	FirstOutputSeconds *int    `json:"first_output_seconds"`
	LastOutputSeconds  *int    `json:"last_output_seconds"`
	HighestFraction    float64 `json:"highest_fraction"`
}

// simState is the simulator's GET /state.
type simState struct {
	Running      bool      `json:"running"`
	SiteTime     time.Time `json:"site_time"`
	HoursDone    float64   `json:"hours_done"`
	PVAvailableW float64   `json:"pv_available_w"`
	ChargePct    float64   `json:"charge_pct"`
	Dark         bool      `json:"dark"`
	Speed        float64   `json:"speed"`
	Day          int       `json:"day"`
	Trace        struct {
		Name string `json:"name"`
	} `json:"trace"`
	// Kind is "solar_battery" or "grid". The three below are of a grid
	// replay: ConnectionLimitW and LeftForComputeW are nil when the
	// replay was given no connection limit.
	Kind             string   `json:"kind"`
	ConnectionLimitW *float64 `json:"connection_limit_w"`
	OtherLoadW       *float64 `json:"other_load_w"`
	LeftForComputeW  *float64 `json:"left_for_compute_w"`
}

// simPlay names the day POST /replay and POST /hold play: a file of the
// simulator's, or for a saved day its content and the name GET /state
// gives it.
type simPlay struct {
	Trace        string `json:"trace,omitempty"`
	TraceContent string `json:"trace_content,omitempty"`
	TraceName    string `json:"trace_name,omitempty"`
}

// name is the name GET /state gives the day.
func (p simPlay) name() string {
	if p.TraceContent != "" {
		return p.TraceName
	}
	return p.Trace
}

// simReplay is the body of the simulator's POST /replay.
type simReplay struct {
	simPlay
	// Kind is the kind of site to play. Left out: solar and battery.
	Kind        string    `json:"kind,omitempty"`
	Speed       float64   `json:"speed"`
	Start       string    `json:"start"`
	DayScalePct []float64 `json:"day_scale_pct,omitempty"`
	// Site is the sizes of the site: the first three of a solar site,
	// the last two of a site on a grid connection. A connection limit
	// left out plays a connection with none.
	Site struct {
		RatedACW         float64     `json:"rated_ac_w,omitempty"`
		PVPeakW          float64     `json:"pv_peak_w,omitempty"`
		Battery          *simBattery `json:"battery,omitempty"`
		ConnectionLimitW *float64    `json:"connection_limit_w,omitempty"`
		OtherLoadPeakW   *float64    `json:"other_load_peak_w,omitempty"`
	} `json:"site"`
}

// simBattery is the battery's sizes as POST /replay takes them.
type simBattery struct {
	CapacityWh float64 `json:"capacity_wh"`
	ReservePct float64 `json:"reserve_pct"`
}

// sim calls the simulator's HTTP routes.
type sim struct {
	base    string
	client  *http.Client
	timeout time.Duration
}

// call makes one request and decodes a JSON answer into out, if out is
// not nil. An answer that is not 200 is an error that carries the
// simulator's own words.
func (s sim) call(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, _simBody))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var problem struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &problem) == nil && problem.Error != "" {
			return fmt.Errorf("simulator: %s %s: %s", method, path, problem.Error)
		}
		return fmt.Errorf("simulator: %s %s: %s", method, path, resp.Status)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("simulator: %s %s: %w", method, path, err)
	}
	return nil
}

func (s sim) site(ctx context.Context) (simSite, error) {
	var out simSite
	err := s.call(ctx, http.MethodGet, "/site", nil, &out)
	return out, err
}

func (s sim) traces(ctx context.Context) ([]simTrace, error) {
	var out struct {
		Traces []simTrace `json:"traces"`
	}
	err := s.call(ctx, http.MethodGet, "/traces", nil, &out)
	return out.Traces, err
}

// series returns a trace's day in points equal parts.
func (s sim) series(ctx context.Context, name string, points int) ([]float64, error) {
	var out struct {
		Fractions []float64 `json:"fractions"`
	}
	path := fmt.Sprintf("/traces/%s/series?points=%d", url.PathEscape(name), points)
	if err := s.call(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	if len(out.Fractions) != points {
		return nil, fmt.Errorf("simulator: GET %s: %d parts, want %d", path, len(out.Fractions), points)
	}
	return out.Fractions, nil
}

func (s sim) state(ctx context.Context) (simState, error) {
	var out simState
	err := s.call(ctx, http.MethodGet, "/state", nil, &out)
	return out, err
}

func (s sim) start(ctx context.Context, r simReplay) error {
	return s.call(ctx, http.MethodPost, "/replay", r, nil)
}

func (s sim) stop(ctx context.Context) error {
	return s.call(ctx, http.MethodPost, "/replay/stop", nil, nil)
}

// simHold is the body of the simulator's POST /hold: the days of a run on
// a fleet of GPUs that are all alike, with one limit on every GPU.
type simHold struct {
	simReplay
	Days      int     `json:"days"`
	GPUs      int     `json:"gpus"`
	BaseW     float64 `json:"base_w"`
	MinW      float64 `json:"min_w"`
	MaxW      float64 `json:"max_w"`
	MarginPct float64 `json:"margin_pct"`
	// LimitW is the limit to hold. Nil asks for the best fixed limit.
	LimitW *float64 `json:"limit_w,omitempty"`
}

// simHoldAnswer is what POST /hold answers.
type simHoldAnswer struct {
	Found           bool     `json:"found"`
	Reason          string   `json:"reason"`
	LimitW          *float64 `json:"limit_w"`
	Hours           int      `json:"hours"`
	DarkHours       *float64 `json:"dark_hours"`
	GPUEnergyWh     *float64 `json:"gpu_energy_wh"`
	LowestChargePct *float64 `json:"lowest_charge_pct"`
}

// hold asks what one fixed limit gives, by the simulator's model.
func (s sim) hold(ctx context.Context, h simHold) (simHoldAnswer, error) {
	var out simHoldAnswer
	err := s.call(ctx, http.MethodPost, "/hold", h, &out)
	return out, err
}

var errNoTrace = errors.New("the simulator has no such day")
