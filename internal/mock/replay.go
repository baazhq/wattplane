// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/simonvetter/modbus"

	"github.com/baazhq/wattplane/internal/driver/sunspec"
)

var _ modbus.RequestHandler = (*Replay)(nil)

const (
	// _replayTick is how much real time one step of a replay covers.
	_replayTick = 250 * time.Millisecond
	// _registersStart is the wire address of the "SunS" marker.
	_registersStart = 40000
	// _pctSF is the scale factor of the charge and the reserve: hundredths
	// of a percent.
	_pctSF = -2
)

// _tmsEpoch is the moment SunSpec counts timestamps from.
var _tmsEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// The SunSpec ChaSt values the replay reports.
const (
	_chaStEmpty       = 2
	_chaStDischarging = 3
	_chaStCharging    = 4
	_chaStFull        = 5
	_chaStHolding     = 6
)

// The kinds of site a replay simulates. The empty kind is KindSolarBattery.
const (
	KindSolarBattery = "solar_battery"
	KindGrid         = "grid"
)

// Grid is the fixed numbers of a site on a grid connection.
type Grid struct {
	// ConnectionLimitW is the connection's ceiling: the most compute and
	// the other load may draw together. The simulator enforces nothing
	// with it: it says what is left for compute and whether the site is
	// over. Zero means none was given.
	ConnectionLimitW float64 `json:"connection_limit_w"`
	// OtherLoadPeakW is the most the other load draws: its draw at a
	// load_fraction of 1.
	OtherLoadPeakW float64 `json:"other_load_peak_w"`
}

// check reports whether the grid site's numbers make sense.
func (g Grid) check() error {
	switch {
	case math.IsNaN(g.ConnectionLimitW) || math.IsInf(g.ConnectionLimitW, 0) || g.ConnectionLimitW < 0:
		return errors.New("site.connection_limit_w: must not be negative")
	case math.IsNaN(g.OtherLoadPeakW) || math.IsInf(g.OtherLoadPeakW, 0) || g.OtherLoadPeakW < 0:
		return errors.New("site.other_load_peak_w: must not be negative")
	}
	return nil
}

// ReplayConfig says what a Replay plays.
type ReplayConfig struct {
	// Kind is the kind of site: KindSolarBattery, also when empty, or
	// KindGrid. A solar and battery replay plays a solar trace on Site. A
	// grid replay plays a day of other load on Grid, and serves a meter
	// in place of the inverter.
	Kind  string
	Trace *Trace
	// Speed is how many seconds of site time pass in one second of real
	// time.
	Speed float64
	// Start is the time of day, on the trace's clock, the replay starts at.
	Start time.Duration
	// Loop starts the trace again when its rows end; the site time keeps
	// counting up. Without it the replay stops at the end of the trace.
	Loop bool
	// DayScalePct scales the trace's fractions day by day, in percent from
	// 0 to 100. Day 1 is the day, on the trace's clock, in which the
	// replay starts; the n-th number scales day n, and days past the end
	// of the list use the last number. Empty plays every day as recorded.
	// A trace of several days plays each day's own rows and cannot be
	// scaled.
	DayScalePct []float64
	Site        Site
	// Grid is the site of a grid replay. Site is not used by one.
	Grid Grid
	// Unit is the Modbus unit ID answered.
	Unit uint8
}

// grid reports whether the replay is of a site on a grid connection.
func (c ReplayConfig) grid() bool { return c.Kind == KindGrid }

// Replay plays a solar trace forward as a mock hybrid inverter, each day
// from that day's own rows:
// a battery that fills and drains, and a load that the caller keeps up to
// date with SetLoad. Its SunSpec registers are built from the state of the
// moment on every read.
//
// A grid replay plays a day of other load forward as a mock meter on a
// grid connection instead: the meter's power is the other load, and the
// load the caller sets is compute, which the meter does not see.
//
// A replay answers nothing before its first step. Its start state has the
// battery's charge but no powers yet: it would report no sun and no output,
// and a controller reading that would cut its limits for a moment that
// never was.
type Replay struct {
	cfg ReplayConfig
	// The scale factors, fixed for the run.
	dcwSF, wSF, ratedSF, capacitySF, chargeSF, dischargeSF int
	// meterSF is the scale factor of the meter's power in a grid replay.
	meterSF int

	mu    sync.RWMutex
	state DayState
	loadW float64
	// stepped is true from the first step on.
	stepped bool

	mb *modbus.ModbusServer
}

