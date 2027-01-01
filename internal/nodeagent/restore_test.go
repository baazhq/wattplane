// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package nodeagent_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/gpu"
	"github.com/baazhq/wattplane/internal/nodeagent"
)

func TestRestoreModeSetsEachGPUToItsDefaultOnce(t *testing.T) {
	// Limits are wanted for both GPUs, and are valid: restore mode acts
	// on neither.
	rec, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 200_000), limit("GPU-2", 200_000))
	rec.settings = &inventoryv1.AgentSettings{LimitMode: inventoryv1.LimitMode_LIMIT_MODE_RESTORE}
	backend := settable()
	backend.force("GPU-1", 155_000) // GPU-2 is at its default of 300 W
	logs := &logLines{}
	cfg := config(t)
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	eventually(t, "the default limit is set", func() bool { return len(backend.setCalls()) > 0 })
	afterReports(t, rec, 5)
	if got := backend.setCalls(); !slices.Equal(got, []string{"GPU-1=300000"}) {
		t.Errorf("set calls: got %v, want only GPU-1 to its default of 300000", got)
	}
	if n := logs.count("GPU 0 (GPU-1): limit set from 155 W to the default of 300 W"); n != 1 {
		t.Errorf("logged the restore %d times, want once", n)
	}
	rec.mu.Lock()
	mode := rec.registers[len(rec.registers)-1].GetNode().GetLimitMode()
	rec.mu.Unlock()
	if mode != inventoryv1.LimitMode_LIMIT_MODE_RESTORE {
		t.Errorf("limit mode of the last registration: got %v, want restore", mode)
	}

	// Once is once: a limit a person sets afterwards is left alone.
	backend.force("GPU-2", 180_000)
	afterReports(t, rec, 5)
	if got := backend.setCalls(); len(got) != 1 {
		t.Errorf("set calls after a person changed a limit: %v, want no new one", got)
	}

	// Leaving the mode and entering it again restores again.
	rec.set(func(r *recorder) {
		r.settings = &inventoryv1.AgentSettings{LimitMode: inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND}
	})
	afterReports(t, rec, 3)
	rec.set(func(r *recorder) {
		r.settings = &inventoryv1.AgentSettings{LimitMode: inventoryv1.LimitMode_LIMIT_MODE_RESTORE}
	})
	eventually(t, "GPU-2 is put back", func() bool {
		return slices.Equal(backend.setCalls(), []string{"GPU-1=300000", "GPU-2=300000"})
	})
}

func TestRestoreModeNeedsNoLimitsInForceAndHoldsNoSafeLimit(t *testing.T) {
	// The site controller has stopped: no limit is valid. An autonomous
	// agent would bring every GPU down to its safe limit of 100 W.
	rec, conn := limitsServer(t, 0)
	rec.settings = &inventoryv1.AgentSettings{LimitMode: inventoryv1.LimitMode_LIMIT_MODE_RESTORE}
	backend := settable()
	backend.force("GPU-1", 120_000)
	backend.force("GPU-2", 120_000)
	start(t, conn, nodeA(), backend, config(t))

	eventually(t, "both GPUs are put back", func() bool { return len(backend.setCalls()) == 2 })
	afterReports(t, rec, 5)
	if got := backend.setCalls(); !slices.Equal(got, []string{"GPU-1=300000", "GPU-2=300000"}) {
		t.Errorf("set calls: got %v, want each GPU to its default once and no safe limit", got)
	}
}

func TestRestoreThatFailsIsTriedAgainAndReported(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second)
	rec.settings = &inventoryv1.AgentSettings{LimitMode: inventoryv1.LimitMode_LIMIT_MODE_RESTORE}
	backend := settable()
	backend.force("GPU-1", 155_000)
	backend.failing(3)
	logs := &logLines{}
	cfg := config(t)
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	eventually(t, "the default limit is set after the failures", func() bool { return len(backend.setCalls()) == 1 })
	if n := logs.count("GPU-1", "set the default limit of 300 W", "the driver said no"); n != 1 {
		t.Errorf("logged the failure %d times, want once", n)
	}
}

