package inventory

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/site"
)

// recorder is a ControlService that keeps the supply reading it is sent.
type recorder struct {
	inventoryv1.ControlServiceClient
	got *inventoryv1.SupplyReading
}

func (r *recorder) RecordSupplyReading(_ context.Context, in *inventoryv1.RecordSupplyReadingRequest, _ ...grpc.CallOption) (*inventoryv1.RecordSupplyReadingResponse, error) {
	r.got = in.GetReading()
	return &inventoryv1.RecordSupplyReadingResponse{SupplyReadingId: 7}, nil
}

func TestRecordSupplySendsTheSiteTimeTheInvertersGave(t *testing.T) {
	var (
		readAt   = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		siteTime = time.Date(2000, 3, 20, 4, 0, 0, 0, time.UTC)
		rec      = &recorder{}
		c        = NewClient(rec, []string{"a:502", "b:502"})
	)

	// The first inverter has a clock, the second has none.
	supply, err := site.AggregateReadings([]site.Reading{
		{Time: readAt, SiteTime: siteTime, PVW: 1000, RatedACW: 5000},
		{Time: readAt, PVW: 500, RatedACW: 5000},
	})
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.RecordSupply(context.Background(), readAt, supply, nil, nil)
	if err != nil || id != 7 {
		t.Fatalf("RecordSupply = %d, %v", id, err)
	}
	if got := rec.got.GetSiteTime(); got == nil || !got.AsTime().Equal(siteTime) {
		t.Errorf("reading site_time = %v, want %s", got, siteTime)
	}
	if got := rec.got.GetReadAt().AsTime(); !got.Equal(readAt) {
		t.Errorf("reading read_at = %s, want the controller's clock %s", got, readAt)
	}
	invs := rec.got.GetInverters()
	if len(invs) != 2 {
		t.Fatalf("%d inverters, want 2", len(invs))
	}
	if got := invs[0].GetSiteTime(); got == nil || !got.AsTime().Equal(siteTime) {
		t.Errorf("inverter a site_time = %v, want %s", got, siteTime)
	}
	if got := invs[1].GetSiteTime(); got != nil {
		t.Errorf("inverter b site_time = %v, want none: it gave no time", got.AsTime())
	}
	for _, inv := range invs {
		if got := inv.GetReadAt().AsTime(); !got.Equal(readAt) {
			t.Errorf("inverter %s read_at = %s, want the controller's clock %s", inv.GetInverter(), got, readAt)
		}
	}
}

func TestRecordSupplySendsNoSiteTimeWhenNoInverterGaveOne(t *testing.T) {
	readAt := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	rec := &recorder{}
	c := NewClient(rec, []string{"a:502"})

	supply, err := site.AggregateReadings([]site.Reading{{Time: readAt, PVW: 1000, RatedACW: 5000}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.RecordSupply(context.Background(), readAt, supply, nil, nil); err != nil {
		t.Fatal(err)
	}
	if rec.got.GetSiteTime() != nil || rec.got.GetInverters()[0].GetSiteTime() != nil {
		t.Errorf("site_time sent: %v, want none", rec.got)
	}

	// A failed read has no site time either.
	if _, err := c.RecordSupply(context.Background(), readAt, site.Supply{SiteTime: readAt}, nil, errors.New("modbus: timeout")); err != nil {
		t.Fatal(err)
	}
	if rec.got.GetSiteTime() != nil || rec.got.GetError() == "" {
		t.Errorf("failed read: %v, want the error and no site time", rec.got)
	}
}