// NewReplay checks cfg and returns a replay at its start.
func NewReplay(cfg ReplayConfig) (*Replay, error) {
	switch {
	case cfg.Trace == nil:
		return nil, errors.New("replay: no trace")
	case math.IsNaN(cfg.Speed) || math.IsInf(cfg.Speed, 0) || cfg.Speed <= 0:
		return nil, errors.New("replay: speed: must be above zero")
	case cfg.Start < 0 || cfg.Start >= 24*time.Hour:
		return nil, errors.New("replay: start: must be a time of day")
	}
	switch {
	case cfg.Kind != "" && cfg.Kind != KindSolarBattery && cfg.Kind != KindGrid:
		return nil, fmt.Errorf("replay: kind %q: want %q or %q", cfg.Kind, KindSolarBattery, KindGrid)
	case cfg.grid() && !cfg.Trace.Load:
		return nil, errors.New("replay: a grid replay plays a day of other load, and this trace is a day of sun")
	case !cfg.grid() && cfg.Trace.Load:
		return nil, errors.New("replay: a solar and battery replay plays a day of sun, and this trace is a day of other load")
	}
	if cfg.grid() {
		return newGridReplay(cfg)
	}
	if cfg.Trace.Days() > 1 && len(cfg.DayScalePct) > 0 {
		return nil, errors.New("replay: day_scale_pct: a recording of several days cannot also be scaled")
	}
	for i, pct := range cfg.DayScalePct {
		if !(pct >= 0 && pct <= 100) {
			return nil, fmt.Errorf("replay: day_scale_pct: number %d is %v, must be from 0 to 100", i+1, pct)
		}
	}
	if err := cfg.Site.Check(); err != nil {
		return nil, fmt.Errorf("replay: %w", err)
	}
	if cfg.Trace.Midnight().Before(_tmsEpoch) {
		return nil, fmt.Errorf("replay: the trace's day %s is before 2000-01-01 UTC, where SunSpec timestamps start", cfg.Trace.Date)
	}

	r := &Replay{cfg: cfg, state: cfg.Site.start(cfg.Start.Seconds())}
	b := cfg.Site.Battery
	var err error
	fit := func(dst *int, pointType string, largest float64) {
		if err == nil {
			*dst, err = sunspec.FitSF(pointType, largest)
		}
	}
	// The PV is split over two inputs; the battery has one for each way.
	fit(&r.dcwSF, "uint16", math.Max(cfg.Site.PVPeakW/2, math.Max(b.MaxChargeW, b.MaxDischargeW)))
	// The most the site can serve is all of the sun and the battery.
	fit(&r.wSF, "int16", math.Max(cfg.Site.RatedACW, cfg.Site.PVPeakW+b.MaxDischargeW))
	fit(&r.ratedSF, "uint16", cfg.Site.RatedACW)
	fit(&r.capacitySF, "uint16", b.CapacityWh)
	fit(&r.chargeSF, "uint16", b.MaxChargeW)
	fit(&r.dischargeSF, "uint16", b.MaxDischargeW)
	if err != nil {
		return nil, fmt.Errorf("replay: site: %w", err)
	}
	if _, err := r.registers(r.state); err != nil {
		return nil, fmt.Errorf("replay: %w", err)
	}
	return r, nil
}

// newGridReplay checks the rest of a grid replay's cfg and returns the
// replay at its start.
func newGridReplay(cfg ReplayConfig) (*Replay, error) {
	if len(cfg.DayScalePct) > 0 {
		return nil, errors.New("replay: day_scale_pct: a day of other load is not scaled by day")
	}
	if err := cfg.Grid.check(); err != nil {
		return nil, fmt.Errorf("replay: %w", err)
	}
	if cfg.Trace.Midnight().Before(_tmsEpoch) {
		return nil, fmt.Errorf("replay: the trace's day %s is before 2000-01-01 UTC, where SunSpec timestamps start", cfg.Trace.Date)
	}
	r := &Replay{cfg: cfg, state: DayState{SiteSeconds: cfg.Start.Seconds()}}
	var err error
	if r.meterSF, err = sunspec.FitSF("int16", math.Max(cfg.Grid.OtherLoadPeakW, 1)); err != nil {
		return nil, fmt.Errorf("replay: site: %w", err)
	}
	if _, err := r.registers(r.state); err != nil {
		return nil, fmt.Errorf("replay: %w", err)
	}
	return r, nil
}

// Start listens for Modbus TCP on addr (host:port, e.g. ":5020").
func (r *Replay) Start(addr string) error {
	mb, err := listen(addr, r)
	if err != nil {
		return err
	}
	r.mb = mb
	return nil
}

// Stop stops the Modbus server.
func (r *Replay) Stop() error {
	if r.mb == nil {
		return nil
	}
	return r.mb.Stop()
}

