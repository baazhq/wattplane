// Package report reads and writes an exported run, the CSV files and
// run.json that wattplane-ctl export makes, and works out the numbers and
// the charts of a run from them.
package report

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The files of an exported run.
const (
	FileRun            = "run.json"
	FileSupplyReadings = "supply_readings.csv"
	FileDecisions      = "decisions.csv"
	FileGPUSamples     = "gpu_samples.csv"
	FileNodePower      = "node_power.csv"
	FileSettings       = "settings.csv"
)

// BatteryEmpty is the battery state an inverter reports when the battery
// is at its reserve and gives nothing.
const BatteryEmpty = "empty"

// Run is one exported run: what the inventory manager stored between two
// moments of real time.
type Run struct {
	Meta      Meta
	Readings  []Reading
	Decisions []Decision
	Samples   []Sample
	NodePower []NodePower
	Settings  []Setting
}

// Meta is run.json.
type Meta struct {
	Label string `json:"label"`
	// From and To are the real start and end of the run.
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Sim is the simulator's /state when the run was exported: the fields
	// of its trace and its speed. Absent if no simulator was asked.
	Sim json.RawMessage `json:"sim,omitempty"`
}

// Reading is one supply reading. A failed read has only its times and
// Error.
type Reading struct {
	ID         int64
	ReadAt     time.Time
	RecordedAt time.Time
	// SiteTime is zero if the inverters gave no time.
	SiteTime       time.Time
	Error          string
	AvailableNowMW int64
	PVMW           int64
	BatteryMW      int64
	LoadMW         int64
	RatedACMW      int64
	MaxDischargeMW int64
	MinSoCPct      float64
	MaxReservePct  float64
	// The budget: nil where the controller worked none out.
	UsableWh       *float64
	BatteryShareMW *int64
	BudgetMW       *int64
	BudgetRule     string
	// NightNeedWh is the energy the batteries should hold for the night
	// the plan was looking at: nil where the plan had no such night.
	NightNeedWh *float64
	// BatteryStates is each inverter's battery state, by name.
	BatteryStates []string
}

// Decision is one change of a GPU's limit.
type Decision struct {
	ID              int64
	DecidedAt       time.Time
	Cluster         string
	Node            string
	GPU             string
	OldLimitMW      int64
	NewLimitMW      int64
	Reason          string
	AvailableSiteMW int64
	Stale           bool
	// ReadingID is the supply reading that caused it. Zero if none.
	ReadingID int64
	Class     string
}

// Sample is one stored sample of a GPU.
type Sample struct {
	ID              int64
	Cluster         string
	Node            string
	GPU             string
	SampledAt       time.Time
	RecordedAt      time.Time
	PowerDrawMW     int64
	EnforcedLimitMW int64
	DesiredLimitMW  int64
	TempC           int32
	UtilizationPct  float64
	EnergyMJ        uint64
	// Class is "firm", "flexible" or "unspecified".
	Class string
	// PodNamespace and PodName are the pod that was using the GPU. Both
	// are empty if none was, and in a run exported before they were kept.
	PodNamespace string
	PodName      string
}

// NodePower is one stored reading of a node's power.
type NodePower struct {
	ID           int64
	Cluster      string
	Node         string
	ReadAt       time.Time
	RecordedAt   time.Time
	BasePowerMW  int64
	TotalPowerMW int64
	Source       string
}

// Setting is one setting as it stood when the run was exported.
type Setting struct {
	Key     string
	Value   string
	Default string
	// UpdatedAt is zero if no value is stored.
	UpdatedAt time.Time
}

// table is how one kind of row is written to and read from a CSV file.
type table[T any] struct {
	file   string
	header []string
	row    func(*T) []string
	parse  func(*fields) T
}

func timeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func intText(v int64) string { return strconv.FormatInt(v, 10) }

func optInt(v *int64) string {
	if v == nil {
		return ""
	}
	return intText(*v)
}

func floatText(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// fields reads the cells of one CSV row by column name, and keeps the
// first error.
type fields struct {
	cols map[string]int
	row  []string
	err  error
}

// has reports whether the file has the column.
func (f *fields) has(name string) bool {
	_, ok := f.cols[name]
	return ok
}

func (f *fields) text(name string) string {
	i, ok := f.cols[name]
	if !ok || i >= len(f.row) {
		if f.err == nil {
			f.err = fmt.Errorf("no column %q", name)
		}
		return ""
	}
	return f.row[i]
}

func (f *fields) fail(name, value, what string) {
	if f.err == nil {
		f.err = fmt.Errorf("column %s: %q is not %s", name, value, what)
	}
}

func (f *fields) int(name string) int64 {
	p := f.optInt(name)
	if p == nil {
		return 0
	}
	return *p
}

func (f *fields) optInt(name string) *int64 {
	s := f.text(name)
	if s == "" {
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		f.fail(name, s, "a whole number")
		return nil
	}
	return &v
}

func (f *fields) float(name string) float64 {
	p := f.optFloat(name)
	if p == nil {
		return 0
	}
	return *p
}

func (f *fields) optFloat(name string) *float64 {
	s := f.text(name)
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		f.fail(name, s, "a number")
		return nil
	}
	return &v
}

