// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package sunspec

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/baazhq/wattplane/internal/site"
)

var _ site.Reader = (*SiteReader)(nil)

// PointRef names one SunSpec point: a model, an optional 1-based instance of
// the model's repeating group (0 for the model's own points), and the point.
type PointRef struct {
	Model    int
	Instance int
	Point    string
}

func (r PointRef) String() string {
	if r.Instance > 0 {
		return fmt.Sprintf("model %d instance %d point %s", r.Model, r.Instance, r.Point)
	}
	return fmt.Sprintf("model %d point %s", r.Model, r.Point)
}

// Term is one point's contribution to a site value: Sign x point value.
type Term struct {
	Ref  PointRef
	Sign float64
}

// Layout says which SunSpec points make up each value of a site.Reading.
// Each value is the sum of its terms. Inverter families lay SunSpec out
// differently, so a new family is a new Layout, not new code.
type Layout struct {
	Name string

	PVW           []Term
	BatteryW      []Term // positive when discharging
	LoadW         []Term
	SoCPct        []Term
	ReservePct    []Term
	RatedACW      []Term
	CapacityWh    []Term
	MaxChargeW    []Term
	MaxDischargeW []Term

	// BatteryState is optional: a device that does not report it gives the
	// zero BatteryState.
	BatteryState PointRef

	// SiteTime is optional: the point that holds the inverter's own clock,
	// in seconds since 2000-01-01 UTC as SunSpec counts time. A device
	// that does not report it gives a zero Reading.SiteTime.
	SiteTime PointRef

	// Meter says the device is a meter on a grid connection, not an
	// inverter: its reading is a meter reading, with OtherLoadW the power
	// the meter measures.
	Meter      bool
	OtherLoadW []Term
}

// _sunspecEpoch is where SunSpec's time points count seconds from.
var _sunspecEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

func plus(model, instance int, point string) Term {
	return Term{Ref: PointRef{Model: model, Instance: instance, Point: point}, Sign: 1}
}

func minus(model, instance int, point string) Term {
	return Term{Ref: PointRef{Model: model, Instance: instance, Point: point}, Sign: -1}
}

// HybridMPPTLayout is the layout of hybrid inverters that report the battery
// as inputs of the MPPT model: models 103, 120, 124 and 160, with model 160
// inputs 1-2 the PV strings, 3 battery charge and 4 battery discharge.
//
// Model 103 DCW is deliberately unused: on this layout it is net DC into the
// AC stage, not PV power.
func HybridMPPTLayout() Layout {
	return Layout{
		Name:          "hybrid-mppt",
		PVW:           []Term{plus(160, 1, "DCW"), plus(160, 2, "DCW")},
		BatteryW:      []Term{plus(160, 4, "DCW"), minus(160, 3, "DCW")},
		LoadW:         []Term{plus(103, 0, "W")},
		SoCPct:        []Term{plus(124, 0, "ChaState")},
		ReservePct:    []Term{plus(124, 0, "MinRsvPct")},
		RatedACW:      []Term{plus(120, 0, "WRtg")},
		CapacityWh:    []Term{plus(120, 0, "WHRtg")},
		MaxChargeW:    []Term{plus(120, 0, "MaxChaRte")},
		MaxDischargeW: []Term{plus(120, 0, "MaxDisChaRte")},
		BatteryState:  PointRef{Model: 124, Point: "ChaSt"},
		SiteTime:      PointRef{Model: 160, Instance: 1, Point: "Tms"},
	}
}

// _meterModel is the SunSpec model of a three-phase wye meter, and
// _inverterModel that of a three-phase inverter.
const (
	_meterModel    = 203
	_inverterModel = 103
)

// MeterLayout is the layout of a meter on a grid connection: model 203,
// a three-phase wye meter, whose total real power W is the load the meter
// measures. The site's clock is read where HybridMPPTLayout reads it, from
// model 160, when the device has one: a meter model holds no clock.
func MeterLayout() Layout {
	return Layout{
		Name:       "meter",
		Meter:      true,
		OtherLoadW: []Term{plus(_meterModel, 0, "W")},
		SiteTime:   PointRef{Model: 160, Instance: 1, Point: "Tms"},
	}
}

// LayoutFor chooses the layout by the models the device has: MeterLayout
// for a device with a meter model and no inverter model, HybridMPPTLayout
// for every other.
func LayoutFor(dev *Device) Layout {
	if dev != nil && dev.Model(_meterModel) != nil && dev.Model(_inverterModel) == nil {
		return MeterLayout()
	}
	return HybridMPPTLayout()
}

