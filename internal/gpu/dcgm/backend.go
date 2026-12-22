// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package dcgm is the GPU backend that reads a node's GPUs from the DCGM
// exporter running on that node. On a real node that is NVIDIA's
// dcgm-exporter; on a development cluster it is the exporter of the fake GPU
// operator (github.com/run-ai/fake-gpu-operator), which serves the same
// metric names for GPUs that do not exist.
//
// Each GPU's UUID, index, model, memory and utilization come from the
// exporter. The exporter is read-only and does not export the power limits a
// GPU accepts. With Options.Driver, which is NVML, the backend reads those
// limits and the enforced limit from the GPU's driver and sets limits
// through it. Without a driver the limits come from a table by product
// (Profiles).
//
// The fake operator's exporter reports no power at all. With
// Options.SimulatePower the backend makes up each GPU's draw and energy
// counter, and its enforced limit too when there is no driver. That is the
// only simulated part.
package dcgm

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/baazhq/wattplane/internal/gpu"
)

// The exporter's labels on every per-GPU metric.
const (
	_labelUUID  = "UUID"
	_labelIndex = "gpu"
	_labelModel = "modelName"
	_labelPCI   = "pci_bus_id"
	// The pod using the GPU. Both are empty on a GPU no pod uses.
	_labelNamespace = "namespace"
	_labelPod       = "pod"
)

// quantity is something the backend reads about a GPU.
type quantity int

const (
	_utilizationPct quantity = iota + 1
	_memUsedBytes
	_memFreeBytes
	_memTotalBytes
	_drawMW
	_enforcedLimitMW
	_energyMJ
)

// _metrics maps the exporter's metric names to what they measure and the
// factor that turns the exported unit into ours. The exporter renamed its
// metrics to carry their unit; both generations are listed.
var _metrics = map[string]struct {
	what  quantity
	scale float64
}{
	"DCGM_FI_DEV_GPU_UTIL":                         {_utilizationPct, 1},
	"DCGM_FI_DEV_GPU_UTIL_RATIO":                   {_utilizationPct, 100},
	"DCGM_FI_DEV_FB_USED":                          {_memUsedBytes, 1 << 20},
	"DCGM_FI_DEV_FB_USED_BYTES":                    {_memUsedBytes, 1},
	"DCGM_FI_DEV_FB_FREE":                          {_memFreeBytes, 1 << 20},
	"DCGM_FI_DEV_FB_FREE_BYTES":                    {_memFreeBytes, 1},
	"DCGM_FI_DEV_FB_CAPACITY_BYTES":                {_memTotalBytes, 1},
	"DCGM_FI_DEV_POWER_USAGE":                      {_drawMW, 1000},
	"DCGM_FI_DEV_BOARD_POWER_WATTS":                {_drawMW, 1000},
	"DCGM_FI_DEV_ENFORCED_POWER_LIMIT":             {_enforcedLimitMW, 1000},
	"DCGM_FI_DEV_BOARD_POWER_LIMIT_ENFORCED_WATTS": {_enforcedLimitMW, 1000},
	"DCGM_FI_DEV_TOTAL_ENERGY_CONSUMPTION":         {_energyMJ, 1},
	"DCGM_FI_DEV_GPU_ENERGY_JOULES_TOTAL":          {_energyMJ, 1000},
}

// Scraper fetches the exporter's metrics page.
type Scraper interface {
	Scrape(ctx context.Context) ([]byte, error)
}

