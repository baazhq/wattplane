// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/simonvetter/modbus"
)

var _ modbus.RequestHandler = (*Sim)(nil)

const (
	// _maxBody is the largest body POST /replay and POST /hold take: room
	// for a day of rows 1 second apart.
	_maxBody = 4 << 20
	// _defaultSeriesPoints is what GET /traces/{name}/series answers with
	// when the request names no number: one point for every 5 minutes.
	_defaultSeriesPoints = 288
	_traceSuffix         = ".csv"
	// The bounds of what POST /hold plays.
	_maxHoldDays  = 31
	_minHoldSpeed = 10
)

// SimConfig says what a Sim serves.
type SimConfig struct {
	// Scenarios serves the scenarios while no replay runs.
	Scenarios *Server
	// RestScenario is the scenario served again when a replay is stopped.
	// Empty, or a scenario the data file does not have, leaves the one
	// that was served before the replay.
	RestScenario string
	// TraceDir is the directory of the trace files.
	TraceDir string
	// Site is the site a replay simulates, and Speed and Start what a
	// replay started over HTTP uses when the request names none. A nil
	// Site means the simulator was configured with no site: a replay then
	// cannot be started over HTTP.
	Site  *Site
	Speed float64
	Start time.Duration
	// Unit is the Modbus unit ID a replay answers.
	Unit uint8
	// Logf, if not nil, gets a line when a replay starts or stops.
	Logf func(format string, args ...any)
	// Now, if not nil, is the clock a grid replay with no trace takes its
	// date from. Nil means time.Now.
	Now func() time.Time
}

// Sim is the mock inverter: it serves the scenarios, or a replay while one
// runs, over one Modbus listener, and switches between the two while it
// runs.
type Sim struct {
	cfg SimConfig

	mu     sync.RWMutex
	replay *Replay
	// cancel stops the running replay's steps, and done is closed when
	// they have stopped.
	cancel context.CancelFunc
	done   chan struct{}
	// loadW is the load last set: a new replay starts with it.
	loadW float64

	mb *modbus.ModbusServer
}

// NewSim returns a simulator that serves cfg.Scenarios.
func NewSim(cfg SimConfig) (*Sim, error) {
	if cfg.Scenarios == nil {
		return nil, errors.New("simulator: no scenarios")
	}
	if cfg.Site != nil {
		if err := cfg.Site.Check(); err != nil {
			return nil, fmt.Errorf("simulator: %w", err)
		}
	}
	if cfg.Speed <= 0 {
		cfg.Speed = 1
	}
	return &Sim{cfg: cfg}, nil
}

// Start listens for Modbus TCP on addr (host:port, e.g. ":5020").
func (s *Sim) Start(addr string) error {
	mb, err := listen(addr, s)
	if err != nil {
		return err
	}
	s.mb = mb
	return nil
}

// Stop ends a running replay and stops the Modbus server.
func (s *Sim) Stop() error {
	s.endReplay()
	if s.mb == nil {
		return nil
	}
	return s.mb.Stop()
}

// SetLoad sets what the fleet draws, in watts: for the replay that runs,
// and for the next one from its first step.
func (s *Sim) SetLoad(watts float64) {
	s.mu.Lock()
	s.loadW = watts
	r := s.replay
	s.mu.Unlock()
	if r != nil {
		r.SetLoad(watts)
	}
}

// Replay returns the replay that runs, or nil.
func (s *Sim) Replay() *Replay {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.replay
}

