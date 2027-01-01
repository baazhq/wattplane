// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package nodeagent_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/kube"
	"github.com/baazhq/wattplane/internal/nodeagent"
)

// stubPods is the pods of a cluster, by "namespace/name", with their labels.
type stubPods struct {
	mu     sync.Mutex
	labels map[string]map[string]string
	err    error
	reads  int
}

var _ nodeagent.PodReader = (*stubPods)(nil)

func (s *stubPods) PodLabels(_ context.Context, namespace, name string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	labels, ok := s.labels[namespace+"/"+name]
	if !ok {
		return nil, kube.ErrNotFound
	}
	return labels, nil
}

func (s *stubPods) set(change func(s *stubPods)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// lastClasses returns the class and pod of each GPU in the latest report.
func lastClasses(rec *recorder) []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.reports) == 0 {
		return nil
	}
	var out []string
	for _, s := range rec.reports[len(rec.reports)-1].GetSamples() {
		class := "flexible"
		switch s.GetWorkloadClass() {
		case inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM:
			class = "firm"
		case inventoryv1.WorkloadClass_WORKLOAD_CLASS_UNSPECIFIED:
			class = "unspecified"
		}
		out = append(out, class+" "+s.GetPodNamespace()+"/"+s.GetPodName())
	}
	return out
}

func TestAgentTakesEachGPUsClassFromItsPodsLabel(t *testing.T) {
	rec := &recorder{reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })

	backend := twoGPUs()
	backend.gpus = append(backend.gpus, stubGPU("GPU-3", 2), stubGPU("GPU-4", 3))
	backend.pods = map[string][2]string{
		"GPU-1": {"demo", "a"},
		"GPU-2": {"demo", "b"},
		"GPU-3": {"demo", "c"},
		// GPU-4 has no pod.
	}
	pods := &stubPods{labels: map[string]map[string]string{
		"demo/a": {nodeagent.ClassLabel: "firm"},
		"demo/b": {nodeagent.ClassLabel: "flexible"},
		"demo/c": {"app": "no class label"},
	}}
	cfg := config(t)
	cfg.Pods = pods
	// A real clock, so that a pod's labels are read again.
	cfg.Now = time.Now
	start(t, conn, nodeA(), backend, cfg)

	want := func(classes ...string) func() bool {
		return func() bool {
			got := lastClasses(rec)
			if len(got) != len(classes) {
				return false
			}
			for i := range got {
				if got[i] != classes[i] {
					return false
				}
			}
			return true
		}
	}
	eventually(t, "the classes arrive", want("firm demo/a", "flexible demo/b", "flexible demo/c", "flexible /"))

	// A changed label is seen without a restart, and so is a pod that is
	// gone, and a value that is not a class.
	pods.set(func(s *stubPods) {
		s.labels["demo/c"] = map[string]string{nodeagent.ClassLabel: "firm"}
		s.labels["demo/b"] = map[string]string{nodeagent.ClassLabel: "FIRM"}
		delete(s.labels, "demo/a")
	})
	eventually(t, "the changed classes arrive", want("flexible demo/a", "flexible demo/b", "firm demo/c", "flexible /"))

	// While pods cannot be read, each keeps the class it had.
	pods.set(func(s *stubPods) { s.err = errors.New("the API server is down") })
	_, before := rec.counts()
	eventually(t, "more reports arrive", func() bool {
		_, n := rec.counts()
		return n >= before+3
	})
	if !want("flexible demo/a", "flexible demo/b", "firm demo/c", "flexible /")() {
		t.Errorf("classes with pods unreadable: %v", lastClasses(rec))
	}
}

func TestAgentAsksForAPodsLabelsOnceNotOnEverySample(t *testing.T) {
	rec := &recorder{reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })

	backend := twoGPUs()
	backend.pods = map[string][2]string{"GPU-1": {"demo", "a"}}
	pods := &stubPods{labels: map[string]map[string]string{"demo/a": {nodeagent.ClassLabel: "firm"}}}
	cfg := config(t)
	cfg.Pods = pods
	// The clock of config stands still, so the answer never gets old.
	start(t, conn, nodeA(), backend, cfg)

	eventually(t, "ten reports arrive", func() bool {
		_, n := rec.counts()
		return n >= 10
	})
	pods.mu.Lock()
	defer pods.mu.Unlock()
	if pods.reads != 1 {
		t.Errorf("read the pod's labels %d times, want once", pods.reads)
	}
}