// SetLoad sets what the fleet draws, in watts, from the next step on.
func (r *Replay) SetLoad(watts float64) {
	if math.IsNaN(watts) || watts < 0 {
		watts = 0
	}
	r.mu.Lock()
	r.loadW = watts
	r.mu.Unlock()
}

// State returns the site as it is now.
func (r *Replay) State() DayState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.state
}

// answering returns the site as it is now, and whether the replay has made
// its first step and so has a state to answer with.
func (r *Replay) answering() (DayState, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.state, r.stepped
}

// Run steps the replay every 250 ms of real time until ctx is done. Each
// step covers 250 ms x Speed of site time. Steps a busy machine was late
// for are made up, so the site time keeps its pace.
func (r *Replay) Run(ctx context.Context) {
	t := time.NewTicker(_replayTick)
	defer t.Stop()
	start := time.Now()
	done := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for due := int(time.Since(start) / _replayTick); done < due; done++ {
				r.Step()
			}
		}
	}
}

// Step moves the replay forward by one step.
func (r *Replay) Step() {
	r.mu.Lock()
	defer r.mu.Unlock()

	seconds := _replayTick.Seconds() * r.cfg.Speed
	from := r.state.SiteSeconds
	if !r.cfg.Loop {
		// The replay ends with the trace's last day.
		seconds = math.Min(seconds, float64(r.cfg.Trace.Days()*_secondsPerDay)-from)
		if seconds <= 0 {
			return
		}
	}
	if r.cfg.grid() {
		// The meter measures the other load. Compute is what the caller
		// set, and the connection serves it whatever the ceiling is: the
		// simulator switches nothing off.
		r.state = DayState{
			SiteSeconds: from + seconds,
			OtherLoadW:  r.cfg.Trace.MeanFraction(from, from+seconds) * r.cfg.Grid.OtherLoadPeakW,
			LoadW:       r.loadW,
			OutputW:     r.loadW,
		}
		r.stepped = true
		return
	}
	// A step that crosses midnight takes the scale of the day it starts in.
	sunW := r.cfg.Trace.MeanFraction(from, from+seconds) * r.cfg.Site.PVPeakW * (r.cfg.DayScale(r.cfg.Day(from)) / 100)
	r.state = r.cfg.Site.step(r.state, seconds, sunW, r.loadW)
	r.stepped = true
}

// Day is the day of the run that siteSeconds, counted from midnight of the
// trace's day, falls in. Day 1 is the day in which the replay starts.
func (c ReplayConfig) Day(siteSeconds float64) int {
	return int(math.Floor(siteSeconds/_secondsPerDay)) + 1
}

// DayScale is what the trace's fractions are scaled by on a day of the run,
// in percent.
func (c ReplayConfig) DayScale(day int) float64 {
	if len(c.DayScalePct) == 0 {
		return 100
	}
	return c.DayScalePct[min(max(day, 1), len(c.DayScalePct))-1]
}

// SiteTime is the time at the site, on the trace's clock.
func (r *Replay) SiteTime(st DayState) time.Time {
	return r.cfg.Trace.Midnight().Add(time.Duration(st.SiteSeconds * float64(time.Second)))
}

// HandleHoldingRegisters serves reads (function code 3) from registers
// built from the state of the moment. Writes are refused. Before the first
// step the device is busy.
func (r *Replay) HandleHoldingRegisters(req *modbus.HoldingRegistersRequest) ([]uint16, error) {
	st, ok := r.answering()
	if !ok {
		return nil, modbus.ErrServerDeviceBusy
	}
	words, err := r.registers(st)
	if err != nil {
		return nil, modbus.ErrServerDeviceFailure
	}
	return readRegisters(req, r.cfg.Unit, _registersStart, words)
}

// HandleCoils refuses: the mock serves holding registers only.
func (r *Replay) HandleCoils(*modbus.CoilsRequest) ([]bool, error) {
	return nil, modbus.ErrIllegalFunction
}

// HandleDiscreteInputs refuses: the mock serves holding registers only.
func (r *Replay) HandleDiscreteInputs(*modbus.DiscreteInputsRequest) ([]bool, error) {
	return nil, modbus.ErrIllegalFunction
}

// HandleInputRegisters refuses: the mock serves holding registers only.
func (r *Replay) HandleInputRegisters(*modbus.InputRegistersRequest) ([]uint16, error) {
	return nil, modbus.ErrIllegalFunction
}

