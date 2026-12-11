// Package nodeagent is the node agent's loop: discover the node's GPUs,
// register them with the inventory manager, then report a sample of every
// GPU at the interval the inventory manager asks for. Each report's answer
// carries the limits wanted for the node's GPUs; limits.go says what the
// agent does with them.
package nodeagent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/gpu"
	"github.com/baazhq/wattplane/internal/kube"
)

// Defaults for Config.
const (
	// DefaultReportInterval is used when the inventory manager names no
	// interval.
	DefaultReportInterval = 2 * time.Second
	// DefaultRediscoverInterval is how often the agent looks for a change
	// in the node and its GPUs.
	DefaultRediscoverInterval = 30 * time.Second
	// DefaultCallTimeout bounds one call to the inventory manager or the
	// GPU backend.
	DefaultCallTimeout = 5 * time.Second
)

// Registration is retried after _retryMin, then twice as long each time, up
// to _retryMax.
const (
	_retryMin = time.Second
	_retryMax = 30 * time.Second
)

// Config holds the agent's settings. A zero duration means its default.
type Config struct {
	// Cluster is the name of the Kubernetes cluster the node is in.
	// Required.
	Cluster string
	// NodeName is the Kubernetes node name. Required.
	NodeName string
	// BasePowerMW is everything on the node that is not a GPU.
	BasePowerMW  int64
	AgentVersion string
	// LimitMode says what the agent does with the limits it is handed.
	// Empty means ModeRecommend.
	LimitMode LimitMode

	// RediscoverInterval is how often the agent lists the GPUs again and
	// registers again if they changed.
	RediscoverInterval time.Duration
	// CallTimeout bounds one call to the inventory manager or the backend.
	CallTimeout time.Duration
	// RetryInterval is the wait before the first retry of a registration
	// that did not go through.
	RetryInterval time.Duration

	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Logf logs one line. Nil means log.Printf.
	Logf func(format string, args ...any)
}

// NodeReader reads a node's labels and kernel version from Kubernetes.
// *kube.Client is one.
type NodeReader interface {
	Node(ctx context.Context, name string) (kube.Node, error)
}

// Agent registers one node's GPUs and reports their samples.
type Agent struct {
	client  inventoryv1.AgentServiceClient
	nodes   NodeReader
	backend gpu.Backend
	cfg     Config

	// registered and registeredNode are the GPU list and the node of the
	// last registration that went through.
	registered     []gpu.Info
	registeredNode kube.Node
	// reportFailing is true while reports are not going through, so that
	// an outage is logged when it starts and ends, not on every tick.
	reportFailing bool

	// setter sets limits in ModeAutonomous. Nil in ModeRecommend.
	setter gpu.LimitSetter
	// noted is the last thing logged about each GPU's wanted limit, by
	// UUID, so that the same thing is not logged again on every tick.
	noted map[string]limitNote
}

// New returns an agent that reads its node from nodes and its GPUs from
// backend, and calls client.
func New(client inventoryv1.AgentServiceClient, nodes NodeReader, backend gpu.Backend, cfg Config) (*Agent, error) {
	switch {
	case cfg.Cluster == "":
		return nil, errors.New("cluster name: required")
	case cfg.NodeName == "":
		return nil, errors.New("node name: required")
	case cfg.BasePowerMW < 0:
		return nil, errors.New("base power: must not be negative")
	}
	if cfg.RediscoverInterval <= 0 {
		cfg.RediscoverInterval = DefaultRediscoverInterval
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = DefaultCallTimeout
	}
	if cfg.RetryInterval <= 0 {
		cfg.RetryInterval = _retryMin
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}

	a := &Agent{client: client, nodes: nodes, backend: backend, cfg: cfg, noted: make(map[string]limitNote)}
	switch cfg.LimitMode {
	case "":
		a.cfg.LimitMode = ModeRecommend
	case ModeRecommend:
	case ModeAutonomous:
		setter, ok := backend.(gpu.LimitSetter)
		if !ok {
			return nil, fmt.Errorf("limit mode %q: the GPU backend cannot set limits", cfg.LimitMode)
		}
		a.setter = setter
	default:
		return nil, fmt.Errorf("limit mode %q: must be %q or %q", cfg.LimitMode, ModeRecommend, ModeAutonomous)
	}
	return a, nil
}

// Run registers the node and reports samples until ctx is done. A call that
// does not go through is logged and tried again, so Run returns only when
// ctx ends, and then returns nil.
func (a *Agent) Run(ctx context.Context) error {
	interval, ok := a.registerUntilDone(ctx)
	if !ok {
		return nil
	}

	report := time.NewTicker(interval)
	defer report.Stop()
	rediscover := time.NewTicker(a.cfg.RediscoverInterval)
	defer rediscover.Stop()

	for {
		registerAgain := false
		select {
		case <-ctx.Done():
			return nil
		case <-rediscover.C:
			registerAgain = a.changed(ctx)
		case <-report.C:
			registerAgain = a.report(ctx)
		}
		if !registerAgain {
			continue
		}

		next, ok := a.registerUntilDone(ctx)
		if !ok {
			return nil
		}
		if next != interval {
			interval = next
			report.Reset(interval)
		}
	}
}

// registerUntilDone registers the node, trying again until it goes through.
// It returns the report interval, or false if ctx ended first.
func (a *Agent) registerUntilDone(ctx context.Context) (time.Duration, bool) {
	wait := a.cfg.RetryInterval
	for {
		interval, err := a.register(ctx)
		if err == nil {
			return interval, true
		}
		if ctx.Err() != nil {
			return 0, false
		}
		a.cfg.Logf("register node: %v; trying again in %s", err, wait)

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, false
		case <-timer.C:
		}
		wait = min(2*wait, max(_retryMax, a.cfg.RetryInterval))
	}
}

