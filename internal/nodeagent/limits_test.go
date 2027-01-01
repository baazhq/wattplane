// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package nodeagent_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/durationpb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/gpu"
	"github.com/baazhq/wattplane/internal/nodeagent"
)

// settableBackend is two GPUs whose limits can be set. A GPU enforces the
// last limit set on it, or 300 W.
type settableBackend struct {
	*stubBackend

	mu       sync.Mutex
	enforced map[string]int64
	sets     []string // "uuid=limit", one per SetLimit that went through
	// failSets is how many of the next SetLimit calls fail.
	failSets int
}

var _ gpu.LimitSetter = (*settableBackend)(nil)

func settable() *settableBackend {
	return &settableBackend{stubBackend: twoGPUs(), enforced: make(map[string]int64)}
}

func (s *settableBackend) Sample(ctx context.Context) ([]gpu.Sample, error) {
	out, err := s.stubBackend.Sample(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range out {
		if mw, ok := s.enforced[out[i].UUID]; ok {
			out[i].EnforcedLimitMW = mw
		}
	}
	return out, err
}

func (s *settableBackend) SetLimit(_ context.Context, uuid string, limitMW int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSets > 0 {
		s.failSets--
		return errors.New("the driver said no")
	}
	s.enforced[uuid] = limitMW
	s.sets = append(s.sets, fmt.Sprintf("%s=%d", uuid, limitMW))
	return nil
}

// force makes a GPU enforce a limit, as a person with nvidia-smi would.
func (s *settableBackend) force(uuid string, limitMW int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enforced[uuid] = limitMW
}

// failing makes the next n SetLimit calls fail.
func (s *settableBackend) failing(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failSets = n
}

func (s *settableBackend) setCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sets...)
}

// logLines collects what an agent logs.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// count returns how many logged lines contain every one of parts.
func (l *logLines) count(parts ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
next:
	for _, line := range l.lines {
		for _, p := range parts {
			if !strings.Contains(line, p) {
				continue next
			}
		}
		n++
	}
	return n
}

// limitsServer is a recorder that hands out limits, valid for a while.
func limitsServer(t *testing.T, validFor time.Duration, limits ...*inventoryv1.GpuLimit) (*recorder, *grpc.ClientConn) {
	t.Helper()
	rec := &recorder{reportInterval: _tick, limits: limits, limitsValidFor: validFor}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	return rec, conn
}

// afterReports waits until the agent has sent n more reports.
func afterReports(t *testing.T, rec *recorder, n int) {
	t.Helper()
	_, from := rec.counts()
	eventually(t, "more reports are sent", func() bool {
		_, now := rec.counts()
		return now >= from+n
	})
}

func limit(uuid string, mw int64) *inventoryv1.GpuLimit {
	return &inventoryv1.GpuLimit{Uuid: uuid, LimitMw: mw}
}

func TestAutonomousAgentSetsEachLimitOnce(t *testing.T) {
	// GPU-2 is already at its wanted limit: nothing to set there.
	rec, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 200_000), limit("GPU-2", 300_000))
	backend := settable()
	logs := &logLines{}
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	eventually(t, "the limit is set", func() bool { return len(backend.setCalls()) > 0 })
	rec.mu.Lock()
	mode := rec.registers[0].GetNode().GetLimitMode()
	rec.mu.Unlock()
	if mode != inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS {
		t.Errorf("registered limit mode: got %v, want autonomous", mode)
	}
	// The next samples read back 200 W, so there is nothing more to set.
	afterReports(t, rec, 5)
	if got := backend.setCalls(); len(got) != 1 || got[0] != "GPU-1=200000" {
		t.Errorf("set calls: got %v, want one of GPU-1 to 200000", got)
	}
	if n := logs.count("GPU-1", "limit set from 300 W to 200 W"); n != 1 {
		t.Errorf("logged the set %d times, want once", n)
	}

	rec.mu.Lock()
	last := rec.reports[len(rec.reports)-1]
	rec.mu.Unlock()
	if got := last.GetSamples()[0].GetEnforcedLimitMw(); got != 200_000 {
		t.Errorf("reported enforced limit of GPU-1: got %d, want 200000", got)
	}
}

