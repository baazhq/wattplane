// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package redfish reads a server's power from its BMC over Redfish, the
// DMTF's HTTP API that every current BMC speaks (iDRAC, iLO, XClarity,
// OpenBMC, Supermicro).
//
// A BMC can report the power of its chassis in three places, depending on
// its age. The client tries them in this order unless told which to use:
//
//  1. EnvironmentMetrics: PowerWatts.Reading. Redfish 2020.4 and later.
//  2. Power: PowerControl[0].PowerConsumedWatts. The older resource, which
//     most BMCs in service still have.
//  3. PowerSubsystem: the sum of each power supply's
//     Metrics.InputPowerWatts.Reading, for a BMC that has neither.
//
// It only reads. It never changes anything on the BMC.
package redfish

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Source names the Redfish resource the power is read from.
type Source string

// The sources. SourceAuto tries the other three in order.
const (
	SourceAuto               Source = "auto"
	SourceEnvironmentMetrics Source = "environment_metrics"
	SourcePower              Source = "power"
	SourcePowerSupplies      Source = "power_supplies"
)

// DefaultTimeout bounds one request to the BMC.
const DefaultTimeout = 5 * time.Second

// _maxBody bounds how much of an answer is read. A chassis resource is a
// few kilobytes.
const _maxBody = 4 << 20

const _chassisCollection = "/redfish/v1/Chassis"

// Options says which BMC to read and how.
type Options struct {
	// Endpoint is the BMC's address, such as "https://10.0.0.5". Required.
	Endpoint string
	// Chassis is the Id of the chassis to read, such as "1" or
	// "System.Embedded.1". Empty means the first chassis that reports
	// power.
	Chassis string
	// Source is where to read the power from. Empty means SourceAuto.
	Source Source
	// Username and Password are sent as HTTP basic authentication. Empty
	// means none.
	Username, Password string
	// Timeout bounds one request. Zero means DefaultTimeout.
	Timeout time.Duration
	// CAFile is a PEM file with the certificate authority that signed the
	// BMC's certificate. Empty means the system's.
	CAFile string
	// InsecureSkipVerify accepts any certificate. Most BMCs ship with a
	// self-signed one.
	InsecureSkipVerify bool
}

// Client reads one BMC. It is safe for concurrent use.
type Client struct {
	base    *url.URL
	opts    Options
	http    *http.Client
	mu      sync.Mutex
	timeout time.Duration
	// found is the chassis and source that last gave a reading, tried
	// first the next time.
	found *target
}

// target is one place a reading can come from.
type target struct {
	chassis string // the chassis resource's path
	source  Source
}

