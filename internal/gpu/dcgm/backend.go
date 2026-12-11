// Package dcgm is the GPU backend that reads a node's GPUs from the DCGM
// exporter running on that node. On a real node that is NVIDIA's
// dcgm-exporter; on a development cluster it is the exporter of the fake GPU
// operator (github.com/run-ai/fake-gpu-operator), which serves the same
// metric names for GPUs that do not exist.
//
// Each GPU's UUID, index, model, memory and utilization come from the
// exporter. The power limits a GPU accepts are not exported, so they come
// from a table by product (Profiles).
//
// The fake operator's exporter reports no power at all. With
// Options.SimulatePower the backend makes up each GPU's draw, enforced limit
// and energy counter. That is the only simulated part.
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
	// SimulatePower makes the backend simulate each GPU's draw, enforced
	// limit and energy counter, for an exporter that reports no power.
	SimulatePower bool
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

var _ gpu.Backend = (*Backend)(nil)

// Backend reads one node's GPUs from its DCGM exporter.
type Backend struct {
	scraper Scraper
	opts    Options

	mu  sync.Mutex
	sim map[string]*simState // by GPU UUID; used when power is simulated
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
	return &Backend{scraper: scraper, opts: opts, sim: make(map[string]*simState)}, nil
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
	return out, nil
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
	}
	return out, nil
}

// Sample implements gpu.Backend.
func (b *Backend) Sample(ctx context.Context) ([]gpu.Sample, error) {
	readings, err := b.scrape(ctx)
	if err != nil {
		return nil, err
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
		}
		if b.opts.SimulatePower {
			b.simulate(&s, prof, now)
		} else if err := measured(&s, r, prof); err != nil {
			return nil, err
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
// enforces its default limit. It draws its idle power plus the
// utilization's share of the rest, held down to that limit, and its energy
// counter grows by the draw over the time since the last sample.
func (b *Backend) simulate(s *gpu.Sample, prof Profile, now time.Time) {
	st, ok := b.sim[s.UUID]
	if !ok {
		st = &simState{enforcedMW: prof.DefaultLimitMW, countedAt: now}
		b.sim[s.UUID] = st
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
