package inventory

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

var _ Store = (*MockStore)(nil)

// MockStore is an in-memory Store for testing the Decision loop without Postgres or Node Agents.
type MockStore struct {
	mu        sync.RWMutex
	nodes     []Node
	decisions []Decision
	now       func() time.Time
}

// NewMockStore creates a MockStore initialized with the given nodes.
func NewMockStore(nodes ...Node) *MockStore {
	cp := cloneNodes(nodes)
	for i := range cp {
		if cp[i].Status == "" {
			cp[i].Status = NodeLive
		}
		for j := range cp[i].GPUs {
			if cp[i].GPUs[j].LimitOwner == "" {
				cp[i].GPUs[j].LimitOwner = "wattplane"
			}
		}
	}
	return &MockStore{
		nodes: cp,
		now:   time.Now,
	}
}

// LoadMockYAML loads a ClusterSnapshot from a YAML file and wraps it in a MockStore.
func LoadMockYAML(path string) (*MockStore, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("inventory: read %s: %w", path, err)
	}
	var snap ClusterSnapshot
	if err := yaml.Unmarshal(raw, &snap); err != nil {
		return nil, fmt.Errorf("inventory: parse %s: %w", path, err)
	}
	if len(snap.Nodes) == 0 {
		return nil, fmt.Errorf("inventory: %s defines no nodes", path)
	}
	return NewMockStore(snap.Nodes...), nil
}

// NewDefaultMock returns a 2-node heterogeneous cluster matching docs/gpu_follows_supply.md:
// node-a (4 GPUs, 150-600 W each = 600-2400 W) and node-b (2 GPUs, 300-600 W each = 600-1200 W).
func NewDefaultMock() *MockStore {
	return NewMockStore(
		Node{
			Name:        "node-a",
			Status:      NodeLive,
			BasePowerMW: 200_000,
			GPUs: []GPU{
				{UUID: "GPU-A0", Model: "Mock-A100", MinLimitMW: 150_000, MaxLimitMW: 600_000, DefaultLimitMW: 600_000, SafeLimitMW: 150_000, EnforcedLimitMW: 600_000, PowerDrawMW: 600_000},
				{UUID: "GPU-A1", Model: "Mock-A100", MinLimitMW: 150_000, MaxLimitMW: 600_000, DefaultLimitMW: 600_000, SafeLimitMW: 150_000, EnforcedLimitMW: 600_000, PowerDrawMW: 600_000},
				{UUID: "GPU-A2", Model: "Mock-A100", MinLimitMW: 150_000, MaxLimitMW: 600_000, DefaultLimitMW: 600_000, SafeLimitMW: 150_000, EnforcedLimitMW: 600_000, PowerDrawMW: 600_000},
				{UUID: "GPU-A3", Model: "Mock-A100", MinLimitMW: 150_000, MaxLimitMW: 600_000, DefaultLimitMW: 600_000, SafeLimitMW: 150_000, EnforcedLimitMW: 600_000, PowerDrawMW: 600_000},
			},
		},
		Node{
			Name:        "node-b",
			Status:      NodeLive,
			BasePowerMW: 200_000,
			GPUs: []GPU{
				{UUID: "GPU-B0", Model: "Mock-L40S", MinLimitMW: 300_000, MaxLimitMW: 600_000, DefaultLimitMW: 600_000, SafeLimitMW: 300_000, EnforcedLimitMW: 600_000, PowerDrawMW: 600_000},
				{UUID: "GPU-B1", Model: "Mock-L40S", MinLimitMW: 300_000, MaxLimitMW: 600_000, DefaultLimitMW: 600_000, SafeLimitMW: 300_000, EnforcedLimitMW: 600_000, PowerDrawMW: 600_000},
			},
		},
	)
}

// Snapshot returns a defensive copy of the current cluster state.
func (m *MockStore) Snapshot(ctx context.Context) (ClusterSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return ClusterSnapshot{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return ClusterSnapshot{
		CapturedAt: m.now(),
		Nodes:      cloneNodes(m.nodes),
	}, nil
}

// ApplyDecisions updates each targeted GPU's EnforcedLimitMW and simulated PowerDrawMW,
// and appends the decisions to the mock audit history.
func (m *MockStore) ApplyDecisions(ctx context.Context, decisions []Decision) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(decisions) == 0 {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, d := range decisions {
		updated := false
		for ni := range m.nodes {
			if m.nodes[ni].Name != d.Node {
				continue
			}
			for gi := range m.nodes[ni].GPUs {
				g := &m.nodes[ni].GPUs[gi]
				if g.UUID != d.GPUUUID {
					continue
				}
				g.EnforcedLimitMW = d.NewLimitMW
				g.PowerDrawMW = d.NewLimitMW
				g.LimitOwner = "wattplane"
				updated = true
				break
			}
		}
		if !updated {
			return fmt.Errorf("inventory: gpu %s on node %s not found", d.GPUUUID, d.Node)
		}
		m.decisions = append(m.decisions, d)
	}
	return nil
}

// SetNodeStatus updates a node's live/stale status in tests.
func (m *MockStore) SetNodeStatus(nodeName string, status NodeStatus) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.nodes {
		if m.nodes[i].Name == nodeName {
			m.nodes[i].Status = status
			return nil
		}
	}
	return fmt.Errorf("inventory: node %s not found", nodeName)
}

// Decisions returns a copy of all recorded decisions.
func (m *MockStore) Decisions() []Decision {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Decision, len(m.decisions))
	copy(out, m.decisions)
	return out
}

func cloneNodes(in []Node) []Node {
	out := make([]Node, len(in))
	for i, n := range in {
		out[i] = n
		if len(n.GPUs) > 0 {
			out[i].GPUs = make([]GPU, len(n.GPUs))
			copy(out[i].GPUs, n.GPUs)
		}
	}
	return out
}