func TestRecommendingAgentLogsTheLimitAndSetsNothing(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 212_500))
	backend := settable()
	logs := &logLines{}
	cfg := config(t) // no mode: recommend is the default
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 5)
	if got := backend.setCalls(); len(got) != 0 {
		t.Errorf("set calls in recommend mode: %v", got)
	}
	rec.mu.Lock()
	mode := rec.registers[0].GetNode().GetLimitMode()
	rec.mu.Unlock()
	if mode != inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND {
		t.Errorf("registered limit mode: got %v, want recommend", mode)
	}
	if n := logs.count("GPU-1", "recommended limit 212.5 W", "enforcing 300 W", "nvidia-smi -i GPU-1 -pl 212.5"); n != 1 {
		t.Errorf("logged the recommendation %d times, want once: %v", n, logs.lines)
	}

	// A person applies it: the agent says so, once.
	backend.mu.Lock()
	backend.enforced["GPU-1"] = 212_500
	backend.mu.Unlock()
	eventually(t, "the agent sees the limit applied", func() bool {
		return logs.count("GPU-1", "now enforces the recommended 212.5 W") == 1
	})
}

func TestLimitsThatAreNotValidAreNotApplied(t *testing.T) {
	// Zero validity: the site controller has stopped renewing the limits.
	// The wanted 200 W is not set; the GPUs go to their safe limit, which
	// for a GPU that names none is its lowest limit, 100 W.
	rec, conn := limitsServer(t, 0, limit("GPU-1", 200_000))
	backend := settable()
	logs := &logLines{}
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 5)
	got := backend.setCalls()
	slices.Sort(got)
	if want := []string{"GPU-1=100000", "GPU-2=100000"}; !slices.Equal(got, want) {
		t.Errorf("set calls with limits that are not valid: got %v, want %v", got, want)
	}
	if n := logs.count("limits are no longer in force"); n != 1 {
		t.Errorf("logged that limits ran out %d times, want once", n)
	}
}

func TestAgentFallsToTheSafeLimitWhenTheControllerStops(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 250_000), limit("GPU-2", 250_000))
	// The site's safe limit is 150 W.
	rec.settings = &inventoryv1.AgentSettings{SafeLimitMw: 150_000}
	backend := settable()
	logs := &logLines{}
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	eventually(t, "both limits are set", func() bool { return len(backend.setCalls()) == 2 })

	// The controller stops: the inventory manager says the limits ran out.
	rec.set(func(r *recorder) { r.limitsValidFor = 0 })
	eventually(t, "both GPUs are at the safe limit", func() bool {
		got := backend.setCalls()
		return len(got) == 4 && strings.HasSuffix(got[2], "=150000") && strings.HasSuffix(got[3], "=150000")
	})
	// Held, not set again and again.
	afterReports(t, rec, 5)
	if got := backend.setCalls(); len(got) != 4 {
		t.Errorf("set calls while holding the safe limit: %v", got)
	}
	if n := logs.count("GPU-1", "limit set from 250 W to the safe limit of 150 W"); n != 1 {
		t.Errorf("logged the fall %d times, want once: %v", n, logs.lines)
	}

	// The controller is back: the wanted limits are set again.
	rec.set(func(r *recorder) { r.limitsValidFor = 15 * time.Second })
	eventually(t, "the wanted limits are back", func() bool {
		got := backend.setCalls()
		return len(got) == 6 && strings.HasSuffix(got[5], "=250000")
	})
	if n := logs.count("limits are in force again"); n != 1 {
		t.Errorf("logged the recovery %d times, want once", n)
	}
}

func TestAgentFallsToTheSafeLimitWhenTheInventoryManagerIsGone(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 250_000))
	backend := settable()
	clk := &testClock{now: _t0}
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	cfg.Now = clk.Now
	start(t, conn, nodeA(), backend, cfg)

	eventually(t, "the limit is set", func() bool { return len(backend.setCalls()) == 1 })

	// Reports fail from here on. The limits the agent holds are valid for
	// 15 s more, so nothing changes at first.
	rec.set(func(r *recorder) { r.failReports = 1 << 30 })
	clk.Advance(10 * time.Second)
	time.Sleep(20 * _tick)
	if got := backend.setCalls(); len(got) != 1 {
		t.Fatalf("set calls before the limits ran out: %v", got)
	}

	// GPU-2 never had a wanted limit and enforces 300 W: it falls too.
	clk.Advance(6 * time.Second)
	eventually(t, "both GPUs are at the safe limit", func() bool { return len(backend.setCalls()) == 3 })
	got := backend.setCalls()[1:]
	slices.Sort(got)
	if want := []string{"GPU-1=100000", "GPU-2=100000"}; !slices.Equal(got, want) {
		t.Errorf("set calls after the limits ran out: got %v, want %v", got, want)
	}
}

