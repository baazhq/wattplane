// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package nodeagent is the node agent's loop: discover the node's GPUs,
// register them with the inventory manager, then report a sample of every
// GPU at the interval the inventory manager asks for. Each report's answer
// carries the limits wanted for the node's GPUs, and the settings in force;
// limits.go says what the agent does with the limits, settings.go with the
// settings.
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

// A registration that did not go through is retried after
// DefaultRetryInterval, then twice as long each time, up to
// DefaultRetryMax.
const (
	DefaultRetryInterval = time.Second
	DefaultRetryMax      = 30 * time.Second
)

// Config holds what the agent starts with. A zero duration means its
// default. LimitMode, RediscoverInterval, CallTimeout and NodePowerInterval
// are also settings
// of the site: a value stored in the inventory manager takes their place
// while it is stored.
type Config struct {
	// Cluster is the name of the Kubernetes cluster the node is in.
	// Required.
	Cluster string
	// NodeName is the Kubernetes node name. Required.
	NodeName string
	// BasePowerMW is everything on the node that is not a GPU, in
	// milliwatts. With NodePower it is only what the agent reports until
	// the BMC gives its first reading.
	BasePowerMW int64
	// NodePower reads the power of the whole server from its BMC. The
	// agent then works out the base power from each reading. Nil means the
	// base power is BasePowerMW and never changes.
	NodePower PowerReader
	// NodePowerInterval is how often NodePower is read.
	NodePowerInterval time.Duration
	// GPUPowerExcluded says that NodePower's reading does not count the
	// node's GPUs, so the reading is the base power as it is. True for
	// GPUs with a power feed the BMC does not measure, and for fake GPUs.
	// When false, what the GPUs draw is taken off the reading.
	GPUPowerExcluded bool
	AgentVersion     string
	// LimitMode says what the agent does with the limits it is handed.
	// Empty means ModeRecommend.
	LimitMode LimitMode
	// NoLimitSetter says that the backend has no way to set a limit, even
	// if it has the method for it. The agent then never leaves
	// ModeRecommend, whatever the settings say.
	NoLimitSetter bool
	// SimulatedPower says that the backend makes up the power the GPUs
	// draw, because they are not real GPUs. The agent only reports it.
	SimulatedPower bool
	// TestSwitch says that the GPUs are simulated and reported as real,
	// for tests. The agent only reports it.
	TestSwitch bool
	// Uninstalling is asked once, when the agent has been told to stop: is
	// the agent being uninstalled? Only on true, with no error, does the
	// agent set every GPU to its default limit before it stops. Nil means
	// the agent never does.
	Uninstalling func(ctx context.Context) (bool, error)
	// StopTimeout bounds asking Uninstalling and putting the limits back.
	StopTimeout time.Duration

	// RediscoverInterval is how often the agent lists the GPUs again and
	// registers again if they changed.
	RediscoverInterval time.Duration
	// CallTimeout bounds one call to the inventory manager or the backend.
	CallTimeout time.Duration
	// RetryInterval is the wait before the first retry of a registration
	// that did not go through.
	RetryInterval time.Duration
	// RetryMax is the longest wait between retries of a registration. The
	// wait doubles from RetryInterval up to it.
	RetryMax time.Duration

	// Pods reads the labels of the pods using the node's GPUs, for their
	// workload class. Nil means no pod is read and every GPU is flexible.
	Pods PodReader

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
	// cfg is the configuration in force: base with the settings the
	// inventory manager last sent put over it.
	cfg Config
	// base is the configuration the agent was started with.
	base Config
	// reportInterval is how often the agent reports.
	reportInterval time.Duration
	// siteSafeMW is the site's safe limit from the settings. Zero means
	// each GPU's own.
	siteSafeMW int64
	// modeRefused is true once the agent has logged that it cannot do the
	// autonomous mode the settings ask for.
	modeRefused bool

	// registered and registeredNode are the GPU list and the node of the
	// last registration that went through.
	registered     []gpu.Info
	registeredNode kube.Node
	// reportFailing is true while reports are not going through, so that
	// an outage is logged when it starts and ends, not on every tick.
	reportFailing bool

	// power reads the server's power from its BMC. Nil if the base power
	// is a fixed value.
	power *nodePower
	// measured is the base power last worked out from a BMC reading. Nil
	// until there is one.
	measured *inventoryv1.NodePower

	// classes works out each GPU's workload class from its pod's labels.
	classes *classes

	// setter sets limits in ModeAutonomous. Nil if the backend cannot set
	// limits; the agent then stays in ModeRecommend.
	setter gpu.LimitSetter
	// limitsSet says that the agent set a limit since it last reported.
	limitsSet bool
	// validUntil is when the limits last handed to the agent run out. The
	// zero time means they are not in force.
	validUntil time.Time
	// expired is true while the agent holds its GPUs at the safe limit
	// because the limits ran out.
	expired bool
	// noted is the last thing logged about each GPU's wanted limit, by
	// UUID, so that the same thing is not logged again on every tick.
	noted map[string]limitNote
	// limitErr is what the driver said when it refused the last limit the
	// agent tried to set on a GPU, by UUID. A GPU whose last set went
	// through has no entry. It is reported with the GPU's sample.
	limitErr map[string]string
	// restored is the GPUs dealt with since the agent entered
	// ModeRestore, by UUID: each is put back to its default limit once.
	restored map[string]struct{}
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
	if cfg.NodePowerInterval <= 0 {
		cfg.NodePowerInterval = DefaultNodePowerInterval
	}
	if cfg.RetryInterval <= 0 {
		cfg.RetryInterval = DefaultRetryInterval
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = DefaultRetryMax
	}
	if cfg.StopTimeout <= 0 {
		cfg.StopTimeout = DefaultStopTimeout
	}
	// A first wait longer than the longest wait is the longest wait.
	cfg.RetryMax = max(cfg.RetryMax, cfg.RetryInterval)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}

	a := &Agent{
		client: client, nodes: nodes, backend: backend,
		noted:          make(map[string]limitNote),
		limitErr:       make(map[string]string),
		restored:       make(map[string]struct{}),
		reportInterval: DefaultReportInterval,
	}
	if !cfg.NoLimitSetter {
		a.setter, _ = backend.(gpu.LimitSetter)
	}
	switch cfg.LimitMode {
	case "":
		cfg.LimitMode = ModeRecommend
	case ModeRecommend:
	case ModeAutonomous, ModeRestore:
		if a.setter == nil {
			return nil, fmt.Errorf("limit mode %q: the GPU backend cannot set limits", cfg.LimitMode)
		}
	default:
		return nil, fmt.Errorf("limit mode %q: must be %q, %q or %q", cfg.LimitMode, ModeRecommend, ModeAutonomous, ModeRestore)
	}
	if cfg.NodePower != nil {
		a.power = newNodePower(cfg.NodePower, cfg.NodePowerInterval, cfg.Now, cfg.Logf)
	}
	a.classes = newClasses(cfg.Pods, cfg.Logf)
	a.cfg, a.base = cfg, cfg
	return a, nil
}