func TestAgentThatCannotSetLimitsDoesNotRestore(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second)
	rec.settings = &inventoryv1.AgentSettings{LimitMode: inventoryv1.LimitMode_LIMIT_MODE_RESTORE}
	backend := settable()
	backend.force("GPU-1", 155_000)
	cfg := config(t)
	cfg.NoLimitSetter = true
	stop := startStoppable(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 5)
	rec.mu.Lock()
	node := rec.registers[len(rec.registers)-1].GetNode()
	rec.mu.Unlock()
	if node.GetLimitMode() != inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND || node.GetCanSetLimits() {
		t.Errorf("registered in %v mode, can set limits %v; want recommend and false", node.GetLimitMode(), node.GetCanSetLimits())
	}
	stop()
	if got := backend.setCalls(); len(got) != 0 {
		t.Errorf("set calls by an agent that cannot set limits: %v", got)
	}
}

// A restart must not restore: an agent that is told to stop leaves every
// limit as it is unless it is plainly being uninstalled.
func TestAgentThatStopsLeavesEveryLimitAsItIs(t *testing.T) {
	for name, uninstalling := range map[string]func(context.Context) (bool, error){
		"nobody to ask": nil,
		"not being uninstalled": func(context.Context) (bool, error) {
			return false, nil
		},
		"cannot tell": func(context.Context) (bool, error) {
			return false, errors.New("the API server is down")
		},
		// An answer that comes with an error is no answer.
		"yes with an error": func(context.Context) (bool, error) {
			return true, errors.New("403 Forbidden")
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 200_000), limit("GPU-2", 150_000))
			backend := settable()
			cfg := config(t)
			cfg.LimitMode = nodeagent.ModeAutonomous
			cfg.Uninstalling = uninstalling
			stop := startStoppable(t, conn, nodeA(), backend, cfg)

			want := []string{"GPU-1=200000", "GPU-2=150000"}
			eventually(t, "both limits are set", func() bool { return slices.Equal(backend.setCalls(), want) })
			stop()
			if got := backend.setCalls(); !slices.Equal(got, want) {
				t.Errorf("set calls after the agent stopped: got %v, want %v and nothing more", got, want)
			}
		})
	}
}

func TestAgentBeingUninstalledPutsEveryGPUBack(t *testing.T) {
	for _, mode := range []nodeagent.LimitMode{nodeagent.ModeAutonomous, nodeagent.ModeRecommend} {
		t.Run(string(mode), func(t *testing.T) {
			rec, conn := limitsServer(t, 15*time.Second)
			backend := settable()
			// Whoever set it: the agent before a restart, or a person.
			backend.force("GPU-1", 155_000)
			logs := &logLines{}
			cfg := config(t)
			cfg.LimitMode = mode
			cfg.Logf = logs.logf
			asked := 0
			cfg.Uninstalling = func(context.Context) (bool, error) {
				asked++
				return true, nil
			}
			stop := startStoppable(t, conn, nodeA(), backend, cfg)

			afterReports(t, rec, 3)
			if got := backend.setCalls(); len(got) != 0 {
				t.Fatalf("set calls while running: %v", got)
			}
			stop()
			if got := backend.setCalls(); !slices.Equal(got, []string{"GPU-1=300000"}) {
				t.Errorf("set calls: got %v, want only GPU-1 to its default of 300000", got)
			}
			if asked != 1 {
				t.Errorf("asked whether it is being uninstalled %d times, want once", asked)
			}
			if n := logs.count("GPU 0 (GPU-1): limit set from 155 W to the default of 300 W"); n != 1 {
				t.Errorf("logged the restore %d times, want once", n)
			}
			if n := logs.count("all 2 GPUs are at their default limit"); n != 1 {
				t.Errorf("logged the end %d times, want once", n)
			}
		})
	}
}

func TestAgentBeingUninstalledBeforeItRegisteredStillPutsGPUsBack(t *testing.T) {
	rec := &recorder{reportInterval: _tick, failRegisters: 1 << 30}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	backend := settable()
	backend.force("GPU-2", 110_000)
	cfg := config(t)
	cfg.Uninstalling = func(context.Context) (bool, error) { return true, nil }
	stop := startStoppable(t, conn, nodeA(), backend, cfg)

	time.Sleep(5 * _tick)
	stop()
	if got := backend.setCalls(); !slices.Equal(got, []string{"GPU-2=300000"}) {
		t.Errorf("set calls: got %v, want only GPU-2 to its default of 300000", got)
	}
}

