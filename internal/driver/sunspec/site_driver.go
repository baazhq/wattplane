package sunspec

import (
	"context"
	"fmt"

	"github.com/baazhq/wattplane/internal/site"
)

// SiteReader implements site.Reader for a SunSpec hybrid inverter.
type SiteReader struct {
	r Reader
}

// NewSiteReader wraps a SunSpec Reader (such as *Client) as a site.Reader.
func NewSiteReader(r Reader) *SiteReader {
	return &SiteReader{r: r}
}

// Read scans the SunSpec device and extracts a normalized site.Reading.
func (s *SiteReader) Read(_ context.Context) (site.Reading, error) {
	dev, err := ReadDevice(s.r)
	if err != nil {
		return site.Reading{}, err
	}
	return FromDevice(dev)
}

// FromDevice extracts a site.Reading from a decoded Fronius GEN24-style
// SunSpec device (models 103, 120, 124, and 160).
func FromDevice(dev *Device) (site.Reading, error) {
	if dev == nil {
		return site.Reading{}, fmt.Errorf("sunspec: nil device")
	}

	m103, err := requireModel(dev, 103)
	if err != nil {
		return site.Reading{}, err
	}
	m120, err := requireModel(dev, 120)
	if err != nil {
		return site.Reading{}, err
	}
	m124, err := requireModel(dev, 124)
	if err != nil {
		return site.Reading{}, err
	}
	m160, err := requireModel(dev, 160)
	if err != nil {
		return site.Reading{}, err
	}

	loadW, err := requirePoint(m103.Group, 103, "W")
	if err != nil {
		return site.Reading{}, err
	}
	ratedACW, err := requirePoint(m120.Group, 120, "WRtg")
	if err != nil {
		return site.Reading{}, err
	}
	capacityWh, err := requirePoint(m120.Group, 120, "WHRtg")
	if err != nil {
		return site.Reading{}, err
	}
	maxChargeW, err := requirePoint(m120.Group, 120, "MaxChaRte")
	if err != nil {
		return site.Reading{}, err
	}
	maxDischargeW, err := requirePoint(m120.Group, 120, "MaxDisChaRte")
	if err != nil {
		return site.Reading{}, err
	}
	socPct, err := requirePoint(m124.Group, 124, "ChaState")
	if err != nil {
		return site.Reading{}, err
	}
	reservePct, err := requirePoint(m124.Group, 124, "MinRsvPct")
	if err != nil {
		return site.Reading{}, err
	}

	mods := m160.Instances("module")
	if len(mods) < 4 {
		return site.Reading{}, fmt.Errorf("sunspec: model 160 has %d modules, need at least 4", len(mods))
	}
	pv1W, err := requirePoint(mods[0], 160, "DCW")
	if err != nil {
		return site.Reading{}, err
	}
	pv2W, err := requirePoint(mods[1], 160, "DCW")
	if err != nil {
		return site.Reading{}, err
	}
	batChargeW, err := requirePoint(mods[2], 160, "DCW")
	if err != nil {
		return site.Reading{}, err
	}
	batDischargeW, err := requirePoint(mods[3], 160, "DCW")
	if err != nil {
		return site.Reading{}, err
	}

	return site.Reading{
		PVW:           pv1W + pv2W,
		BatteryW:      batDischargeW - batChargeW,
		LoadW:         loadW,
		SoCPct:        socPct,
		ReservePct:    reservePct,
		RatedACW:      ratedACW,
		CapacityWh:    capacityWh,
		MaxChargeW:    maxChargeW,
		MaxDischargeW: maxDischargeW,
	}, nil
}

func requireModel(dev *Device, id int) (*Model, error) {
	m := dev.Model(id)
	if m == nil {
		return nil, fmt.Errorf("sunspec: model %d not found", id)
	}
	return m, nil
}

func requirePoint(g *Group, modelID int, name string) (float64, error) {
	p := g.Point(name)
	if p == nil || !p.Valid() {
		return 0, fmt.Errorf("sunspec: model %d point %s missing or invalid", modelID, name)
	}
	return p.Value, nil
}