// register reads the node, discovers its GPUs and sends both to the
// inventory manager. It returns how often to report.
func (a *Agent) register(ctx context.Context) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, a.cfg.CallTimeout)
	defer cancel()

	node, err := a.nodes.Node(ctx, a.cfg.NodeName)
	if err != nil {
		return 0, err
	}
	infos, err := a.backend.Discover(ctx)
	if err != nil {
		return 0, fmt.Errorf("discover GPUs: %w", err)
	}

	req := &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{
			Cluster:       a.cfg.Cluster,
			Name:          a.cfg.NodeName,
			Labels:        node.Labels,
			KernelVersion: node.KernelVersion,
			DriverVersion: driverVersion(node.Labels),
			AgentVersion:  a.cfg.AgentVersion,
			BasePowerMw:   a.cfg.BasePowerMW,
			LimitMode:     protoLimitMode(a.cfg.LimitMode),
		},
		Gpus: make([]*inventoryv1.GpuInfo, len(infos)),
	}
	for i, g := range infos {
		req.Gpus[i] = &inventoryv1.GpuInfo{
			Uuid:           g.UUID,
			Index:          int32(g.Index),
			Model:          g.Model,
			PciBusId:       g.PCIBusID,
			MemoryBytes:    g.MemoryBytes,
			MinLimitMw:     g.MinLimitMW,
			MaxLimitMw:     g.MaxLimitMW,
			DefaultLimitMw: g.DefaultLimitMW,
			SafeLimitMw:    g.SafeLimitMW,
		}
	}

	resp, err := a.client.RegisterNode(ctx, req)
	if err != nil {
		return 0, err
	}
	a.registered = infos
	a.registeredNode = node

	interval := resp.GetReportInterval().AsDuration()
	if interval <= 0 {
		interval = DefaultReportInterval
	}
	a.cfg.Logf("registered node %s/%s with %d GPUs; reporting every %s",
		a.cfg.Cluster, a.cfg.NodeName, len(infos), interval)
	return interval, nil
}

// changed reads the node and lists its GPUs again, and says whether either
// differs from what was registered.
func (a *Agent) changed(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, a.cfg.CallTimeout)
	defer cancel()

	node, err := a.nodes.Node(ctx, a.cfg.NodeName)
	if err == nil {
		var infos []gpu.Info
		if infos, err = a.backend.Discover(ctx); err == nil {
			if slices.Equal(infos, a.registered) &&
				node.KernelVersion == a.registeredNode.KernelVersion &&
				maps.Equal(node.Labels, a.registeredNode.Labels) {
				return false
			}
			a.cfg.Logf("the node or its GPUs changed; registering again")
			return true
		}
		err = fmt.Errorf("discover GPUs: %w", err)
	}
	// A call cut short because the agent is stopping is not a failure.
	if parent.Err() == nil {
		a.cfg.Logf("look for changes: %v", err)
	}
	return false
}

// report samples every GPU and sends the samples to the inventory manager.
// It returns true if the inventory manager asked the agent to register
// again.
func (a *Agent) report(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, a.cfg.CallTimeout)
	defer cancel()

	resp, samples, err := a.sendSamples(ctx)
	if err != nil {
		// A call cut short because the agent is stopping is not a failure.
		if parent.Err() == nil && !a.reportFailing {
			a.reportFailing = true
			a.cfg.Logf("report samples: %v; trying again every interval", err)
		}
		return false
	}
	if a.reportFailing {
		a.reportFailing = false
		a.cfg.Logf("reporting samples again")
	}

	if resp.GetRegisterRequired() {
		a.cfg.Logf("the inventory manager asked for a new registration")
		return true
	}
	a.handleLimits(ctx, resp, samples)
	return false
}

func (a *Agent) sendSamples(ctx context.Context) (*inventoryv1.ReportSamplesResponse, []gpu.Sample, error) {
	samples, err := a.backend.Sample(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("sample GPUs: %w", err)
	}

	req := &inventoryv1.ReportSamplesRequest{
		Cluster:   a.cfg.Cluster,
		NodeName:  a.cfg.NodeName,
		SampledAt: timestamppb.New(a.cfg.Now()),
		Samples:   make([]*inventoryv1.GpuSample, len(samples)),
	}
	for i, s := range samples {
		req.Samples[i] = &inventoryv1.GpuSample{
			Uuid:            s.UUID,
			PowerDrawMw:     s.PowerDrawMW,
			EnforcedLimitMw: s.EnforcedLimitMW,
			UtilizationPct:  s.UtilizationPct,
			EnergyMj:        s.EnergyMJ,
		}
	}
	resp, err := a.client.ReportSamples(ctx, req)
	return resp, samples, err
}

// The labels the GPU operator's feature discovery puts on a node for its
// driver version: one with the whole version, or older, one per part.
const (
	_driverFullLabel  = "nvidia.com/cuda.driver-version.full"
	_driverMajorLabel = "nvidia.com/cuda.driver.major"
	_driverMinorLabel = "nvidia.com/cuda.driver.minor"
	_driverRevLabel   = "nvidia.com/cuda.driver.rev"
)

// driverVersion returns the GPU driver version from a node's labels, or ""
// if the labels do not say.
func driverVersion(labels map[string]string) string {
	if v := labels[_driverFullLabel]; v != "" {
		return v
	}
	v := labels[_driverMajorLabel]
	if v == "" {
		return ""
	}
	for _, key := range []string{_driverMinorLabel, _driverRevLabel} {
		if part := labels[key]; part != "" {
			v += "." + part
		}
	}
	return v
}
