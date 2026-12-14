package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/mock"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sim.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEveryInputComesFromTheFile(t *testing.T) {
	path := writeFile(t, `
data: /etc/wattplane/sunspec-mock.yaml
scenario: midday_surplus
listen: ":5021"
unit: 7
cycle: 30s
http_listen: ""
`)
	cfg, err := loadConfig([]string{"-config", path})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := config{Data: "/etc/wattplane/sunspec-mock.yaml", Scenario: "midday_surplus", Listen: ":5021", Unit: 7, Cycle: 30 * time.Second}
	if cfg != want {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}

	// A flag that is given wins over the file.
	cfg, err = loadConfig([]string{"-config", path, "-scenario=at_reserve", "-http=:8020", "-cycle=0s"})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Scenario != "at_reserve" || cfg.HTTPListen != ":8020" || cfg.Cycle != 0 || cfg.Unit != 7 {
		t.Errorf("with flags: %+v", cfg)
	}
}

func TestDefaultsAndBadConfig(t *testing.T) {
	cfg, err := loadConfig(nil)
	if err != nil || cfg != defaults() {
		t.Errorf("got %+v, %v, want the defaults", cfg, err)
	}
	for name, tt := range map[string]struct{ file, want string }{
		"unit":        {"unit: 300\n", "unit"},
		"cycle":       {"cycle: -1s\n", "cycle"},
		"unknown key": {"addr: ':1'\n", "addr"},
	} {
		_, err := loadConfig([]string{"-config", writeFile(t, tt.file)})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tt.want)
		}
	}
}

func TestReplayBlock(t *testing.T) {
	const block = `
listen: ":5020"
replay:
  trace: /etc/wattplane/traces/sample-day.csv
  speed: 144
  start: "14:00"
  loop: true
  day_scale_pct: [100, 54, 45, 100]
  inventory: wattplane-inventory-manager.wattplane:9090
  site:
    rated_ac_w: 5000
    pv_peak_w: 10000
    inverter_efficiency_pct: 95
    own_use_w: 60
    battery:
      capacity_wh: 32000
      reserve_pct: 10
      max_charge_w: 6000
      max_discharge_w: 5000
      start_soc_pct: 100
      restart_margin_pct: 5
      round_trip_efficiency_pct: 96
`
	cfg, err := loadConfig([]string{"-config", writeFile(t, block)})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	r := cfg.Replay
	if r == nil {
		t.Fatal("no replay block read")
	}
	if r.Trace != "/etc/wattplane/traces/sample-day.csv" || r.Speed != 144 || r.start != 14*time.Hour || !r.Loop ||
		r.Inventory != "wattplane-inventory-manager.wattplane:9090" {
		t.Errorf("replay = %+v", r)
	}
	if !slices.Equal(r.DayScalePct, []float64{100, 54, 45, 100}) {
		t.Errorf("day_scale_pct = %v", r.DayScalePct)
	}
	want := mock.Site{RatedACW: 5000, PVPeakW: 10000, InverterEfficiencyPct: 95, OwnUseW: 60, Battery: mock.Battery{
		CapacityWh: 32000, ReservePct: 10, MaxChargeW: 6000, MaxDischargeW: 5000, StartSoCPct: 100, RestartMarginPct: 5,
		RoundTripEfficiencyPct: 96,
	}}
	if r.Site != want {
		t.Errorf("site = %+v, want %+v", r.Site, want)
	}

	// With no such block the scenarios are served, as before.
	cfg, err = loadConfig([]string{"-config", writeFile(t, "scenario: at_reserve\n")})
	if err != nil || cfg.Replay != nil {
		t.Errorf("without the block: replay = %+v, err = %v", cfg.Replay, err)
	}

	for name, tt := range map[string]struct{ old, new, want string }{
		"no trace":       {"  trace: /etc/wattplane/traces/sample-day.csv\n", "", "replay.trace"},
		"negative speed": {"speed: 144", "speed: -1", "replay.speed"},
		"bad start":      {`start: "14:00"`, `start: "2pm"`, "replay.start"},
		"no capacity":    {"capacity_wh: 32000", "capacity_wh: 0", "replay.site.battery.capacity_wh"},
		"unknown key":    {"loop: true", "repeat: true", "repeat"},
		"day scale over": {"day_scale_pct: [100, 54, 45, 100]", "day_scale_pct: [100, 154]", "replay.day_scale_pct"},
	} {
		_, err := loadConfig([]string{"-config", writeFile(t, strings.Replace(block, tt.old, tt.new, 1))})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error that says %q", name, err, tt.want)
		}
	}

	// A block that leaves speed and start out plays in real time from
	// midnight.
	short := strings.NewReplacer("  speed: 144\n", "", "  start: \"14:00\"\n", "").Replace(block)
	cfg, err = loadConfig([]string{"-config", writeFile(t, short)})
	if err != nil || cfg.Replay.Speed != 1 || cfg.Replay.start != 0 {
		t.Errorf("defaults: replay = %+v, err = %v", cfg.Replay, err)
	}
}

