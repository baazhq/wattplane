package inventory

import (
	"context"
	"testing"
)

func TestMockStoreLoadYAMLAndApplyDecisions(t *testing.T) {
	store, err := LoadMockYAML("../../testdata/wattplane-cluster-mock.yaml")
	if err != nil {
		t.Fatalf("LoadMockYAML: %v", err)
	}

	snap, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap.Nodes) != 2 || len(snap.Nodes[0].GPUs) != 4 || len(snap.Nodes[1].GPUs) != 2 {
		t.Fatalf("unexpected cluster shape: %+v", snap.Nodes)
	}

	err = store.ApplyDecisions(context.Background(), []Decision{
		{Node: "node-a", GPUUUID: "GPU-A0", OldLimitMW: 600_000, NewLimitMW: 300_000, Reason: "supply_follow"},
	})
	if err != nil {
		t.Fatalf("ApplyDecisions: %v", err)
	}

	snap2, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap2.Nodes[0].GPUs[0].EnforcedLimitMW != 300_000 {
		t.Fatalf("EnforcedLimitMW = %d, want 300000", snap2.Nodes[0].GPUs[0].EnforcedLimitMW)
	}
	if len(store.Decisions()) != 1 {
		t.Fatalf("len(Decisions) = %d, want 1", len(store.Decisions()))
	}

	if err := store.SetNodeStatus("node-b", NodeStale); err != nil {
		t.Fatalf("SetNodeStatus: %v", err)
	}
	snap3, _ := store.Snapshot(context.Background())
	if snap3.Nodes[1].Status != NodeStale {
		t.Fatalf("node-b status = %q, want stale", snap3.Nodes[1].Status)
	}
}