// Run registers the node and reports samples until ctx is done. A call that
// does not go through is logged and tried again, so Run returns only when
// ctx ends, and then returns nil.
//
// Before it returns it asks whether the agent is being uninstalled, and if
// so puts every GPU back to its default limit. In every other case it
// leaves the limits as they are: see restore.go.
func (a *Agent) Run(ctx context.Context) error {
	err := a.run(ctx)
	a.restoreOnUninstall()
	return err
}

func (a *Agent) run(ctx context.Context) error {
	if a.power != nil {
		ctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.power.run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()
	}
	if !a.registerUntilDone(ctx) {
		return nil
	}

	interval, rediscoverEvery := a.reportInterval, a.cfg.RediscoverInterval
	report := time.NewTicker(interval)
	defer report.Stop()
	rediscover := time.NewTicker(rediscoverEvery)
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
		// What a report changed is reported at once, not an interval
		// later: after a new limit mode the agent registers and reports
		// again to act in it, and after it set a limit it reports again
		// so that the inventory manager sees the GPU enforce it.
		again := registerAgain || a.takeLimitsSet()
		if registerAgain && !a.registerUntilDone(ctx) {
			return nil
		}
		for range _followUps {
			if !again || ctx.Err() != nil {
				break
			}
			if a.report(ctx) && !a.registerUntilDone(ctx) {
				return nil
			}
			again = a.takeLimitsSet()
		}
		a.limitsSet = false

		// A report's or a registration's answer may have changed either
		// interval.
		if a.reportInterval != interval {
			interval = a.reportInterval
			report.Reset(interval)
		}
		if a.cfg.RediscoverInterval != rediscoverEvery {
			rediscoverEvery = a.cfg.RediscoverInterval
			rediscover.Reset(rediscoverEvery)
		}
	}
}

