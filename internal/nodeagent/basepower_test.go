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
	"google.golang.org/protobuf/types/known/durationpb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/nodeagent"
)

// stubBMC is a BMC whose reading a test sets.
type stubBMC struct {
	mu    sync.Mutex
	mw    int64
	err   error
	reads int
}

func (s *stubBMC) ReadPowerMW(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return s.mw, s.err
}

func (s *stubBMC) set(mw int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mw, s.err = mw, err
}

func (s *stubBMC) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// lastPower returns the node power of the last report, or nil.
func (r *recorder) lastPower() *inventoryv1.NodePower {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reports) == 0 {
		return nil
	}
	return r.reports[len(r.reports)-1].GetNodePower()
}

func powerServer(t *testing.T) (*recorder, *nodeagent.Config) {
	t.Helper()
	rec := &recorder{reportInterval: _tick}
	cfg := config(t)
	cfg.NodePowerInterval = _tick
	return rec, &cfg
}

// The stub backend's two GPUs draw 250 W each.
func TestBasePowerIsTheBMCReadingLessTheGPUs(t *testing.T) {
	rec, cfg := powerServer(t)
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	bmc := &stubBMC{mw: 900_000}
	cfg.NodePower = bmc
	start(t, conn, nodeA(), twoGPUs(), *cfg)

	eventually(t, "a report with the base power", func() bool {
		p := rec.lastPower()
		return p.GetBasePowerMw() == 400_000 && p.GetTotalPowerMw() == 900_000 && p.GetReadAt().AsTime().Equal(_t0)
	})

	// The reading follows the BMC.
	bmc.set(950_000, nil)
	eventually(t, "the next reading", func() bool { return rec.lastPower().GetBasePowerMw() == 450_000 })

	// GPUs that draw more than the BMC reports leave no base power, not a
	// negative one.
	bmc.set(200_000, nil)
	eventually(t, "a base power of zero", func() bool {
		p := rec.lastPower()
		return p != nil && p.GetTotalPowerMw() == 200_000 && p.GetBasePowerMw() == 0
	})
}

func TestBasePowerIsTheBMCReadingWhenItDoesNotCountTheGPUs(t *testing.T) {
	rec, cfg := powerServer(t)
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	cfg.NodePower = &stubBMC{mw: 374_000}
	cfg.GPUPowerExcluded = true
	start(t, conn, nodeA(), twoGPUs(), *cfg)

	eventually(t, "a report with the base power", func() bool {
		p := rec.lastPower()
		return p.GetBasePowerMw() == 374_000 && p.GetTotalPowerMw() == 374_000
	})
}

func TestBMCThatFailsLeavesTheBasePowerAlone(t *testing.T) {
	rec, cfg := powerServer(t)
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	bmc := &stubBMC{err: errors.New("BMC is rebooting")}
	lines := &logLines{}
	cfg.NodePower, cfg.Logf = bmc, lines.logf
	start(t, conn, nodeA(), twoGPUs(), *cfg)

	// No reading yet: the registration names the configured value, and
	// reports carry no power.
	afterReports(t, rec, 3)
	eventually(t, "a few reads of the BMC", func() bool { return bmc.readCount() >= 3 })
	rec.mu.Lock()
	node := rec.registers[0].GetNode()
	rec.mu.Unlock()
	if node.GetBasePowerMw() != 200_000 || node.GetBasePowerSource() != inventoryv1.BasePowerSource_BASE_POWER_SOURCE_STATIC {
		t.Errorf("registered base power %d from %s, want the configured 200000", node.GetBasePowerMw(), node.GetBasePowerSource())
	}
	if p := rec.lastPower(); p != nil {
		t.Errorf("report carries power %v with no reading", p)
	}
	if n := lines.count("read the server's power from its BMC", "BMC is rebooting"); n != 1 {
		t.Errorf("the failure was logged %d times, want once", n)
	}

	// The BMC answers, then fails again: the last reading stays.
	bmc.set(900_000, nil)
	eventually(t, "the first reading", func() bool { return rec.lastPower().GetBasePowerMw() == 400_000 })
	bmc.set(0, errors.New("BMC is rebooting"))
	before := bmc.readCount()
	eventually(t, "more reads of the BMC", func() bool { return bmc.readCount() >= before+3 })
	if p := rec.lastPower(); p.GetBasePowerMw() != 400_000 {
		t.Errorf("after the BMC failed the report carries %v, want the last reading", p)
	}
}

func TestRegistrationCarriesTheMeasuredBasePower(t *testing.T) {
	rec, cfg := powerServer(t)
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	cfg.NodePower = &stubBMC{mw: 900_000}
	start(t, conn, nodeA(), twoGPUs(), *cfg)

	eventually(t, "a report with the base power", func() bool { return rec.lastPower() != nil })
	rec.set(func(r *recorder) { r.registerRequired = true })
	eventually(t, "a second registration", func() bool {
		n, _ := rec.counts()
		return n >= 2
	})

	rec.mu.Lock()
	node := rec.registers[len(rec.registers)-1].GetNode()
	rec.mu.Unlock()
	if node.GetBasePowerMw() != 400_000 || node.GetTotalPowerMw() != 900_000 ||
		node.GetBasePowerSource() != inventoryv1.BasePowerSource_BASE_POWER_SOURCE_BMC ||
		!node.GetBasePowerReadAt().AsTime().Equal(_t0) {
		t.Errorf("registered %v, want 400000 mW from the BMC's 900000", node)
	}
}

func TestBMCPollIntervalFromTheSettings(t *testing.T) {
	rec, cfg := powerServer(t)
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	bmc := &stubBMC{mw: 900_000}
	lines := &logLines{}
	cfg.NodePower, cfg.Logf = bmc, lines.logf
	// Started with an interval no test waits for.
	cfg.NodePowerInterval = time.Hour
	start(t, conn, nodeA(), twoGPUs(), *cfg)

	eventually(t, "the first reading", func() bool { return rec.lastPower() != nil })
	if n := bmc.readCount(); n != 1 {
		t.Fatalf("the BMC was read %d times in the first hour, want once", n)
	}

	rec.set(func(r *recorder) {
		r.settings = &inventoryv1.AgentSettings{BasePowerPollInterval: durationpb.New(_tick)}
	})
	eventually(t, "reads at the interval from the settings", func() bool { return bmc.readCount() >= 4 })
	if n := lines.count("settings: reading the BMC every", "was 1h0m0s"); n != 1 {
		t.Errorf("the change was logged %d times, want once", n)
	}
}