// StartReplay starts a replay of cfg in place of the scenarios, or of the
// replay that runs. The new replay has made its first step when this
// returns, so there is no moment at which the simulator answers nothing.
func (s *Sim) StartReplay(cfg ReplayConfig) error {
	cfg.Unit = s.cfg.Unit
	r, err := NewReplay(cfg)
	if err != nil {
		return err
	}
	s.mu.RLock()
	load := s.loadW
	s.mu.RUnlock()
	r.SetLoad(load)
	r.Step()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.mu.Lock()
	oldCancel, oldDone := s.cancel, s.done
	s.replay, s.cancel, s.done = r, cancel, done
	// A load set while the replay was being made.
	r.SetLoad(s.loadW)
	s.mu.Unlock()
	if oldCancel != nil {
		oldCancel()
		<-oldDone
	}
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	if cfg.grid() {
		s.logf("replay started: a grid connection with a limit of %g W and an other load of up to %g W, serving a meter; trace %q, date %s, start %s, speed %g",
			cfg.Grid.ConnectionLimitW, cfg.Grid.OtherLoadPeakW, cfg.Trace.Name, cfg.Trace.Date, clockTime(int(cfg.Start.Seconds())), cfg.Speed)
		return nil
	}
	s.logf("replay started: trace %q, date %s, start %s, speed %g, day scales %v",
		cfg.Trace.Name, cfg.Trace.Date, clockTime(int(cfg.Start.Seconds())), cfg.Speed, cfg.DayScalePct)
	return nil
}

// StopReplay ends the replay that runs and serves the scenarios again. It
// reports whether a replay was running.
func (s *Sim) StopReplay() bool {
	if !s.endReplay() {
		return false
	}
	if s.cfg.RestScenario != "" {
		// A data file without that scenario keeps the one it served.
		_ = s.cfg.Scenarios.SetScenario(s.cfg.RestScenario)
	}
	s.logf("replay stopped: serving the scenario %q", s.cfg.Scenarios.Current().ID)
	return true
}

func (s *Sim) endReplay() bool {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	running := s.replay != nil
	s.replay, s.cancel, s.done = nil, nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return running
}

// now is the simulator's clock.
func (s *Sim) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now()
	}
	return time.Now()
}

func (s *Sim) logf(format string, args ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}

// HandleHoldingRegisters serves reads from the replay that runs, or from
// the scenario being served.
func (s *Sim) HandleHoldingRegisters(req *modbus.HoldingRegistersRequest) ([]uint16, error) {
	if r := s.Replay(); r != nil {
		return r.HandleHoldingRegisters(req)
	}
	return s.cfg.Scenarios.HandleHoldingRegisters(req)
}

// HandleCoils refuses: the mock serves holding registers only.
func (s *Sim) HandleCoils(*modbus.CoilsRequest) ([]bool, error) {
	return nil, modbus.ErrIllegalFunction
}

// HandleDiscreteInputs refuses: the mock serves holding registers only.
func (s *Sim) HandleDiscreteInputs(*modbus.DiscreteInputsRequest) ([]bool, error) {
	return nil, modbus.ErrIllegalFunction
}

// HandleInputRegisters refuses: the mock serves holding registers only.
func (s *Sim) HandleInputRegisters(*modbus.InputRegistersRequest) ([]uint16, error) {
	return nil, modbus.ErrIllegalFunction
}

// HTTPHandler is the simulator's HTTP endpoint. Beside the scenario routes
// of Server.HTTPHandler it has, with a replay running or not:
//
//	GET  /state                  the replay as it is now, or that none runs
//	GET  /traces                 every trace file, with its fields and facts
//	GET  /traces/{name}/series   a trace's day in equal parts (?points=288)
//	GET  /site                   the site the simulator was configured with
//	POST /replay                 starts a replay, or starts it again
//	POST /replay/stop            ends the replay; the scenarios are served again
//	POST /hold                   what one fixed limit gives, by the site model
func (s *Sim) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", s.cfg.Scenarios.HTTPHandler())
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, _ *http.Request) { s.writeState(w) })
	mux.HandleFunc("GET /traces", s.handleTraces)
	mux.HandleFunc("GET /traces/{name}/series", s.handleSeries)
	mux.HandleFunc("GET /site", func(w http.ResponseWriter, _ *http.Request) {
		if s.cfg.Site == nil {
			writeError(w, http.StatusNotFound, errNoSite)
			return
		}
		writeJSON(w, http.StatusOK, s.cfg.Site)
	})
	mux.HandleFunc("POST /replay", s.handleReplay)
	mux.HandleFunc("POST /replay/stop", func(w http.ResponseWriter, _ *http.Request) {
		s.StopReplay()
		s.writeState(w)
	})
	mux.HandleFunc("POST /hold", s.handleHold)
	return mux
}