// Options says how the backend fills in what the exporter does not report.
type Options struct {
	// Profiles is the power figures of each GPU product. Required.
	Profiles Profiles
	// Driver reads the limits a GPU accepts and the limit it enforces, and
	// sets limits. Nil means the limits come from Profiles and a limit can
	// be set only on simulated power.
	Driver gpu.Driver
	// SimulatePower makes the backend simulate each GPU's draw, enforced
	// limit and energy counter, for an exporter that reports no power.
	SimulatePower bool
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

var (
	_ gpu.Backend     = (*Backend)(nil)
	_ gpu.LimitSetter = (*Backend)(nil)
)

// ErrNoWritePath means the backend has no way to set a limit: it has no
// driver and its power is not simulated.
var ErrNoWritePath = errors.New("no way to set a GPU power limit: NVML is off")

// Backend reads one node's GPUs from its DCGM exporter.
type Backend struct {
	scraper Scraper
	opts    Options

	mu  sync.Mutex
	sim map[string]*simState // by GPU UUID; used when power is simulated
	// index is each GPU's index at the last scrape, by UUID. The driver
	// needs it for a GPU it does not know by UUID.
	index map[string]int
}

// simState is the simulated power of one GPU.
type simState struct {
	enforcedMW int64
	// The energy counter, and when it was last brought up to date.
	energyMJ  float64
	countedAt time.Time
}

// reading is what one scrape says about one GPU.
type reading struct {
	uuid   string
	index  int
	model  string
	pciBus string
	// pods is every pod using the GPU, ordered by namespace and then name.
	pods   []gpu.Pod
	values map[quantity]float64
}

// New returns a backend that reads through scraper.
func New(scraper Scraper, opts Options) (*Backend, error) {
	if len(opts.Profiles) == 0 {
		return nil, errors.New("power profiles: required")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Backend{scraper: scraper, opts: opts, sim: make(map[string]*simState), index: make(map[string]int)}, nil
}

// scrape reads the exporter and groups what it says by GPU, in index order.
func (b *Backend) scrape(ctx context.Context) ([]reading, error) {
	page, err := b.scraper.Scrape(ctx)
	if err != nil {
		return nil, fmt.Errorf("scrape the DCGM exporter: %w", err)
	}
	all, err := parseMetrics(page)
	if err != nil {
		return nil, fmt.Errorf("DCGM exporter: %w", err)
	}

	byUUID := make(map[string]*reading)
	for _, s := range all {
		m, known := _metrics[s.name]
		uuid := s.labels[_labelUUID]
		if !known || uuid == "" {
			continue
		}
		r, ok := byUUID[uuid]
		if !ok {
			index, err := strconv.Atoi(s.labels[_labelIndex])
			if err != nil || index < 0 {
				return nil, fmt.Errorf("DCGM exporter: GPU %s has index %q", uuid, s.labels[_labelIndex])
			}
			r = &reading{
				uuid:   uuid,
				index:  index,
				model:  s.labels[_labelModel],
				pciBus: s.labels[_labelPCI],
				values: make(map[quantity]float64),
			}
			byUUID[uuid] = r
		}
		// A GPU shared by several pods has one line per pod. Every pod is
		// kept, in an order that does not change from one scrape to the
		// next.
		if ns, pod := s.labels[_labelNamespace], s.labels[_labelPod]; pod != "" {
			r.addPod(gpu.Pod{Namespace: ns, Name: pod})
		}
		if math.IsNaN(s.value) || math.IsInf(s.value, 0) {
			continue
		}
		// A GPU shared by several pods has one line per pod. Each carries
		// the whole GPU's value, so the largest is kept.
		v := s.value * m.scale
		if old, seen := r.values[m.what]; !seen || v > old {
			r.values[m.what] = v
		}
	}

	out := make([]reading, 0, len(byUUID))
	for _, r := range byUUID {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].index != out[j].index {
			return out[i].index < out[j].index
		}
		return out[i].uuid < out[j].uuid
	})

	b.mu.Lock()
	clear(b.index)
	for _, r := range out {
		b.index[r.uuid] = r.index
	}
	b.mu.Unlock()
	return out, nil
}