func (f *fields) time(name string) time.Time {
	s := f.text(name)
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		f.fail(name, s, "a time")
	}
	return t
}

var _readings = table[Reading]{
	file: FileSupplyReadings,
	header: []string{
		"id", "read_at", "recorded_at", "site_time", "error", "available_now_mw", "pv_mw", "battery_mw", "load_mw",
		"rated_ac_mw", "max_discharge_mw", "min_soc_pct", "max_reserve_pct", "usable_wh", "battery_share_mw",
		"budget_mw", "budget_rule", "inverter_battery_states", "night_need_wh",
	},
	row: func(r *Reading) []string {
		usable, need := "", ""
		if r.UsableWh != nil {
			usable = floatText(*r.UsableWh)
		}
		if r.NightNeedWh != nil {
			need = floatText(*r.NightNeedWh)
		}
		return []string{
			intText(r.ID), timeText(r.ReadAt), timeText(r.RecordedAt), timeText(r.SiteTime), r.Error,
			intText(r.AvailableNowMW), intText(r.PVMW), intText(r.BatteryMW), intText(r.LoadMW), intText(r.RatedACMW),
			intText(r.MaxDischargeMW), floatText(r.MinSoCPct), floatText(r.MaxReservePct), usable,
			optInt(r.BatteryShareMW), optInt(r.BudgetMW), r.BudgetRule, strings.Join(r.BatteryStates, " "), need,
		}
	},
	parse: func(f *fields) Reading {
		var need *float64
		// An export made before the column was added has none.
		if f.has("night_need_wh") {
			need = f.optFloat("night_need_wh")
		}
		return Reading{
			NightNeedWh: need,
			ID:          f.int("id"), ReadAt: f.time("read_at"), RecordedAt: f.time("recorded_at"), SiteTime: f.time("site_time"),
			Error: f.text("error"), AvailableNowMW: f.int("available_now_mw"), PVMW: f.int("pv_mw"),
			BatteryMW: f.int("battery_mw"), LoadMW: f.int("load_mw"), RatedACMW: f.int("rated_ac_mw"),
			MaxDischargeMW: f.int("max_discharge_mw"), MinSoCPct: f.float("min_soc_pct"),
			MaxReservePct: f.float("max_reserve_pct"), UsableWh: f.optFloat("usable_wh"),
			BatteryShareMW: f.optInt("battery_share_mw"), BudgetMW: f.optInt("budget_mw"), BudgetRule: f.text("budget_rule"),
			BatteryStates: strings.Fields(f.text("inverter_battery_states")),
		}
	},
}

var _decisions = table[Decision]{
	file: FileDecisions,
	header: []string{
		"id", "decided_at", "cluster", "node_name", "gpu_uuid", "old_limit_mw", "new_limit_mw", "reason",
		"available_site_mw", "stale", "supply_reading_id", "workload_class",
	},
	row: func(d *Decision) []string {
		reading := ""
		if d.ReadingID != 0 {
			reading = intText(d.ReadingID)
		}
		return []string{
			intText(d.ID), timeText(d.DecidedAt), d.Cluster, d.Node, d.GPU, intText(d.OldLimitMW), intText(d.NewLimitMW),
			d.Reason, intText(d.AvailableSiteMW), strconv.FormatBool(d.Stale), reading, d.Class,
		}
	},
	parse: func(f *fields) Decision {
		return Decision{
			ID: f.int("id"), DecidedAt: f.time("decided_at"), Cluster: f.text("cluster"), Node: f.text("node_name"),
			GPU: f.text("gpu_uuid"), OldLimitMW: f.int("old_limit_mw"), NewLimitMW: f.int("new_limit_mw"),
			Reason: f.text("reason"), AvailableSiteMW: f.int("available_site_mw"), Stale: f.text("stale") == "true",
			ReadingID: f.int("supply_reading_id"), Class: f.text("workload_class"),
		}
	},
}