var errNoSite = errors.New("the simulator was configured with no site: its config file has no replay block")

func writeError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// idleState is what GET /state returns while no replay runs.
type idleState struct {
	// Running is false: the scenarios are served.
	Running bool `json:"running"`
	// Scenario is the scenario being served.
	Scenario string `json:"scenario"`
}

func (s *Sim) writeState(w http.ResponseWriter) {
	r := s.Replay()
	if r == nil {
		writeJSON(w, http.StatusOK, idleState{Scenario: s.cfg.Scenarios.Current().ID})
		return
	}
	out, ok := r.stateJSON()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, errors.New("the replay has not made its first step"))
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// traceInfo is one trace of GET /traces.
type traceInfo struct {
	// Name is the file's name in the trace directory.
	Name string `json:"name"`
	// Error says why the file could not be read as a trace. The other
	// fields are then left out.
	Error string `json:"error,omitempty"`
	// Load is true for a recorded day of other load, which a grid replay
	// plays, and left out for a solar trace.
	Load bool `json:"load,omitempty"`
	// Fields is every "# key: value" line of the file.
	Fields map[string]string `json:"fields,omitempty"`
	// Facts is the facts of the trace's first day, and Days the facts of
	// each of its days in order: one for most traces, N + 1 for a
	// recording of a run of N days.
	Facts *traceFacts   `json:"facts,omitempty"`
	Days  []*traceFacts `json:"days,omitempty"`
}

// newTraceFacts writes a day's facts as GET /traces gives them.
func newTraceFacts(f DayFacts) *traceFacts {
	out := &traceFacts{FullOutputHours: f.FullOutputHours, HighestFraction: f.HighestFraction}
	if f.HasOutput {
		out.FirstOutput, out.LastOutput = clockTime(f.FirstOutput), clockTime(f.LastOutput)
		out.FirstOutputSeconds, out.LastOutputSeconds = &f.FirstOutput, &f.LastOutput
	}
	return out
}

// traceFacts is a day's facts as GET /traces gives them. The times are on
// the trace's clock.
type traceFacts struct {
	// FullOutputHours is the day's output as hours at full output.
	FullOutputHours float64 `json:"full_output_hours"`
	// FirstOutput and LastOutput are the first and the last time with
	// output, as HH:MM:SS, and in seconds since midnight. All four are
	// left out for a day with no output.
	FirstOutput        string `json:"first_output,omitempty"`
	LastOutput         string `json:"last_output,omitempty"`
	FirstOutputSeconds *int   `json:"first_output_seconds,omitempty"`
	LastOutputSeconds  *int   `json:"last_output_seconds,omitempty"`
	// HighestFraction is the day's highest fraction of the array's
	// rating.
	HighestFraction float64 `json:"highest_fraction"`
}

// clockTime writes seconds since midnight as HH:MM:SS. The end of the day
// is 24:00:00.
func clockTime(seconds int) string {
	return fmt.Sprintf("%02d:%02d:%02d", seconds/3600, seconds%3600/60, seconds%60)
}

func (s *Sim) handleTraces(w http.ResponseWriter, _ *http.Request) {
	entries, err := os.ReadDir(s.cfg.TraceDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("trace directory: %w", err))
		return
	}
	out := []traceInfo{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), _traceSuffix) {
			continue
		}
		info := traceInfo{Name: e.Name()}
		t, err := LoadTrace(filepath.Join(s.cfg.TraceDir, e.Name()))
		if err != nil {
			info.Error = err.Error()
		} else {
			info.Fields, info.Load = t.Fields, t.Load
			for n := 1; n <= t.Days(); n++ {
				info.Days = append(info.Days, newTraceFacts(t.FactsOf(n)))
			}
			info.Facts = info.Days[0]
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"traces": out})
}