// addPod puts p among the GPU's pods, keeping them ordered by namespace and
// then name. A pod already there is not added again: every metric names it.
func (r *reading) addPod(p gpu.Pod) {
	i := sort.Search(len(r.pods), func(i int) bool {
		q := r.pods[i]
		return q.Namespace > p.Namespace || (q.Namespace == p.Namespace && q.Name >= p.Name)
	})
	if i < len(r.pods) && r.pods[i] == p {
		return
	}
	r.pods = append(r.pods, gpu.Pod{})
	copy(r.pods[i+1:], r.pods[i:])
	r.pods[i] = p
}

// driverLimits reads a GPU's limits from the driver. It returns false if
// there is no driver or the GPU has no power limit, and the caller then
// falls back to the GPU's profile.
func (b *Backend) driverLimits(ctx context.Context, r reading) (gpu.Limits, bool, error) {
	if b.opts.Driver == nil {
		return gpu.Limits{}, false, nil
	}
	lim, err := b.opts.Driver.Limits(ctx, gpu.ID{UUID: r.uuid, Index: r.index})
	switch {
	case errors.Is(err, gpu.ErrLimitNotSupported):
		return gpu.Limits{}, false, nil
	case err != nil:
		return gpu.Limits{}, false, err
	}
	return lim, true, nil
}

// Discover implements gpu.Backend.
func (b *Backend) Discover(ctx context.Context) ([]gpu.Info, error) {
	readings, err := b.scrape(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]gpu.Info, len(readings))
	for i, r := range readings {
		prof, err := b.opts.Profiles.lookup(r.model)
		if err != nil {
			return nil, err
		}
		mem, ok := r.values[_memTotalBytes]
		if !ok {
			mem = r.values[_memUsedBytes] + r.values[_memFreeBytes]
		}
		out[i] = gpu.Info{
			UUID:           r.uuid,
			Index:          r.index,
			Model:          r.model,
			PCIBusID:       r.pciBus,
			MemoryBytes:    int64(mem),
			MinLimitMW:     prof.MinLimitMW,
			MaxLimitMW:     prof.MaxLimitMW,
			DefaultLimitMW: prof.DefaultLimitMW,
			SafeLimitMW:    prof.SafeLimitMW,
		}

		// What the driver says about the GPU in the node wins over the
		// table. The safe limit is not something a driver knows: it stays
		// the table's, moved into the GPU's real range.
		lim, ok, err := b.driverLimits(ctx, r)
		if err != nil {
			return nil, err
		}
		if ok && lim.MinMW > 0 && lim.MaxMW >= lim.MinMW {
			out[i].MinLimitMW = lim.MinMW
			out[i].MaxLimitMW = lim.MaxMW
			out[i].SafeLimitMW = min(max(prof.SafeLimitMW, lim.MinMW), lim.MaxMW)
			out[i].LimitsFromDriver = true
			if lim.DefaultMW > 0 {
				out[i].DefaultLimitMW = lim.DefaultMW
			}
		}
	}
	return out, nil
}