func TestRefusedLimitIsReportedUntilASetGoesThrough(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 150_000))
	backend := settable()
	backend.failing(1 << 30)
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	start(t, conn, nodeA(), backend, cfg)

	limitErrors := func() []string {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if len(rec.reports) == 0 {
			return nil
		}
		var out []string
		for _, s := range rec.reports[len(rec.reports)-1].GetSamples() {
			out = append(out, s.GetLimitError())
		}
		return out
	}
	eventually(t, "the refusal is reported for GPU-1 only", func() bool {
		return slices.Equal(limitErrors(), []string{"the driver said no", ""})
	})

	backend.failing(0)
	eventually(t, "the refusal is no longer reported", func() bool {
		return slices.Equal(limitErrors(), []string{"", ""})
	})
	if got := backend.setCalls(); !slices.Equal(got, []string{"GPU-1=150000"}) {
		t.Errorf("set calls: got %v, want GPU-1 to 150000 once", got)
	}
}

func TestAgentSaysWhatItIsWhenItRegisters(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second)
	backend := settable()
	backend.gpus[1].LimitsFromDriver = true
	cfg := config(t)
	cfg.SimulatedPower = true
	start(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 1)
	rec.mu.Lock()
	reg := rec.registers[0]
	rec.mu.Unlock()
	if node := reg.GetNode(); !node.GetSimulatedPower() || !node.GetCanSetLimits() {
		t.Errorf("registered simulated power %v, can set limits %v; want both true", node.GetSimulatedPower(), node.GetCanSetLimits())
	}
	if reg.GetNode().GetTestSwitch() {
		t.Error("an agent without the test switch registered with it")
	}
	var got []inventoryv1.LimitRangeSource
	for _, g := range reg.GetGpus() {
		got = append(got, g.GetLimitRangeSource())
	}
	want := []inventoryv1.LimitRangeSource{
		inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_TABLE,
		inventoryv1.LimitRangeSource_LIMIT_RANGE_SOURCE_DRIVER,
	}
	if !slices.Equal(got, want) {
		t.Errorf("limit range sources: got %v, want %v", got, want)
	}
}

func TestSharedGPUIsFirmIfAnyOfItsPodsIs(t *testing.T) {
	rec := &recorder{reportInterval: _tick}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })

	backend := twoGPUs()
	backend.shared = map[string][]gpu.Pod{
		// The firm pods sort after a flexible one.
		"GPU-1": {{Namespace: "a", Name: "notebook"}, {Namespace: "b", Name: "serve-1"}, {Namespace: "b", Name: "serve-2"}},
		"GPU-2": {{Namespace: "a", Name: "notebook"}, {Namespace: "a", Name: "train"}},
	}
	pods := &stubPods{labels: map[string]map[string]string{
		"a/notebook": {},
		"a/train":    {nodeagent.ClassLabel: "flexible"},
		"b/serve-1":  {nodeagent.ClassLabel: "firm"},
		"b/serve-2":  {nodeagent.ClassLabel: "firm"},
	}}
	cfg := config(t)
	cfg.Pods = pods
	cfg.Now = time.Now
	start(t, conn, nodeA(), backend, cfg)

	want := func(classes ...string) func() bool {
		return func() bool { return slices.Equal(lastClasses(rec), classes) }
	}
	// GPU-1 is firm and reported with its first firm pod. GPU-2 has no
	// firm pod: flexible, with its first pod, as before.
	eventually(t, "the classes arrive", want("firm b/serve-1", "flexible a/notebook"))

	// The firm pods lose their label, and one on the other GPU gains it.
	pods.set(func(s *stubPods) {
		s.labels["b/serve-1"] = map[string]string{}
		s.labels["b/serve-2"] = map[string]string{}
		s.labels["a/train"] = map[string]string{nodeagent.ClassLabel: "firm"}
	})
	eventually(t, "the changed classes arrive", want("flexible a/notebook", "firm a/train"))
}

func TestAgentSaysItsTestSwitchWhenItRegisters(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second)
	cfg := config(t)
	// The switch: simulated GPUs, reported as real.
	cfg.SimulatedPower, cfg.TestSwitch = false, true
	start(t, conn, nodeA(), settable(), cfg)

	afterReports(t, rec, 1)
	rec.mu.Lock()
	reg := rec.registers[0]
	rec.mu.Unlock()
	if node := reg.GetNode(); node.GetSimulatedPower() || !node.GetTestSwitch() {
		t.Errorf("registered simulated power %v, test switch %v; want false and true", node.GetSimulatedPower(), node.GetTestSwitch())
	}
}