// registers builds the whole register map for one state: the "SunS"
// marker, models 1, 103, 120, 124 and 160, and the end block. It is laid
// out as the hybrid inverters the site driver reads lay theirs out: model
// 160 inputs 1 and 2 are the PV, 3 is the battery charging and 4 the
// battery discharging.
//
// A grid replay's map is the marker, models 1, 203 and 160, and the end
// block: the meter, whose total power is the other load, and one input of
// model 160 that carries nothing but the site's clock, where the site
// driver reads it on an inverter too. A meter model holds no clock.
func (r *Replay) registers(st DayState) ([]uint16, error) {
	if r.cfg.grid() {
		tms := math.Floor(r.SiteTime(st).Sub(_tmsEpoch).Seconds())
		return encodeModels([]modelValues{
			{1, sunspec.Values{Points: map[string]any{
				"Mn": "wattplane", "Md": "sim-meter", "Vr": "0.1.0", "SN": "SIM0001", "DA": int(r.cfg.Unit),
			}}},
			{203, sunspec.Values{Points: map[string]any{
				"W": st.OtherLoadW, "W_SF": r.meterSF,
			}}},
			{160, sunspec.Values{
				Points: map[string]any{"DCW_SF": 0, "N": 1},
				Groups: map[string][]sunspec.Values{"module": {
					{Points: map[string]any{"ID": 1, "IDStr": "Clock", "Tms": tms}},
				}},
			}},
		})
	}
	site, b := r.cfg.Site, r.cfg.Site.Battery
	charge, discharge := math.Max(-st.BatteryW, 0), math.Max(st.BatteryW, 0)
	tms := math.Floor(r.SiteTime(st).Sub(_tmsEpoch).Seconds())
	input := func(id int, name string, watts float64) sunspec.Values {
		return sunspec.Values{Points: map[string]any{"ID": id, "IDStr": name, "DCW": watts, "Tms": tms}}
	}

	return encodeModels([]modelValues{
		{1, sunspec.Values{Points: map[string]any{
			"Mn": "wattplane", "Md": "sim-replay", "Vr": "0.1.0", "SN": "SIM0001", "DA": int(r.cfg.Unit),
		}}},
		{103, sunspec.Values{Points: map[string]any{
			"W": st.OutputW, "W_SF": r.wSF,
		}}},
		{120, sunspec.Values{Points: map[string]any{
			"WRtg": site.RatedACW, "WRtg_SF": r.ratedSF,
			"WHRtg": b.CapacityWh, "WHRtg_SF": r.capacitySF,
			"MaxChaRte": b.MaxChargeW, "MaxChaRte_SF": r.chargeSF,
			"MaxDisChaRte": b.MaxDischargeW, "MaxDisChaRte_SF": r.dischargeSF,
		}}},
		{124, sunspec.Values{Points: map[string]any{
			"MinRsvPct": b.ReservePct, "MinRsvPct_SF": _pctSF,
			"ChaState": site.SoCPct(st), "ChaState_SF": _pctSF,
			"ChaSt": r.chaSt(st),
		}}},
		{160, sunspec.Values{
			Points: map[string]any{"DCW_SF": r.dcwSF, "N": 4},
			Groups: map[string][]sunspec.Values{"module": {
				input(1, "PV 1", st.PVReportedW/2),
				input(2, "PV 2", st.PVReportedW/2),
				input(3, "Bat charge", charge),
				input(4, "Bat discharge", discharge),
			}},
		}},
	})
}

// modelValues is one model of a register map and what it holds.
type modelValues struct {
	id     int
	values sunspec.Values
}

// encodeModels builds a register map: the "SunS" marker, the models in
// order, and the end block.
func encodeModels(models []modelValues) ([]uint16, error) {
	words := []uint16{0x5375, 0x6E53} // "SunS"
	for _, m := range models {
		def, ok := sunspec.Def(m.id)
		if !ok {
			return nil, fmt.Errorf("no definition of SunSpec model %d", m.id)
		}
		w, err := sunspec.Encode(def, m.values)
		if err != nil {
			return nil, err
		}
		words = append(words, w...)
	}
	return append(words, 0xFFFF, 0), nil
}

// chaSt says what the battery is doing, as SunSpec's ChaSt. A dark site
// reports its battery empty, whatever the sun is putting back into it.
func (r *Replay) chaSt(st DayState) int {
	switch {
	case st.Dark:
		return _chaStEmpty
	case st.BatteryW > 0:
		return _chaStDischarging
	case st.BatteryW < 0:
		return _chaStCharging
	case st.EnergyWh >= r.cfg.Site.Battery.CapacityWh:
		return _chaStFull
	default:
		return _chaStHolding
	}
}