// Sample implements gpu.Backend.
func (b *Backend) Sample(ctx context.Context) ([]gpu.Sample, error) {
	readings, err := b.scrape(ctx)
	if err != nil {
		return nil, err
	}

	// The driver is asked before the lock is taken: it can be slow.
	enforced := make(map[string]int64, len(readings))
	for _, r := range readings {
		lim, ok, err := b.driverLimits(ctx, r)
		if err != nil {
			return nil, err
		}
		if ok && lim.EnforcedMW > 0 {
			enforced[r.uuid] = lim.EnforcedMW
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.opts.Now()
	out := make([]gpu.Sample, len(readings))
	present := make(map[string]struct{}, len(readings))
	for i, r := range readings {
		prof, err := b.opts.Profiles.lookup(r.model)
		if err != nil {
			return nil, err
		}
		s := gpu.Sample{
			UUID:           r.uuid,
			UtilizationPct: min(max(r.values[_utilizationPct], 0), 100),
			Pods:           r.pods,
		}
		if len(r.pods) > 0 {
			s.PodNamespace, s.PodName = r.pods[0].Namespace, r.pods[0].Name
		}
		limit, fromDriver := enforced[r.uuid]
		if b.opts.SimulatePower {
			b.simulate(&s, prof, now, limit)
		} else {
			if err := measured(&s, r, prof); err != nil {
				return nil, err
			}
			// The driver's read-back is the GPU's own word, and the
			// exporter often leaves the enforced limit out.
			if fromDriver {
				s.EnforcedLimitMW = limit
			}
		}
		out[i] = s
		present[r.uuid] = struct{}{}
	}

	// A GPU that left the node loses its simulated state, as a real one
	// loses its counter on a driver reload.
	for uuid := range b.sim {
		if _, ok := present[uuid]; !ok {
			delete(b.sim, uuid)
		}
	}
	return out, nil
}

// measured fills a sample's power from what the exporter reported.
func measured(s *gpu.Sample, r reading, prof Profile) error {
	draw, ok := r.values[_drawMW]
	if !ok {
		return fmt.Errorf("the DCGM exporter reports no power draw for GPU %s; "+
			"if its GPUs are fake, turn on power simulation", r.uuid)
	}
	s.PowerDrawMW = int64(math.Round(draw))
	s.EnergyMJ = uint64(max(r.values[_energyMJ], 0))

	// The exporter leaves the enforced limit out unless it is configured
	// to export it. Without it, the GPU is taken to be at its default.
	s.EnforcedLimitMW = prof.DefaultLimitMW
	if limit, ok := r.values[_enforcedLimitMW]; ok {
		s.EnforcedLimitMW = int64(math.Round(limit))
	}
	return nil
}

// simulate fills a sample's power for a GPU that reports none. The GPU
// enforces driverLimitMW, the limit read back from its driver. With no
// driver that is zero, and the GPU enforces its default limit until SetLimit
// changes it. It draws its idle power plus the utilization's share of the
// rest, held down to the enforced limit, and its energy counter grows by the
// draw over the time since the last sample.
func (b *Backend) simulate(s *gpu.Sample, prof Profile, now time.Time, driverLimitMW int64) {
	st, ok := b.sim[s.UUID]
	if !ok {
		st = &simState{enforcedMW: prof.DefaultLimitMW, countedAt: now}
		b.sim[s.UUID] = st
	}
	if driverLimitMW > 0 {
		st.enforcedMW = driverLimitMW
	}

	draw := prof.IdleMW + int64(math.Round(float64(prof.MaxLimitMW-prof.IdleMW)*s.UtilizationPct/100))
	draw = min(draw, st.enforcedMW)
	if elapsed := now.Sub(st.countedAt); elapsed > 0 {
		st.energyMJ += float64(draw) * elapsed.Seconds()
		st.countedAt = now
	}

	s.PowerDrawMW = draw
	s.EnforcedLimitMW = st.enforcedMW
	s.EnergyMJ = uint64(st.energyMJ)
}

// SetLimit implements gpu.LimitSetter. With a driver the limit is set on the
// GPU. Without one it is set on the simulated power, if power is simulated.
func (b *Backend) SetLimit(ctx context.Context, uuid string, limitMW int64) error {
	b.mu.Lock()
	index, known := b.index[uuid]
	b.mu.Unlock()
	if !known {
		return fmt.Errorf("set the limit of GPU %s: not a GPU of this node", uuid)
	}

	if b.opts.Driver != nil {
		return b.opts.Driver.SetLimit(ctx, gpu.ID{UUID: uuid, Index: index}, limitMW)
	}
	if !b.opts.SimulatePower {
		return fmt.Errorf("set the limit of GPU %s: %w", uuid, ErrNoWritePath)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.sim[uuid]
	if !ok {
		return fmt.Errorf("set the limit of GPU %s: it has not been sampled yet", uuid)
	}
	st.enforcedMW = limitMW
	return nil
}