func TestFleetWattsCountsLiveNodesOnly(t *testing.T) {
	node := func(status inventoryv1.NodeStatus, baseMW int64, drawsMW ...int64) *inventoryv1.Node {
		n := &inventoryv1.Node{Status: status, Info: &inventoryv1.NodeInfo{BasePowerMw: baseMW}}
		for _, d := range drawsMW {
			n.Gpus = append(n.Gpus, &inventoryv1.Gpu{Sample: &inventoryv1.GpuSample{PowerDrawMw: d}})
		}
		return n
	}
	got := fleetWatts([]*inventoryv1.Node{
		node(inventoryv1.NodeStatus_NODE_STATUS_LIVE, 250_000, 350_000, 350_000, 100_500),
		node(inventoryv1.NodeStatus_NODE_STATUS_LIVE, 250_000),
		node(inventoryv1.NodeStatus_NODE_STATUS_STALE, 250_000, 350_000),
		// A GPU with no sample yet draws nothing that is known.
		{Status: inventoryv1.NodeStatus_NODE_STATUS_LIVE, Info: &inventoryv1.NodeInfo{}, Gpus: []*inventoryv1.Gpu{{}}},
	})
	if got != 1300.5 {
		t.Errorf("fleet draws %v W, want 1300.5", got)
	}
}

func TestBestHoldTakesItsFleetFromTheFlags(t *testing.T) {
	path := writeFile(t, `
replay:
  trace: /etc/wattplane/traces/day.csv
  speed: 144
  start: "14:00"
  site:
    rated_ac_w: 5000
    pv_peak_w: 10000
    battery: {capacity_wh: 32000, reserve_pct: 10, max_charge_w: 6000, max_discharge_w: 5000, start_soc_pct: 100, restart_margin_pct: 5}
`)
	cfg, err := loadConfig([]string{"-config", path, "-best-hold", "-gpus", "8", "-base-w", "500", "-min-w", "100", "-max-w", "350"})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if want := (mock.Fleet{GPUs: 8, BaseW: 500, MinW: 100, MaxW: 350}); cfg.BestHold == nil || *cfg.BestHold != want {
		t.Errorf("fleet = %+v, want %+v", cfg.BestHold, want)
	}
	if cfg.BestHoldMarginPct != 0 {
		t.Errorf("margin with no -margin-pct = %v, want 0", cfg.BestHoldMarginPct)
	}
	cfg, err = loadConfig([]string{"-config", path, "-best-hold", "-gpus", "8", "-min-w", "100", "-max-w", "350", "-margin-pct", "10"})
	if err != nil || cfg.BestHoldMarginPct != 10 {
		t.Errorf("-margin-pct 10: margin %v, %v", cfg.BestHoldMarginPct, err)
	}
	if cfg.BestHoldDays != 1 {
		t.Errorf("days with no -days = %d, want 1", cfg.BestHoldDays)
	}
	cfg, err = loadConfig([]string{"-config", path, "-best-hold", "-gpus", "8", "-min-w", "100", "-max-w", "350", "-days", "3"})
	if err != nil || cfg.BestHoldDays != 3 {
		t.Errorf("-days 3: days %d, %v", cfg.BestHoldDays, err)
	}
	if _, err := loadConfig([]string{"-config", path, "-best-hold", "-gpus", "8", "-days", "0"}); err == nil {
		t.Error("-days 0: no error")
	}
	if cfg, err := loadConfig([]string{"-config", path}); err != nil || cfg.BestHold != nil {
		t.Errorf("without -best-hold: %+v, %v; want no fleet", cfg.BestHold, err)
	}

	// The scenarios have no day to play.
	if _, err := loadConfig([]string{"-best-hold", "-gpus", "8"}); err == nil || !strings.Contains(err.Error(), "replay block") {
		t.Errorf("-best-hold with no replay block: %v, want an error naming the replay block", err)
	}
}
