// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package nodeagent_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"google.golang.org/grpc"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/gpu/dcgm"
	"github.com/baazhq/wattplane/internal/inventorymanager"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres/postgrestest"
	"github.com/baazhq/wattplane/internal/kube"
)

// TestAgentFillsTheInventoryFromKubernetesAndDCGM runs the agent the way it
// runs on a development cluster: its node comes from a Kubernetes API, its
// GPUs from the fake GPU operator's DCGM exporter, and power is simulated.
// Both are stubbed over HTTP here. The inventory manager and Postgres are
// real, and the test reads every GPU back. It is skipped without a test
// database.
func TestAgentFillsTheInventoryFromKubernetesAndDCGM(t *testing.T) {
	store := postgrestest.Open(t)
	conn := serve(t, func(s *grpc.Server) {
		inventorymanager.New(store, inventorymanager.Config{ReportInterval: _tick}).Register(s)
	})

	metrics, err := os.ReadFile("../../testdata/dcgm-fake-gpu-operator.prom")
	if err != nil {
		t.Fatalf("read exporter page: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/nodes/node-a", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":{"labels":{
			"run.ai/simulated-gpu-node-pool":"default",
			"nvidia.com/gpu.product":"NVIDIA-L40S",
			"nvidia.com/gpu.count":"2"}},
			"status":{"nodeInfo":{"kernelVersion":"6.8.0-kind"}}}`))
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(metrics)
	})
	api := httptest.NewServer(mux)
	t.Cleanup(api.Close)

	kubeClient, err := kube.New(api.URL, "", api.Client())
	if err != nil {
		t.Fatalf("kube client: %v", err)
	}
	profiles, err := dcgm.BuiltinProfiles()
	if err != nil {
		t.Fatalf("profiles: %v", err)
	}
	l40s := profiles["NVIDIA-L40S"]
	backend, err := dcgm.New(&dcgm.URLScraper{URL: api.URL + "/metrics"},
		dcgm.Options{Profiles: profiles, SimulatePower: true})
	if err != nil {
		t.Fatalf("backend: %v", err)
	}

	cfg := config(t)
	// The inventory manager compares its own clock with the report's.
	cfg.Now = nil
	start(t, conn, kubeClient, backend, cfg)

	query := inventoryv1.NewQueryServiceClient(conn)
	var node *inventoryv1.Node
	eventually(t, "the node has a sample of both GPUs", func() bool {
		resp, err := query.ListNodes(context.Background(), &inventoryv1.ListNodesRequest{})
		if err != nil {
			t.Fatalf("list nodes: %v", err)
		}
		if len(resp.GetNodes()) != 1 || len(resp.GetNodes()[0].GetGpus()) != 2 {
			return false
		}
		node = resp.GetNodes()[0]
		return node.GetGpus()[0].GetSample() != nil && node.GetGpus()[1].GetSample() != nil
	})

	info := node.GetInfo()
	if info.GetCluster() != "c1" || info.GetName() != "node-a" ||
		node.GetStatus() != inventoryv1.NodeStatus_NODE_STATUS_LIVE ||
		info.GetKernelVersion() != "6.8.0-kind" || info.GetBasePowerMw() != 200_000 ||
		info.GetLabels()["nvidia.com/gpu.product"] != "NVIDIA-L40S" || len(info.GetLabels()) != 3 {
		t.Errorf("stored node: %v, status %s", info, node.GetStatus())
	}

	// From the exporter page: GPU 0 is idle, GPU 1 is at 80%.
	wantDraw := []int64{
		l40s.IdleMW,
		l40s.IdleMW + (l40s.MaxLimitMW-l40s.IdleMW)*80/100,
	}
	wantUUID := []string{
		"GPU-8a1b6f0e-52d3-5c7a-9d1e-0c5b7f3a2e11",
		"GPU-c3d9e2a7-1b44-5e0f-8a6c-7e2d9b4f6a05",
	}
	for i, g := range node.GetGpus() {
		gi, sample := g.GetInfo(), g.GetSample()
		if gi.GetUuid() != wantUUID[i] || int(gi.GetIndex()) != i || gi.GetModel() != "NVIDIA-L40S" ||
			gi.GetMemoryBytes() != 46068<<20 ||
			gi.GetMinLimitMw() != l40s.MinLimitMW || gi.GetMaxLimitMw() != l40s.MaxLimitMW ||
			gi.GetSafeLimitMw() != l40s.SafeLimitMW {
			t.Errorf("GPU %d: stored info %v", i, gi)
		}
		if sample.GetPowerDrawMw() != wantDraw[i] || sample.GetEnforcedLimitMw() != l40s.DefaultLimitMW {
			t.Errorf("GPU %d: stored sample %v, want draw %d under limit %d",
				i, sample, wantDraw[i], l40s.DefaultLimitMW)
		}
	}
}