func TestSafeLimitNeverRaisesAGPU(t *testing.T) {
	// The site's safe limit is 200 W; GPU-1 enforces 120 W already.
	rec, conn := limitsServer(t, 0)
	rec.settings = &inventoryv1.AgentSettings{SafeLimitMw: 200_000}
	backend := settable()
	backend.enforced["GPU-1"] = 120_000
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	start(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 5)
	if got := backend.setCalls(); len(got) != 1 || got[0] != "GPU-2=200000" {
		t.Errorf("set calls: got %v, want only GPU-2 to 200000", got)
	}
}

func TestSafeLimitIsFittedIntoTheRangeOfTheGPU(t *testing.T) {
	// The stub GPUs accept 100 W to 300 W; the site asks for 50 W.
	rec, conn := limitsServer(t, 0)
	rec.settings = &inventoryv1.AgentSettings{SafeLimitMw: 50_000}
	backend := settable()
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	start(t, conn, nodeA(), backend, cfg)

	eventually(t, "both GPUs are set", func() bool { return len(backend.setCalls()) == 2 })
	for _, call := range backend.setCalls() {
		if !strings.HasSuffix(call, "=100000") {
			t.Errorf("set call %s: want the lowest limit the GPU accepts, 100000", call)
		}
	}
}

func TestRecommendingAgentLogsTheSafeLimitAndSetsNothing(t *testing.T) {
	rec, conn := limitsServer(t, 0)
	backend := settable()
	logs := &logLines{}
	cfg := config(t)
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 5)
	if got := backend.setCalls(); len(got) != 0 {
		t.Errorf("set calls in recommend mode: %v", got)
	}
	if n := logs.count("GPU-1", "recommended safe limit 100 W", "enforcing 300 W", "nvidia-smi -i GPU-1 -pl 100"); n != 1 {
		t.Errorf("logged the safe limit %d times, want once: %v", n, logs.lines)
	}
}

func TestLimitModeFromTheSettingsWinsOverTheFlag(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 200_000))
	backend := settable()
	cfg := config(t) // started in recommend mode
	start(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 3)
	if got := backend.setCalls(); len(got) != 0 {
		t.Fatalf("set calls in recommend mode: %v", got)
	}

	// The settings turn the site to autonomous: the agent says so in a
	// new registration, and sets the limit.
	rec.set(func(r *recorder) {
		r.settings = &inventoryv1.AgentSettings{LimitMode: inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS}
	})
	eventually(t, "the limit is set", func() bool { return len(backend.setCalls()) == 1 })
	rec.mu.Lock()
	last := rec.registers[len(rec.registers)-1].GetNode().GetLimitMode()
	rec.mu.Unlock()
	if last != inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS {
		t.Errorf("limit mode of the last registration: got %v, want autonomous", last)
	}

	// The setting is removed: back to the mode of the flag.
	rec.set(func(r *recorder) {
		r.settings = &inventoryv1.AgentSettings{}
		r.limits = []*inventoryv1.GpuLimit{limit("GPU-1", 150_000)}
	})
	eventually(t, "the agent registers in recommend mode", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return rec.registers[len(rec.registers)-1].GetNode().GetLimitMode() == inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND
	})
	afterReports(t, rec, 3)
	if got := backend.setCalls(); len(got) != 1 {
		t.Errorf("set calls after going back to recommend mode: %v", got)
	}
}

func TestAgentThatCannotSetLimitsStaysInRecommendMode(t *testing.T) {
	rec, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 200_000))
	rec.settings = &inventoryv1.AgentSettings{LimitMode: inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS}
	backend := settable()
	logs := &logLines{}
	cfg := config(t)
	cfg.NoLimitSetter = true
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 5)
	if got := backend.setCalls(); len(got) != 0 {
		t.Errorf("set calls by an agent that cannot set limits: %v", got)
	}
	registers, _ := rec.counts()
	rec.mu.Lock()
	mode := rec.registers[0].GetNode().GetLimitMode()
	rec.mu.Unlock()
	if registers != 1 || mode != inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND {
		t.Errorf("got %d registrations, the first in %v mode; want one, in recommend mode", registers, mode)
	}
	if n := logs.count("no way to set limits"); n != 1 {
		t.Errorf("logged the refusal %d times, want once", n)
	}
}