// replayState is what GET /state returns while a replay runs.
type replayState struct {
	// Running is true: a replay is running.
	Running bool `json:"running"`
	// SiteTime is the time at the site, on the trace's clock.
	SiteTime time.Time `json:"site_time"`
	// HoursDone is the site time since the replay's start, in hours.
	HoursDone float64 `json:"hours_done"`
	// PVAvailableW is what the sun could give; PVReportedW is what the
	// array produced.
	PVAvailableW float64 `json:"pv_available_w"`
	PVReportedW  float64 `json:"pv_reported_w"`
	// ChargePct is the battery's charge.
	ChargePct float64 `json:"charge_pct"`
	// BatteryW is positive when discharging and negative when charging.
	BatteryW float64 `json:"battery_w"`
	LoadW    float64 `json:"load_w"`
	Dark     bool    `json:"dark"`
	Speed    float64 `json:"speed"`
	// Day is the day of the run, from 1, and DayScalePct what the trace
	// is scaled by on it.
	Day         int     `json:"day"`
	DayScalePct float64 `json:"day_scale_pct"`
	// Kind is the kind of site the replay simulates: "solar_battery" or
	// "grid".
	Kind string `json:"kind"`
	// The four below are of a grid replay only. ConnectionLimitW is the
	// connection's ceiling, left out when the replay was given none.
	// OtherLoadW is what the meter measures. LeftForComputeW is the
	// ceiling less the other load, never below zero, and OverLimit is
	// true while the other load and compute (load_w) together draw more
	// than the ceiling; both are left out with no ceiling.
	ConnectionLimitW *float64 `json:"connection_limit_w,omitempty"`
	OtherLoadW       *float64 `json:"other_load_w,omitempty"`
	LeftForComputeW  *float64 `json:"left_for_compute_w,omitempty"`
	OverLimit        *bool    `json:"over_limit,omitempty"`
	Trace            struct {
		// Name is the trace's file name. Empty for a trace that came in
		// the body of POST /replay, and for the day with nothing else on
		// the connection that a grid replay plays when it is given none.
		Name        string  `json:"name"`
		Source      string  `json:"source"`
		Date        string  `json:"date"`
		Clock       string  `json:"clock"`
		StepSeconds int     `json:"step_seconds"`
		PeakMW      float64 `json:"peak_mw"`
		// Use and PeakW are of a recorded day of other load only: what
		// the load is, and the peak of its source in watts. The replay
		// scales the day to the site's other load peak, not to PeakW.
		Use   string  `json:"use,omitempty"`
		PeakW float64 `json:"peak_w,omitempty"`
	} `json:"trace"`
}

// stateJSON is the replay's answer to GET /state, and whether it has made
// its first step and so has one.
func (r *Replay) stateJSON() (replayState, bool) {
	st, ok := r.answering()
	if !ok {
		return replayState{}, false
	}
	out := replayState{
		Running:      true,
		SiteTime:     r.SiteTime(st).Truncate(time.Second),
		HoursDone:    (st.SiteSeconds - r.cfg.Start.Seconds()) / 3600,
		PVAvailableW: st.PVAvailableW,
		PVReportedW:  st.PVReportedW,
		BatteryW:     st.BatteryW,
		LoadW:        st.LoadW,
		Dark:         st.Dark,
		Speed:        r.cfg.Speed,
		Day:          r.cfg.Day(st.SiteSeconds),
		Kind:         KindSolarBattery,
	}
	out.DayScalePct = r.cfg.DayScale(out.Day)
	if r.cfg.grid() {
		out.Kind = KindGrid
		other := st.OtherLoadW
		out.OtherLoadW = &other
		if limit := r.cfg.Grid.ConnectionLimitW; limit > 0 {
			left, over := math.Max(limit-other, 0), other+st.LoadW > limit
			out.ConnectionLimitW, out.LeftForComputeW, out.OverLimit = &limit, &left, &over
		}
	} else {
		out.ChargePct = r.cfg.Site.SoCPct(st)
	}
	t := r.cfg.Trace
	out.Trace.Name, out.Trace.Source, out.Trace.Date, out.Trace.Clock = t.Name, t.Source, t.Date, t.Clock
	out.Trace.StepSeconds, out.Trace.PeakMW = t.StepSeconds, t.PeakMW
	out.Trace.Use, out.Trace.PeakW = t.Use, t.PeakW
	return out, true
}

// HTTPHandler is the HTTP endpoint of a replay on its own:
//
//	GET /state  the site as it is now; 503 before the first step
//
// The simulator serves a Sim's handler, which has this route and more.
func (r *Replay) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, _ *http.Request) {
		out, ok := r.stateJSON()
		if !ok {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the replay has not made its first step"})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	return mux
}