// Reading builds a site.Reading from a decoded device. Every point a term
// names must be present and valid. Reading.Time is left zero. Reading.SiteTime
// is the layout's SiteTime point when the device holds a valid one, and zero
// when it does not.
func (l Layout) Reading(dev *Device) (site.Reading, error) {
	if dev == nil {
		return site.Reading{}, errors.New("sunspec: nil device")
	}
	r := site.Reading{Meter: l.Meter}
	fields := []struct {
		dst   *float64
		terms []Term
	}{
		{dst: &r.PVW, terms: l.PVW},
		{dst: &r.BatteryW, terms: l.BatteryW},
		{dst: &r.LoadW, terms: l.LoadW},
		{dst: &r.SoCPct, terms: l.SoCPct},
		{dst: &r.ReservePct, terms: l.ReservePct},
		{dst: &r.RatedACW, terms: l.RatedACW},
		{dst: &r.CapacityWh, terms: l.CapacityWh},
		{dst: &r.MaxChargeW, terms: l.MaxChargeW},
		{dst: &r.MaxDischargeW, terms: l.MaxDischargeW},
		{dst: &r.OtherLoadW, terms: l.OtherLoadW},
	}
	for _, f := range fields {
		for _, t := range f.terms {
			p, err := lookupPoint(dev, t.Ref)
			if err != nil {
				return site.Reading{}, err
			}
			*f.dst += t.Sign * p.Value
		}
	}
	if l.BatteryState.Point != "" {
		if p, err := lookupPoint(dev, l.BatteryState); err == nil {
			r.BatteryState = batteryState(p.Raw)
		}
	}
	if l.SiteTime.Point != "" {
		if p, err := lookupPoint(dev, l.SiteTime); err == nil {
			r.SiteTime = _sunspecEpoch.Add(time.Duration(p.Raw) * time.Second)
		}
	}
	return r, nil
}

// lookupPoint finds a point and requires it to hold a usable value.
func lookupPoint(dev *Device, ref PointRef) (*Point, error) {
	m := dev.Model(ref.Model)
	if m == nil {
		return nil, fmt.Errorf("sunspec: model %d not found", ref.Model)
	}
	g := m.Group
	if ref.Instance > 0 {
		if ref.Instance > len(m.Groups) {
			return nil, fmt.Errorf("sunspec: model %d has %d instances, need %d", ref.Model, len(m.Groups), ref.Instance)
		}
		g = m.Groups[ref.Instance-1]
	}
	p := g.Point(ref.Point)
	if p == nil || !p.Valid() {
		return nil, fmt.Errorf("sunspec: %s missing or invalid", ref)
	}
	return p, nil
}

// batteryState maps the SunSpec ChaSt enumeration to site.BatteryState.
func batteryState(chaSt int64) site.BatteryState {
	switch chaSt {
	case 1:
		return site.BatteryOff
	case 2:
		return site.BatteryEmpty
	case 3:
		return site.BatteryDischarging
	case 4:
		return site.BatteryCharging
	case 5:
		return site.BatteryFull
	case 6:
		return site.BatteryHolding
	case 7:
		return site.BatteryTesting
	default:
		return 0
	}
}

// FromDevice builds a site.Reading from a decoded device, using the layout
// LayoutFor chooses for it.
func FromDevice(dev *Device) (site.Reading, error) {
	return LayoutFor(dev).Reading(dev)
}

// SiteReader implements site.Reader for a SunSpec hybrid inverter or a
// SunSpec meter.
type SiteReader struct {
	r Reader
	// layout is the layout every read uses, nil to choose it on each read
	// by the models the device has.
	layout *Layout
	now    func() time.Time
}

// NewSiteReader wraps a SunSpec Reader (such as *Client) as a site.Reader.
// Each read uses the layout LayoutFor chooses for the device as it is
// then: one address serves a hybrid inverter or a meter, and a device that
// changes from one to the other is followed.
func NewSiteReader(r Reader) *SiteReader {
	return &SiteReader{r: r, now: time.Now}
}

// NewSiteReaderWithLayout is NewSiteReader with one register layout for
// every read.
func NewSiteReaderWithLayout(r Reader, l Layout) *SiteReader {
	return &SiteReader{r: r, layout: &l, now: time.Now}
}

// Read scans the SunSpec device and extracts a normalized site.Reading. Its
// Time is this program's clock at the read. Its SiteTime is the device's
// own clock when the device reports one (model 160 Tms of input 1 on both
// layouts), and zero when it does not: whoever needs the time at the site
// then falls back on Time.
func (s *SiteReader) Read(ctx context.Context) (site.Reading, error) {
	if err := ctx.Err(); err != nil {
		return site.Reading{}, err
	}
	dev, err := ReadDevice(s.r)
	if err != nil {
		return site.Reading{}, err
	}
	layout := LayoutFor(dev)
	if s.layout != nil {
		layout = *s.layout
	}
	reading, err := layout.Reading(dev)
	if err != nil {
		return site.Reading{}, err
	}
	reading.Time = s.now()
	return reading, nil
}