var _samples = table[Sample]{
	file: FileGPUSamples,
	header: []string{
		"id", "cluster", "node_name", "gpu_uuid", "sampled_at", "recorded_at", "power_draw_mw", "enforced_limit_mw",
		"desired_limit_mw", "gpu_temp_c", "utilization_pct", "energy_mj", "workload_class", "pod_namespace", "pod_name",
	},
	row: func(s *Sample) []string {
		return []string{
			intText(s.ID), s.Cluster, s.Node, s.GPU, timeText(s.SampledAt), timeText(s.RecordedAt),
			intText(s.PowerDrawMW), intText(s.EnforcedLimitMW), intText(s.DesiredLimitMW), intText(int64(s.TempC)),
			floatText(s.UtilizationPct), strconv.FormatUint(s.EnergyMJ, 10), s.Class, s.PodNamespace, s.PodName,
		}
	},
	parse: func(f *fields) Sample {
		s := Sample{
			ID: f.int("id"), Cluster: f.text("cluster"), Node: f.text("node_name"), GPU: f.text("gpu_uuid"),
			SampledAt: f.time("sampled_at"), RecordedAt: f.time("recorded_at"), PowerDrawMW: f.int("power_draw_mw"),
			EnforcedLimitMW: f.int("enforced_limit_mw"), DesiredLimitMW: f.int("desired_limit_mw"),
			TempC: int32(f.int("gpu_temp_c")), UtilizationPct: f.float("utilization_pct"), Class: f.text("workload_class"),
		}
		if e := f.text("energy_mj"); e != "" {
			v, err := strconv.ParseUint(e, 10, 64)
			if err != nil {
				f.fail("energy_mj", e, "a whole number")
			}
			s.EnergyMJ = v
		}
		// An export made before the columns were added has neither.
		if f.has("pod_namespace") {
			s.PodNamespace = f.text("pod_namespace")
		}
		if f.has("pod_name") {
			s.PodName = f.text("pod_name")
		}
		return s
	},
}

var _nodePower = table[NodePower]{
	file:   FileNodePower,
	header: []string{"id", "cluster", "node_name", "read_at", "recorded_at", "base_power_mw", "total_power_mw", "source"},
	row: func(p *NodePower) []string {
		return []string{
			intText(p.ID), p.Cluster, p.Node, timeText(p.ReadAt), timeText(p.RecordedAt),
			intText(p.BasePowerMW), intText(p.TotalPowerMW), p.Source,
		}
	},
	parse: func(f *fields) NodePower {
		return NodePower{
			ID: f.int("id"), Cluster: f.text("cluster"), Node: f.text("node_name"), ReadAt: f.time("read_at"),
			RecordedAt: f.time("recorded_at"), BasePowerMW: f.int("base_power_mw"), TotalPowerMW: f.int("total_power_mw"),
			Source: f.text("source"),
		}
	},
}

var _settings = table[Setting]{
	file:   FileSettings,
	header: []string{"key", "value", "default_value", "updated_at"},
	row: func(s *Setting) []string {
		return []string{s.Key, s.Value, s.Default, timeText(s.UpdatedAt)}
	},
	parse: func(f *fields) Setting {
		return Setting{Key: f.text("key"), Value: f.text("value"), Default: f.text("default_value"), UpdatedAt: f.time("updated_at")}
	},
}

func (t table[T]) write(dir string, rows []T) (err error) {
	f, err := os.Create(filepath.Join(dir, t.file))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()

	w := csv.NewWriter(f)
	if err := w.Write(t.header); err != nil {
		return err
	}
	for i := range rows {
		if err := w.Write(t.row(&rows[i])); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func (t table[T]) read(dir string) (rows []T, err error) {
	path := filepath.Join(dir, t.file)
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()

	all, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("%s: no header line", path)
	}
	cols := make(map[string]int, len(all[0]))
	for i, name := range all[0] {
		cols[name] = i
	}
	rows = make([]T, 0, len(all)-1)
	for i, row := range all[1:] {
		fl := &fields{cols: cols, row: row}
		rows = append(rows, t.parse(fl))
		if fl.err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, i+2, fl.err)
		}
	}
	return rows, nil
}

// Write writes the run's files into dir, which it makes if need be.
func Write(dir string, run *Run) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	meta, err := json.MarshalIndent(run.Meta, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, FileRun), append(meta, '\n'), 0o644); err != nil {
		return err
	}
	return errors.Join(
		_readings.write(dir, run.Readings),
		_decisions.write(dir, run.Decisions),
		_samples.write(dir, run.Samples),
		_nodePower.write(dir, run.NodePower),
		_settings.write(dir, run.Settings),
	)
}

// Load reads the run exported into dir.
func Load(dir string) (*Run, error) {
	run := &Run{}
	meta, err := os.ReadFile(filepath.Join(dir, FileRun))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(meta, &run.Meta); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, FileRun), err)
	}
	if run.Readings, err = _readings.read(dir); err != nil {
		return nil, err
	}
	if run.Decisions, err = _decisions.read(dir); err != nil {
		return nil, err
	}
	if run.Samples, err = _samples.read(dir); err != nil {
		return nil, err
	}
	if run.NodePower, err = _nodePower.read(dir); err != nil {
		return nil, err
	}
	if run.Settings, err = _settings.read(dir); err != nil {
		return nil, err
	}
	return run, nil
}
