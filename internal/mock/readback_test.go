// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock_test

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/mock"
)

const (
	_dataFile = "../../testdata/wattplane-sunspec-mock.yaml"
	// _largeDataFile is the same inverter 6.3 times the size, for a
	// simulated fleet that draws more than 10 kW.
	_largeDataFile = "../../testdata/wattplane-sunspec-mock-large.yaml"
)

func loadData(t *testing.T) *mock.Data {
	t.Helper()
	d, err := mock.Load(_dataFile)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func startMock(t *testing.T, d *mock.Data, scenario string) (*mock.Server, *sunspec.Client) {
	t.Helper()
	srv, err := mock.NewServer(d, scenario, d.HowToServe.UnitID)
	if err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	if err := srv.Start(addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop() })
	c, err := sunspec.Dial(addr, d.HowToServe.UnitID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return srv, c
}

// find locates the decoded point a spec names. Instance n is the n-th
// instance of the model's repeating group.
func find(dev *sunspec.Device, ps mock.PointSpec) (*sunspec.Point, error) {
	m := dev.Model(ps.Model)
	if m == nil {
		return nil, fmt.Errorf("model %d not found", ps.Model)
	}
	g := m.Group
	if ps.Instance > 0 {
		if ps.Instance > len(m.Groups) {
			return nil, fmt.Errorf("model %d has %d instances, want %d", ps.Model, len(m.Groups), ps.Instance)
		}
		g = m.Groups[ps.Instance-1]
	}
	p := g.Point(ps.Point)
	if p == nil {
		return nil, errors.New("point not decoded")
	}
	return p, nil
}

func check(p *sunspec.Point, ps mock.PointSpec) error {
	if p.Addr != ps.Addr {
		return fmt.Errorf("addr %d, want %d", p.Addr, ps.Addr)
	}
	if p.Type != ps.Type || p.Size != ps.Size {
		return fmt.Errorf("type %s/%d, want %s/%d", p.Type, p.Size, ps.Type, ps.Size)
	}
	if want, ok := ps.Value.(string); ok || ps.Type == "string" {
		if p.Str != want {
			return fmt.Errorf("value %q, want %q", p.Str, want)
		}
		return nil
	}
	if !p.Implemented {
		return fmt.Errorf("decoded as not implemented (raw %d)", p.Raw)
	}
	if ps.Raw != nil && p.Raw != *ps.Raw {
		return fmt.Errorf("raw %d, want %d", p.Raw, *ps.Raw)
	}
	var want float64
	switch v := ps.Value.(type) {
	case int:
		want = float64(v)
	case float64:
		want = v
	default:
		return fmt.Errorf("unexpected expected value %T", ps.Value)
	}
	if math.Abs(p.Value-want) > 1e-9*math.Max(1, math.Abs(want)) {
		return fmt.Errorf("value %v, want %v", p.Value, want)
	}
	return nil
}

// TestReadBack serves every scenario, scans it over Modbus TCP and checks
// every point the data file lists, and that nothing else decodes as
// implemented.
func TestReadBack(t *testing.T) {
	for _, file := range []string{_dataFile, _largeDataFile} {
		t.Run(file, func(t *testing.T) { readBack(t, file) })
	}
}

func readBack(t *testing.T, file string) {
	d, err := mock.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	srv, c := startMock(t, d, d.Scenarios[0].ID)

	total := 0
	for _, sc := range d.Scenarios {
		t.Run(sc.ID, func(t *testing.T) {
			if err := srv.SetScenario(sc.ID); err != nil {
				t.Fatal(err)
			}
			dev, err := sunspec.ReadDevice(c)
			if err != nil {
				t.Fatal(err)
			}
			if dev.Base != 40000 {
				t.Errorf("base %d, want 40000", dev.Base)
			}

			var gotLayout []string
			for _, m := range dev.Models {
				gotLayout = append(gotLayout, fmt.Sprintf("%d@%d/%d", m.ID, m.Addr, m.Length))
			}
			var wantLayout []string
			for _, l := range d.Layout {
				if id, ok := l.Model.(int); ok {
					wantLayout = append(wantLayout, fmt.Sprintf("%d@%d/%d", id, l.IDAddr, l.Length))
				}
			}
			if strings.Join(gotLayout, " ") != strings.Join(wantLayout, " ") {
				t.Errorf("layout %v, want %v", gotLayout, wantLayout)
			}

			listed := make(map[uint16]bool)
			for _, ps := range append(append([]mock.PointSpec{}, d.StaticPoints...), sc.Points...) {
				listed[ps.Addr] = true
				p, err := find(dev, ps)
				if err == nil {
					err = check(p, ps)
				}
				if err != nil {
					t.Errorf("model %d instance %d %s @%d: %v", ps.Model, ps.Instance, ps.Point, ps.Addr, err)
				}
			}
			total += len(sc.Points)

			// Anything implemented must be in the data file (bar ID and L).
			var walk func(g *sunspec.Group, m *sunspec.Model)
			walk = func(g *sunspec.Group, m *sunspec.Model) {
				for _, p := range g.Points {
					if g == m.Group && (p.Name == "ID" || p.Name == "L") {
						continue
					}
					if p.Implemented && !listed[p.Addr] {
						t.Errorf("model %d %s @%d decodes as implemented (raw %d) but the data file does not list it", m.ID, p.Name, p.Addr, p.Raw)
					}
				}
				for _, sg := range g.Groups {
					walk(sg, m)
				}
			}
			for _, m := range dev.Models {
				walk(m.Group, m)
			}
		})
	}
	if total != 608 {
		t.Errorf("checked %d scenario points, the data file has 608", total)
	}
}

func TestOutOfRangeIsIllegalAddress(t *testing.T) {
	d := loadData(t)
	_, c := startMock(t, d, "night_discharge")
	for _, r := range []struct{ addr, n uint16 }{{0, 2}, {50000, 2}, {39999, 2}, {40266, 3}} {
		_, err := c.ReadHoldingRegisters(r.addr, r.n)
		if err == nil || !strings.Contains(err.Error(), "illegal data address") {
			t.Errorf("read %d x%d: err %v, want illegal data address", r.addr, r.n, err)
		}
	}
	if _, err := c.ReadHoldingRegisters(40266, 2); err != nil {
		t.Errorf("end block read: %v", err)
	}
}

func TestHTTPSwitch(t *testing.T) {
	d := loadData(t)
	srv, c := startMock(t, d, "night_discharge")
	h := httptest.NewServer(srv.HTTPHandler())
	defer h.Close()

	resp, err := http.Post(h.URL+"/scenario/midday_surplus", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("switch: status %d", resp.StatusCode)
	}
	dev, err := sunspec.ReadDevice(c)
	if err != nil {
		t.Fatal(err)
	}
	if soc := dev.Model(124).Point("ChaState").Value; soc != 71.5 {
		t.Errorf("SoC after switch %v, want 71.5", soc)
	}

	resp, err = http.Post(h.URL+"/scenario/nope", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown scenario: status %d, want 404", resp.StatusCode)
	}
}