// errNoTrace is the error of a trace name that is no file of the trace
// directory.
var errNoTrace = errors.New("no such trace")

// traceByName loads a trace of the trace directory by its file name.
func (s *Sim) traceByName(name string) (*Trace, error) {
	// A name, never a path: nothing outside the trace directory is read.
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") ||
		!strings.HasSuffix(name, _traceSuffix) {
		return nil, fmt.Errorf("%w: %q is not the name of a trace file", errNoTrace, name)
	}
	t, err := LoadTrace(filepath.Join(s.cfg.TraceDir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %q; GET /traces lists them", errNoTrace, name)
	}
	return t, err
}

func (s *Sim) handleSeries(w http.ResponseWriter, r *http.Request) {
	t, err := s.traceByName(r.PathValue("name"))
	if err != nil {
		code := http.StatusUnprocessableEntity
		if errors.Is(err, errNoTrace) {
			code = http.StatusNotFound
		}
		writeError(w, code, err)
		return
	}
	points := _defaultSeriesPoints
	if raw := r.URL.Query().Get("points"); raw != "" {
		if points, err = strconv.Atoi(raw); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("points %q: want a whole number", raw))
			return
		}
	}
	// A coarse trace has fewer rows than the default asks for.
	if r.URL.Query().Get("points") == "" && points > t.Rows() {
		points = t.Rows()
	}
	series, err := t.Series(points)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name": t.Name, "points": points, "seconds_per_point": float64(t.Days()*_secondsPerDay) / float64(points),
		"fractions": roundAll(series, 5),
	})
}

// roundAll rounds every value to a number of decimals, to keep an answer
// short.
func roundAll(values []float64, decimals int) []float64 {
	scale := math.Pow(10, float64(decimals))
	out := make([]float64, len(values))
	for i, v := range values {
		out[i] = math.Round(v*scale) / scale
	}
	return out
}

// siteSizes is the site sizes a request can put in place of the configured
// ones. A size left out keeps the configured one. Every other number of
// the site is the configured one, but for three that follow the inverter:
// a request that names an inverter size gets the battery's charge rate,
// its discharge rate and the inverter's own use multiplied by that size
// over the configured inverter size. A battery with the configured rates
// behind an inverter ten times the size could not give what the sun
// leaves uncovered, and the site would turn dark with a full battery.
type siteSizes struct {
	RatedACW *float64 `json:"rated_ac_w"`
	PVPeakW  *float64 `json:"pv_peak_w"`
	Battery  *struct {
		CapacityWh *float64 `json:"capacity_wh"`
		ReservePct *float64 `json:"reserve_pct"`
	} `json:"battery"`
	// The sizes of a site on a grid connection, for a grid replay. Neither
	// has a configured value: left out, there is no ceiling, and the other
	// load's peak is 0 W.
	ConnectionLimitW *float64 `json:"connection_limit_w"`
	OtherLoadPeakW   *float64 `json:"other_load_peak_w"`
}

// playRequest is what POST /replay and POST /hold share: what to play.
type playRequest struct {
	// Kind is the kind of site to play: "solar_battery", also when left
	// out, or "grid". A grid replay needs no trace: with none it plays a
	// day on which the other load is 0 W, on today's date and a UTC
	// clock.
	Kind string `json:"kind"`
	// Trace is the file name of a trace of the trace directory, and
	// TraceContent the content of a trace file. One of the two is given.
	Trace        string `json:"trace"`
	TraceContent string `json:"trace_content"`
	// TraceName is the name GET /state gives a trace sent as content.
	TraceName string `json:"trace_name"`
	// Speed is how many seconds of site time pass in one second. Left
	// out: the configured speed.
	Speed *float64 `json:"speed"`
	// Start is the time of day on the trace's clock to start at, as
	// HH:MM. Left out: the configured start.
	Start *string `json:"start"`
	// DayScalePct scales the trace day by day, in percent.
	DayScalePct []float64 `json:"day_scale_pct"`
	// Site holds the sizes to use in place of the configured ones.
	Site *siteSizes `json:"site"`
}