// New returns a client for the BMC that opts names. It does not connect.
func New(opts Options) (*Client, error) {
	if opts.Endpoint == "" {
		return nil, errors.New("redfish: endpoint: required")
	}
	base, err := url.Parse(strings.TrimRight(opts.Endpoint, "/"))
	if err != nil {
		return nil, fmt.Errorf("redfish: endpoint: %w", err)
	}
	if (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, fmt.Errorf("redfish: endpoint %q: must be an http or https URL", opts.Endpoint)
	}
	switch opts.Source {
	case "":
		opts.Source = SourceAuto
	case SourceAuto, SourceEnvironmentMetrics, SourcePower, SourcePowerSupplies:
	default:
		return nil, fmt.Errorf("redfish: source %q: must be %q, %q, %q or %q", opts.Source,
			SourceAuto, SourceEnvironmentMetrics, SourcePower, SourcePowerSupplies)
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: opts.InsecureSkipVerify} //nolint:gosec // the operator's choice, for a BMC with a self-signed certificate
	if opts.CAFile != "" {
		pem, err := os.ReadFile(opts.CAFile)
		if err != nil {
			return nil, fmt.Errorf("redfish: CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("redfish: CA file %s: no certificate in it", opts.CAFile)
		}
		tlsConfig.RootCAs = pool
	}
	return &Client{
		base:    base,
		opts:    opts,
		timeout: opts.Timeout,
		http: &http.Client{
			Transport: &http.Transport{TLSClientConfig: tlsConfig, MaxIdleConnsPerHost: 2, IdleConnTimeout: 2 * time.Minute},
			// A redirect would carry the credentials to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// SetTimeout changes the bound on one request. Zero or less means
// DefaultTimeout.
func (c *Client) SetTimeout(d time.Duration) {
	if d <= 0 {
		d = DefaultTimeout
	}
	c.mu.Lock()
	c.timeout = d
	c.mu.Unlock()
}

// Reading is one reading of a server's power.
type Reading struct {
	// PowerMW is the power the chassis draws, in milliwatts.
	PowerMW int64
	// Chassis is the path of the chassis resource it was read from.
	Chassis string
	// Source is the resource it was read from.
	Source Source
}

// Read returns the power the server draws now. The first call finds the
// chassis and the resource that report it; later calls go straight there,
// and look again only if that stops working.
func (c *Client) Read(ctx context.Context) (Reading, error) {
	c.mu.Lock()
	found := c.found
	c.mu.Unlock()

	if found != nil {
		if mw, err := c.readSource(ctx, found.chassis, found.source); err == nil {
			return Reading{PowerMW: mw, Chassis: found.chassis, Source: found.source}, nil
		}
		if ctx.Err() != nil {
			return Reading{}, ctx.Err()
		}
	}

	r, err := c.discover(ctx)
	c.mu.Lock()
	if err == nil {
		c.found = &target{chassis: r.Chassis, source: r.Source}
	} else {
		c.found = nil
	}
	c.mu.Unlock()
	return r, err
}

// discover tries every chassis and source allowed by the options and
// returns the first reading.
func (c *Client) discover(ctx context.Context) (Reading, error) {
	var chassis []string
	if c.opts.Chassis != "" {
		chassis = []string{_chassisCollection + "/" + url.PathEscape(c.opts.Chassis)}
	} else {
		var coll collection
		if err := c.get(ctx, _chassisCollection, &coll); err != nil {
			return Reading{}, err
		}
		for _, m := range coll.Members {
			if m.ID != "" {
				chassis = append(chassis, m.ID)
			}
		}
		if len(chassis) == 0 {
			return Reading{}, fmt.Errorf("redfish: %s lists no chassis", c.base)
		}
	}

	sources := []Source{c.opts.Source}
	if c.opts.Source == SourceAuto {
		sources = []Source{SourceEnvironmentMetrics, SourcePower, SourcePowerSupplies}
	}

	var errs []error
	for _, ch := range chassis {
		for _, src := range sources {
			mw, err := c.readSource(ctx, ch, src)
			if err == nil {
				return Reading{PowerMW: mw, Chassis: ch, Source: src}, nil
			}
			if ctx.Err() != nil {
				return Reading{}, ctx.Err()
			}
			errs = append(errs, err)
		}
	}
	return Reading{}, fmt.Errorf("redfish: no power reading from %s: %w", c.base, errors.Join(errs...))
}

// The parts of the Redfish resources the client reads.
type (
	link struct {
		ID string `json:"@odata.id"`
	}
	collection struct {
		Members []link `json:"Members"`
	}
	chassisResource struct {
		EnvironmentMetrics link `json:"EnvironmentMetrics"`
		Power              link `json:"Power"`
		PowerSubsystem     link `json:"PowerSubsystem"`
	}
	sensor struct {
		Reading *float64 `json:"Reading"`
	}
	environmentMetrics struct {
		PowerWatts sensor `json:"PowerWatts"`
	}
	power struct {
		PowerControl []struct {
			PowerConsumedWatts *float64 `json:"PowerConsumedWatts"`
		} `json:"PowerControl"`
	}
	powerSubsystem struct {
		PowerSupplies link `json:"PowerSupplies"`
	}
	powerSupply struct {
		Metrics link `json:"Metrics"`
	}
	powerSupplyMetrics struct {
		InputPowerWatts sensor `json:"InputPowerWatts"`
	}
)

// readSource reads the power of one chassis from one source.
func (c *Client) readSource(ctx context.Context, chassisPath string, src Source) (int64, error) {
	var ch chassisResource
	if err := c.get(ctx, chassisPath, &ch); err != nil {
		return 0, err
	}

	switch src {
	case SourceEnvironmentMetrics:
		if ch.EnvironmentMetrics.ID == "" {
			return 0, fmt.Errorf("%s: has no EnvironmentMetrics", chassisPath)
		}
		var em environmentMetrics
		if err := c.get(ctx, ch.EnvironmentMetrics.ID, &em); err != nil {
			return 0, err
		}
		return milliwatts(ch.EnvironmentMetrics.ID+": PowerWatts.Reading", em.PowerWatts.Reading)

	case SourcePower:
		if ch.Power.ID == "" {
			return 0, fmt.Errorf("%s: has no Power", chassisPath)
		}
		var p power
		if err := c.get(ctx, ch.Power.ID, &p); err != nil {
			return 0, err
		}
		if len(p.PowerControl) == 0 {
			return 0, fmt.Errorf("%s: has no PowerControl", ch.Power.ID)
		}
		return milliwatts(ch.Power.ID+": PowerControl[0].PowerConsumedWatts", p.PowerControl[0].PowerConsumedWatts)

	case SourcePowerSupplies:
		return c.readPowerSupplies(ctx, chassisPath, ch)

	default:
		return 0, fmt.Errorf("redfish: source %q: not known", src)
	}
}

// readPowerSupplies adds up the input power of the chassis's power
// supplies. A supply that reports none, such as an empty bay, counts as
// zero; at least one must report.
func (c *Client) readPowerSupplies(ctx context.Context, chassisPath string, ch chassisResource) (int64, error) {
	if ch.PowerSubsystem.ID == "" {
		return 0, fmt.Errorf("%s: has no PowerSubsystem", chassisPath)
	}
	var sub powerSubsystem
	if err := c.get(ctx, ch.PowerSubsystem.ID, &sub); err != nil {
		return 0, err
	}
	if sub.PowerSupplies.ID == "" {
		return 0, fmt.Errorf("%s: has no PowerSupplies", ch.PowerSubsystem.ID)
	}
	var supplies collection
	if err := c.get(ctx, sub.PowerSupplies.ID, &supplies); err != nil {
		return 0, err
	}

	var (
		total    int64
		reported int
	)
	for _, m := range supplies.Members {
		var ps powerSupply
		if err := c.get(ctx, m.ID, &ps); err != nil {
			return 0, err
		}
		if ps.Metrics.ID == "" {
			continue
		}
		var metrics powerSupplyMetrics
		if err := c.get(ctx, ps.Metrics.ID, &metrics); err != nil {
			return 0, err
		}
		if metrics.InputPowerWatts.Reading == nil {
			continue
		}
		mw, err := milliwatts(ps.Metrics.ID+": InputPowerWatts.Reading", metrics.InputPowerWatts.Reading)
		if err != nil {
			return 0, err
		}
		total += mw
		reported++
	}
	if reported == 0 {
		return 0, fmt.Errorf("%s: no power supply reports its input power", sub.PowerSupplies.ID)
	}
	return total, nil
}

// _maxWatts is more than any one server draws; a reading above it is a
// fault of the BMC, not a measurement.
const _maxWatts = 1_000_000

// milliwatts converts a reading in watts. A BMC writes null for a sensor
// it cannot read.
func milliwatts(what string, watts *float64) (int64, error) {
	switch {
	case watts == nil:
		return 0, fmt.Errorf("%s: no reading", what)
	case math.IsNaN(*watts) || *watts < 0 || *watts > _maxWatts:
		return 0, fmt.Errorf("%s: %v W is not a power reading", what, *watts)
	}
	return int64(math.Round(*watts * 1000)), nil
}

// get reads the resource at path into out.
func (c *Client) get(parent context.Context, path string, out any) error {
	c.mu.Lock()
	timeout := c.timeout
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	// An @odata.id is a path on the same service. One that names another
	// host is not followed: the request carries the credentials.
	ref, err := url.Parse(path)
	if err != nil || ref.IsAbs() || ref.Host != "" || !strings.HasPrefix(ref.Path, "/") {
		return fmt.Errorf("redfish: %q: not a path on the BMC", path)
	}
	target := *c.base
	target.Path = strings.TrimRight(c.base.Path, "/") + ref.Path
	target.RawQuery = ref.RawQuery

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return fmt.Errorf("redfish: %s: %w", path, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("OData-Version", "4.0")
	if c.opts.Username != "" || c.opts.Password != "" {
		req.SetBasicAuth(c.opts.Username, c.opts.Password)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("redfish: GET %s: %w", target.Redacted(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, _maxBody))
	if err != nil {
		return fmt.Errorf("redfish: GET %s: %w", target.Redacted(), err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("redfish: GET %s: %s", target.Redacted(), resp.Status)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("redfish: GET %s: %w", target.Redacted(), err)
	}
	return nil
}