func TestReportIntervalFromTheSettingsTakesEffectWithoutARestart(t *testing.T) {
	rec := &recorder{reportInterval: _tick, settings: &inventoryv1.AgentSettings{ReportInterval: durationpb.New(_tick)}}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	logs := &logLines{}
	cfg := config(t)
	cfg.RediscoverInterval = time.Hour
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), twoGPUs(), cfg)

	afterReports(t, rec, 3)
	rec.set(func(r *recorder) {
		r.settings = &inventoryv1.AgentSettings{ReportInterval: durationpb.New(2 * _tick), RediscoverInterval: durationpb.New(time.Minute)}
	})
	eventually(t, "the agent takes the new intervals", func() bool {
		return logs.count("settings: reporting every 10ms, was 5ms") == 1 &&
			logs.count("settings: looking for changes every 1m0s, was 1h0m0s") == 1
	})
	afterReports(t, rec, 3)
}

// testClock is a clock a test moves by hand.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestLimitOutsideTheRangeIsNotSet(t *testing.T) {
	// The stub GPUs accept 100 W to 300 W. GPU-9 is not on the node.
	rec, conn := limitsServer(t, 15*time.Second,
		limit("GPU-1", 50_000), limit("GPU-2", 400_000), limit("GPU-9", 200_000))
	backend := settable()
	logs := &logLines{}
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 5)
	if got := backend.setCalls(); len(got) != 0 {
		t.Errorf("set calls for limits out of range: %v", got)
	}
	for _, uuid := range []string{"GPU-1", "GPU-2"} {
		if n := logs.count(uuid, "outside what the GPU accepts"); n != 1 {
			t.Errorf("%s: logged the refusal %d times, want once", uuid, n)
		}
	}
}

func TestFailedSetIsTriedAgain(t *testing.T) {
	_, conn := limitsServer(t, 15*time.Second, limit("GPU-1", 150_000))
	backend := settable()
	backend.failSets = 3
	logs := &logLines{}
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	cfg.Logf = logs.logf
	start(t, conn, nodeA(), backend, cfg)

	eventually(t, "the limit is set after the failures", func() bool { return len(backend.setCalls()) == 1 })
	if n := logs.count("GPU-1", "the driver said no"); n != 1 {
		t.Errorf("logged the failure %d times, want once", n)
	}
}

func TestNewChecksTheLimitMode(t *testing.T) {
	client := inventoryv1.NewAgentServiceClient(nil)

	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	// twoGPUs is a backend that cannot set limits.
	if _, err := nodeagent.New(client, nodeA(), twoGPUs(), cfg); err == nil {
		t.Error("autonomous mode with a backend that cannot set limits: got no error")
	}
	if _, err := nodeagent.New(client, nodeA(), settable(), cfg); err != nil {
		t.Errorf("autonomous mode with a backend that can: %v", err)
	}
	cfg.LimitMode = "sometimes"
	if _, err := nodeagent.New(client, nodeA(), settable(), cfg); err == nil {
		t.Error("an unknown mode: got no error")
	}
}

func TestAgentReportsAtOnceAfterItSetsALimit(t *testing.T) {
	// A long interval, so that a second report within it can only be the
	// one the agent makes because it set a limit.
	const interval = 2 * time.Second
	rec := &recorder{reportInterval: interval, limits: []*inventoryv1.GpuLimit{limit("GPU-1", 200_000)}, limitsValidFor: time.Minute}
	conn := serve(t, func(s *grpc.Server) { inventoryv1.RegisterAgentServiceServer(s, rec) })
	backend := settable()
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	start(t, conn, nodeA(), backend, cfg)

	eventually(t, "the limit is set", func() bool { return len(backend.setCalls()) > 0 })
	set := time.Now()
	eventually(t, "the report after the set arrives", func() bool {
		_, reports := rec.counts()
		return reports >= 2
	})
	if took := time.Since(set); took > interval/2 {
		t.Errorf("the report after the set came %s later, want it at once", took)
	}
	rec.mu.Lock()
	got := rec.reports[1].GetSamples()[0].GetEnforcedLimitMw()
	rec.mu.Unlock()
	if got != 200_000 {
		t.Errorf("enforced limit of GPU-1 in the report after the set: got %d, want 200000", got)
	}
	// With nothing more to set, the agent is back to one report an interval.
	time.Sleep(interval / 4)
	if _, reports := rec.counts(); reports != 2 {
		t.Errorf("reports a quarter interval later: got %d, want 2", reports)
	}
}