// config turns a request into what a replay plays.
func (s *Sim) config(p playRequest) (ReplayConfig, error) {
	grid := p.Kind == KindGrid
	switch {
	case p.Kind != "" && p.Kind != KindSolarBattery && !grid:
		return ReplayConfig{}, fmt.Errorf("kind %q: want %q or %q", p.Kind, KindSolarBattery, KindGrid)
	case s.cfg.Site == nil && !grid:
		// A grid replay simulates no inverter and needs no site.
		return ReplayConfig{}, errNoSite
	}
	cfg := ReplayConfig{Kind: p.Kind, Speed: s.cfg.Speed, Start: s.cfg.Start, Loop: true, DayScalePct: p.DayScalePct, Unit: s.cfg.Unit}
	if s.cfg.Site != nil {
		cfg.Site = *s.cfg.Site
	}
	var err error
	switch {
	case grid && p.Trace == "" && p.TraceContent == "":
		cfg.Trace, err = NoOtherLoad(s.now().UTC().Format("2006-01-02"))
	case p.Trace != "" && p.TraceContent != "":
		return ReplayConfig{}, errors.New("trace and trace_content: give one of the two")
	case p.Trace != "":
		cfg.Trace, err = s.traceByName(p.Trace)
	case p.TraceContent != "":
		cfg.Trace, err = ParseTrace(strings.NewReader(p.TraceContent), "trace_content")
		if err == nil {
			cfg.Trace.Name = p.TraceName
		}
	default:
		return ReplayConfig{}, errors.New("trace: the file name of a trace is required, or its content in trace_content")
	}
	if err != nil {
		return ReplayConfig{}, err
	}
	if p.Speed != nil {
		cfg.Speed = *p.Speed
	}
	if p.Start != nil {
		at, err := time.Parse("15:04", *p.Start)
		if err != nil {
			return ReplayConfig{}, fmt.Errorf("start %q: want a time of day such as \"14:00\"", *p.Start)
		}
		cfg.Start = time.Duration(at.Hour())*time.Hour + time.Duration(at.Minute())*time.Minute
	}
	if sz := p.Site; sz != nil {
		set := func(dst, src *float64) {
			if src != nil {
				*dst = *src
			}
		}
		if grid {
			set(&cfg.Grid.ConnectionLimitW, sz.ConnectionLimitW)
			set(&cfg.Grid.OtherLoadPeakW, sz.OtherLoadPeakW)
		}
		if sz.RatedACW != nil && cfg.Site.RatedACW > 0 {
			// The rates and the own use follow the inverter. A request
			// for the configured size multiplies by one.
			times := *sz.RatedACW / cfg.Site.RatedACW
			cfg.Site.Battery.MaxChargeW *= times
			cfg.Site.Battery.MaxDischargeW *= times
			cfg.Site.OwnUseW *= times
		}
		set(&cfg.Site.RatedACW, sz.RatedACW)
		set(&cfg.Site.PVPeakW, sz.PVPeakW)
		if sz.Battery != nil {
			set(&cfg.Site.Battery.CapacityWh, sz.Battery.CapacityWh)
			set(&cfg.Site.Battery.ReservePct, sz.Battery.ReservePct)
		}
	}
	// NewReplay checks the rest; here so that a bad request starts and
	// stops nothing.
	if _, err := NewReplay(cfg); err != nil {
		return ReplayConfig{}, err
	}
	return cfg, nil
}

// readBody decodes a request's JSON body into v. A key v does not have is
// an error.
func readBody(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, _maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("body: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("body: want one JSON object")
	}
	return nil
}

// requestError writes the answer to a request that could not be played.
func requestError(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	switch {
	case errors.Is(err, errNoTrace):
		code = http.StatusNotFound
	case errors.Is(err, errNoSite):
		code = http.StatusConflict
	}
	writeError(w, code, err)
}

