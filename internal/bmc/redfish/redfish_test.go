// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package redfish_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/baazhq/wattplane/internal/bmc/redfish"
)

// bmc is a Redfish service with one chassis, built from the resources a
// test gives it by path.
type bmc struct {
	mu        sync.Mutex
	resources map[string]string
	requests  []string
	// user and pass are required of every request if set.
	user, pass string
}

func (b *bmc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests = append(b.requests, r.URL.Path)
	if b.user != "" {
		if u, p, ok := r.BasicAuth(); !ok || u != b.user || p != b.pass {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	body, ok := b.resources[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

func (b *bmc) set(path, body string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.resources[path] = body
}

func (b *bmc) requestCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.requests)
}

const (
	_chassis = "/redfish/v1/Chassis/1"
	_env     = _chassis + "/EnvironmentMetrics"
	_power   = _chassis + "/Power"
	_sub     = _chassis + "/PowerSubsystem"
)

// fullBMC reports 374 W in EnvironmentMetrics, 344 W in Power and 500.5 W
// across its power supplies, one of which is an empty bay.
func fullBMC() *bmc {
	return &bmc{resources: map[string]string{
		"/redfish/v1/Chassis": `{"Members": [{"@odata.id": "` + _chassis + `"}]}`,
		_chassis: `{"EnvironmentMetrics": {"@odata.id": "` + _env + `"},
			"Power": {"@odata.id": "` + _power + `"}, "PowerSubsystem": {"@odata.id": "` + _sub + `"}}`,
		_env:                              `{"PowerWatts": {"Reading": 374}}`,
		_power:                            `{"PowerControl": [{"PowerConsumedWatts": 344}]}`,
		_sub:                              `{"PowerSupplies": {"@odata.id": "` + _sub + `/PowerSupplies"}}`,
		_sub + "/PowerSupplies":           `{"Members": [{"@odata.id": "` + _sub + `/PowerSupplies/A"}, {"@odata.id": "` + _sub + `/PowerSupplies/B"}, {"@odata.id": "` + _sub + `/PowerSupplies/C"}]}`,
		_sub + "/PowerSupplies/A":         `{"Metrics": {"@odata.id": "` + _sub + `/PowerSupplies/A/Metrics"}}`,
		_sub + "/PowerSupplies/B":         `{"Metrics": {"@odata.id": "` + _sub + `/PowerSupplies/B/Metrics"}}`,
		_sub + "/PowerSupplies/C":         `{}`,
		_sub + "/PowerSupplies/A/Metrics": `{"InputPowerWatts": {"Reading": 300.25}}`,
		_sub + "/PowerSupplies/B/Metrics": `{"InputPowerWatts": {"Reading": 200.25}}`,
	}}
}

func client(t *testing.T, b *bmc, change func(*redfish.Options)) *redfish.Client {
	t.Helper()
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	opts := redfish.Options{Endpoint: srv.URL}
	if change != nil {
		change(&opts)
	}
	c, err := redfish.New(opts)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return c
}

func TestReadsEachSource(t *testing.T) {
	tests := []struct {
		source redfish.Source
		wantMW int64
		want   redfish.Source
	}{
		{redfish.SourceAuto, 374_000, redfish.SourceEnvironmentMetrics},
		{"", 374_000, redfish.SourceEnvironmentMetrics},
		{redfish.SourceEnvironmentMetrics, 374_000, redfish.SourceEnvironmentMetrics},
		{redfish.SourcePower, 344_000, redfish.SourcePower},
		{redfish.SourcePowerSupplies, 500_500, redfish.SourcePowerSupplies},
	}
	for _, tt := range tests {
		t.Run(string(tt.source), func(t *testing.T) {
			c := client(t, fullBMC(), func(o *redfish.Options) { o.Source = tt.source })
			got, err := c.Read(context.Background())
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if got.PowerMW != tt.wantMW || got.Source != tt.want || got.Chassis != _chassis {
				t.Errorf("got %+v, want %d mW from %s of %s", got, tt.wantMW, tt.want, _chassis)
			}
		})
	}
}

func TestAutoFallsBackToTheOlderResources(t *testing.T) {
	b := fullBMC()
	// An older BMC: no EnvironmentMetrics at all.
	b.set(_chassis, `{"Power": {"@odata.id": "`+_power+`"}}`)
	c := client(t, b, nil)

	got, err := c.Read(context.Background())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.PowerMW != 344_000 || got.Source != redfish.SourcePower {
		t.Errorf("got %+v, want 344000 mW from power", got)
	}

	// A BMC whose EnvironmentMetrics has no power reading falls back too.
	b.set(_chassis, `{"EnvironmentMetrics": {"@odata.id": "`+_env+`"}, "PowerSubsystem": {"@odata.id": "`+_sub+`"}}`)
	b.set(_env, `{"PowerWatts": {"Reading": null}}`)
	got, err = c.Read(context.Background())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.PowerMW != 500_500 || got.Source != redfish.SourcePowerSupplies {
		t.Errorf("got %+v, want 500500 mW from power_supplies", got)
	}
}

func TestLaterReadsGoStraightToWhatWorked(t *testing.T) {
	b := fullBMC()
	c := client(t, b, nil)
	if _, err := c.Read(context.Background()); err != nil {
		t.Fatalf("read: %v", err)
	}
	before := b.requestCount()

	b.set(_env, `{"PowerWatts": {"Reading": 410.5}}`)
	got, err := c.Read(context.Background())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.PowerMW != 410_500 {
		t.Errorf("got %d mW, want the new reading of 410500", got.PowerMW)
	}
	// The chassis and its EnvironmentMetrics, not the collection again.
	if n := b.requestCount() - before; n != 2 {
		t.Errorf("the second read made %d requests, want 2", n)
	}
}

func TestNamedChassisIsReadWithoutListing(t *testing.T) {
	b := fullBMC()
	delete(b.resources, "/redfish/v1/Chassis")
	c := client(t, b, func(o *redfish.Options) { o.Chassis = "1" })
	got, err := c.Read(context.Background())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.PowerMW != 374_000 {
		t.Errorf("got %d mW, want 374000", got.PowerMW)
	}
}

func TestCredentialsAreSent(t *testing.T) {
	b := fullBMC()
	b.user, b.pass = "monitor", "s3cret"

	c := client(t, b, nil)
	if _, err := c.Read(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("read without credentials: got %v, want a 401", err)
	}

	c = client(t, b, func(o *redfish.Options) { o.Username, o.Password = "monitor", "s3cret" })
	if _, err := c.Read(context.Background()); err != nil {
		t.Errorf("read with credentials: %v", err)
	}
}

func TestBadReadingsAreErrors(t *testing.T) {
	tests := []struct {
		name string
		env  string
	}{
		{"no reading", `{"PowerWatts": {"Reading": null}}`},
		{"no sensor", `{}`},
		{"negative", `{"PowerWatts": {"Reading": -5}}`},
		{"absurd", `{"PowerWatts": {"Reading": 5000000}}`},
		{"not JSON", `<html>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := fullBMC()
			b.set(_env, tt.env)
			c := client(t, b, func(o *redfish.Options) { o.Source = redfish.SourceEnvironmentMetrics })
			if got, err := c.Read(context.Background()); err == nil {
				t.Errorf("got %+v, want an error", got)
			}
		})
	}
}

func TestLinkToAnotherHostIsNotFollowed(t *testing.T) {
	other := &bmc{resources: map[string]string{"/steal": `{"PowerWatts": {"Reading": 1}}`}}
	otherSrv := httptest.NewServer(other)
	t.Cleanup(otherSrv.Close)

	b := fullBMC()
	b.set(_chassis, `{"EnvironmentMetrics": {"@odata.id": "`+otherSrv.URL+`/steal"}}`)
	c := client(t, b, func(o *redfish.Options) { o.Username, o.Password = "u", "p" })
	if _, err := c.Read(context.Background()); err == nil {
		t.Error("read: want an error for a link to another host")
	}
	if other.requestCount() != 0 {
		t.Error("the client sent a request, with its credentials, to another host")
	}
}

func TestNewChecksItsOptions(t *testing.T) {
	for _, opts := range []redfish.Options{
		{},
		{Endpoint: "10.0.0.5"},
		{Endpoint: "ftp://10.0.0.5"},
		{Endpoint: "https://10.0.0.5", Source: "thermal"},
		{Endpoint: "https://10.0.0.5", CAFile: "/does/not/exist.pem"},
	} {
		if _, err := redfish.New(opts); err == nil {
			t.Errorf("New(%+v): want an error", opts)
		}
	}
}

// TestAgainstAMockupServer reads DMTF's Redfish-Mockup-Server serving its
// public-rackmount1 mockup, the BMC of the kind cluster. Skipped unless
// WATTPLANE_TEST_REDFISH_URL names one, such as http://127.0.0.1:8000.
func TestAgainstAMockupServer(t *testing.T) {
	endpoint := os.Getenv("WATTPLANE_TEST_REDFISH_URL")
	if endpoint == "" {
		t.Skip("WATTPLANE_TEST_REDFISH_URL is not set")
	}
	// The readings of public-rackmount1's chassis 1U. Its second power
	// supply has no metrics.
	want := map[redfish.Source]int64{
		redfish.SourceAuto:               374_000,
		redfish.SourceEnvironmentMetrics: 374_000,
		redfish.SourcePower:              344_000,
		redfish.SourcePowerSupplies:      937_400,
	}
	for source, wantMW := range want {
		c, err := redfish.New(redfish.Options{Endpoint: endpoint, Source: source})
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		got, err := c.Read(context.Background())
		if err != nil {
			t.Errorf("%s: %v", source, err)
			continue
		}
		if got.PowerMW != wantMW || got.Chassis != "/redfish/v1/Chassis/1U" {
			t.Errorf("%s: got %+v, want %d mW of /redfish/v1/Chassis/1U", source, got, wantMW)
		}
	}
}
