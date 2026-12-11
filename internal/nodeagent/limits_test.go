package nodeagent_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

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

func TestLimitsThatAreNotValidAreLeftAlone(t *testing.T) {
	// Zero validity: the site controller has stopped renewing the limits.
	rec, conn := limitsServer(t, 0, limit("GPU-1", 200_000))
	backend := settable()
	cfg := config(t)
	cfg.LimitMode = nodeagent.ModeAutonomous
	start(t, conn, nodeA(), backend, cfg)

	afterReports(t, rec, 5)
	if got := backend.setCalls(); len(got) != 0 {
		t.Errorf("set calls with limits that are not valid: %v", got)
	}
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