func (s *Sim) handleReplay(w http.ResponseWriter, r *http.Request) {
	var req playRequest
	if err := readBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	cfg, err := s.config(req)
	if err != nil {
		requestError(w, err)
		return
	}
	if err := s.StartReplay(cfg); err != nil {
		requestError(w, err)
		return
	}
	s.writeState(w)
}

// holdRequest is the body of POST /hold.
type holdRequest struct {
	playRequest
	// Days is how many times 24 site hours to play. Left out: 1.
	Days *int `json:"days"`
	// GPUs is the number of GPUs, BaseW what the servers draw without
	// them, all together, and MinW and MaxW a GPU's range of limits.
	GPUs  int     `json:"gpus"`
	BaseW float64 `json:"base_w"`
	MinW  float64 `json:"min_w"`
	MaxW  float64 `json:"max_w"`
	// MarginPct is the points of charge above the reserve the best fixed
	// limit keeps the battery at or above.
	MarginPct float64 `json:"margin_pct"`
	// LimitW is the limit to hold every GPU at. Left out: the best fixed
	// limit is found first, 1 W apart from MaxW down to MinW.
	LimitW *float64 `json:"limit_w"`
}

// holdAnswer is what POST /hold answers.
type holdAnswer struct {
	// Found is false when no limit was given and none of the range keeps
	// the site up. Reason then says so, and the numbers are left out.
	Found  bool   `json:"found"`
	Reason string `json:"reason,omitempty"`
	// LimitW is the limit held: the one given, or the best fixed limit.
	LimitW *float64 `json:"limit_w,omitempty"`
	// Best is true when LimitW is the best fixed limit that was found.
	Best bool `json:"best"`
	// Hours is the site time played.
	Hours           int      `json:"hours,omitempty"`
	DarkHours       *float64 `json:"dark_hours,omitempty"`
	GPUEnergyWh     *float64 `json:"gpu_energy_wh,omitempty"`
	LowestChargePct *float64 `json:"lowest_charge_pct,omitempty"`
}

func (s *Sim) handleHold(w http.ResponseWriter, r *http.Request) {
	var req holdRequest
	if err := readBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Kind == KindGrid {
		writeError(w, http.StatusBadRequest, errors.New("hold: a fixed limit is played on a solar and battery site only: there is no fixed-limit comparison for a site on a grid connection"))
		return
	}
	cfg, err := s.config(req.playRequest)
	if err != nil {
		requestError(w, err)
		return
	}
	days := 1
	if req.Days != nil {
		days = *req.Days
	}
	// A limit is played in the replay's own steps. Below this speed a day
	// is more steps than an answer is worth waiting for.
	if days > _maxHoldDays || cfg.Speed < _minHoldSpeed {
		writeError(w, http.StatusBadRequest, fmt.Errorf("hold: days must be at most %d and speed at least %d", _maxHoldDays, _minHoldSpeed))
		return
	}
	var res HoldResult
	if req.LimitW != nil {
		res, err = Hold(cfg, req.GPUs, req.BaseW, *req.LimitW, days)
	} else {
		res, err = BestHoldResult(cfg, Fleet{GPUs: req.GPUs, BaseW: req.BaseW, MinW: req.MinW, MaxW: req.MaxW}, req.MarginPct, days)
	}
	switch {
	case errors.Is(err, ErrNoHold):
		writeJSON(w, http.StatusOK, holdAnswer{Reason: err.Error(), Best: true})
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err)
		return
	}
	darkHours := res.DarkSeconds / 3600
	writeJSON(w, http.StatusOK, holdAnswer{
		Found: true, LimitW: &res.LimitW, Best: req.LimitW == nil, Hours: res.Hours,
		DarkHours: &darkHours, GPUEnergyWh: &res.GPUEnergyWh, LowestChargePct: &res.LowestChargePct,
	})
}