// registerUntilDone registers the node, trying again until it goes through.
// It returns false if ctx ended first.
func (a *Agent) registerUntilDone(ctx context.Context) bool {
	wait := a.cfg.RetryInterval
	for {
		err := a.register(ctx)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		a.cfg.Logf("register node: %v; trying again in %s", err, wait)

		if !a.waitHoldingSafe(ctx, wait) {
			return false
		}
		wait = min(2*wait, a.cfg.RetryMax)
	}
}

// waitHoldingSafe waits for d, or returns false if ctx ends first. No
// report runs meanwhile, so it looks once per report interval whether the
// limits have run out, as a report would.
func (a *Agent) waitHoldingSafe(ctx context.Context, d time.Duration) bool {
	for d > 0 {
		step := min(d, a.reportInterval)
		timer := time.NewTimer(step)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		d -= step
		a.holdSafeIfExpired(ctx, nil)
	}
	return true
}

// register reads the node, discovers its GPUs and sends both to the
// inventory manager. The answer says how often to report.
func (a *Agent) register(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, a.cfg.CallTimeout)
	defer cancel()

	node, err := a.nodes.Node(ctx, a.cfg.NodeName)
	if err != nil {
		return err
	}
	infos, err := a.backend.Discover(ctx)
	if err != nil {
		return fmt.Errorf("discover GPUs: %w", err)
	}

	req := &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{
			Cluster:         a.cfg.Cluster,
			Name:            a.cfg.NodeName,
			Labels:          node.Labels,
			KernelVersion:   node.KernelVersion,
			DriverVersion:   driverVersion(node.Labels),
			AgentVersion:    a.cfg.AgentVersion,
			BasePowerMw:     a.cfg.BasePowerMW,
			BasePowerSource: inventoryv1.BasePowerSource_BASE_POWER_SOURCE_STATIC,
			LimitMode:       protoLimitMode(a.cfg.LimitMode),
			SimulatedPower:  a.cfg.SimulatedPower,
			TestSwitch:      a.cfg.TestSwitch,
			CanSetLimits:    a.setter != nil,
		},
		Gpus: make([]*inventoryv1.GpuInfo, len(infos)),
	}
	// A registration replaces the node's row, so it carries the base power
	// last worked out from the BMC, not the configured one.
	if m := a.measured; m != nil {
		req.Node.BasePowerMw = m.GetBasePowerMw()
		req.Node.BasePowerSource = inventoryv1.BasePowerSource_BASE_POWER_SOURCE_BMC
		req.Node.TotalPowerMw = m.GetTotalPowerMw()
		req.Node.BasePowerReadAt = m.GetReadAt()
	}
	for i, g := range infos {
		req.Gpus[i] = &inventoryv1.GpuInfo{
			Uuid:             g.UUID,
			Index:            int32(g.Index),
			Model:            g.Model,
			PciBusId:         g.PCIBusID,
			MemoryBytes:      g.MemoryBytes,
			MinLimitMw:       g.MinLimitMW,
			MaxLimitMw:       g.MaxLimitMW,
			DefaultLimitMw:   g.DefaultLimitMW,
			SafeLimitMw:      g.SafeLimitMW,
			LimitRangeSource: inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_TABLE,
		}
		if g.LimitsFromDriver {
			req.Gpus[i].LimitRangeSource = inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_DRIVER
		}
	}

	sentMode := a.cfg.LimitMode
	resp, err := a.client.RegisterNode(ctx, req)
	if err != nil {
		return err
	}
	a.registered = infos
	a.registeredNode = node
	// What is remembered about a GPU that has left the node is dropped.
	present := make(map[string]struct{}, len(infos))
	for _, g := range infos {
		present[g.UUID] = struct{}{}
	}
	for uuid := range a.limitErr {
		if _, ok := present[uuid]; !ok {
			delete(a.limitErr, uuid)
		}
	}
	for uuid := range a.restored {
		if _, ok := present[uuid]; !ok {
			delete(a.restored, uuid)
		}
	}

	// An inventory manager that sends no settings still names the interval.
	a.reportInterval = DefaultReportInterval
	if d := resp.GetReportInterval().AsDuration(); d > 0 {
		a.reportInterval = d
	}
	modeChanged := a.applySettings(resp.GetSettings())
	a.cfg.Logf("registered node %s/%s with %d GPUs in %s mode; reporting every %s",
		a.cfg.Cluster, a.cfg.NodeName, len(infos), sentMode, a.reportInterval)
	if modeChanged {
		// The registration just sent names the mode the agent had before
		// it read the settings. The settings are now applied, so the
		// second registration is the last.
		return a.register(parent)
	}
	return nil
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
		// A restore under way needs no word from the inventory manager.
		if a.cfg.LimitMode == ModeRestore && samples != nil && parent.Err() == nil {
			a.restoreDefaults(parent, samples)
		}
		// Limits the agent holds stay in force until they run out.
		a.holdSafeIfExpired(parent, samples)
		return false
	}
	if a.reportFailing {
		a.reportFailing = false
		a.cfg.Logf("reporting samples again")
	}

	registerAgain := a.applySettings(resp.GetSettings())
	if resp.GetRegisterRequired() {
		a.cfg.Logf("the inventory manager asked for a new registration")
		registerAgain = true
	}

	a.validUntil = time.Time{}
	if valid := resp.GetLimitsValidFor().AsDuration(); valid > 0 {
		a.validUntil = a.cfg.Now().Add(valid)
	}
	if a.cfg.LimitMode == ModeRestore {
		// Whether or not the limits are in force: a default limit needs
		// nobody to vouch for the supply. After it the agent acts on no
		// wanted limit and holds no safe limit.
		a.restoreDefaults(ctx, samples)
		return registerAgain
	}
	if a.holdSafeIfExpired(parent, samples) || registerAgain {
		return registerAgain
	}
	a.handleLimits(ctx, resp, samples)
	return false
}

// _followUps is the most reports the agent makes at once after a report
// that changed something: one to act in a new limit mode, one to show the
// limits it then set.
const _followUps = 2

// takeLimitsSet says whether the agent set a limit since it was last
// asked.
func (a *Agent) takeLimitsSet() bool {
	set := a.limitsSet
	a.limitsSet = false
	return set
}

// sendSamples samples every GPU and reports the samples. The samples are
// returned even if the report does not go through.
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
	// A pod's labels are read again as often as the node is looked at.
	a.classes.every = a.cfg.RediscoverInterval
	works := a.classes.workOf(ctx, a.cfg.Now(), samples)
	for i, s := range samples {
		req.Samples[i] = &inventoryv1.GpuSample{
			Uuid:            s.UUID,
			PowerDrawMw:     s.PowerDrawMW,
			EnforcedLimitMw: s.EnforcedLimitMW,
			UtilizationPct:  s.UtilizationPct,
			EnergyMj:        s.EnergyMJ,
			WorkloadClass:   works[i].class,
			PodNamespace:    works[i].pod.Namespace,
			PodName:         works[i].pod.Name,
			LimitError:      a.limitErr[s.UUID],
		}
	}
	req.NodePower = a.measurePower(samples)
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
