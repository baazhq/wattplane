// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package dcgm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baazhq/wattplane/internal/gpu"
)

const (
	_fakeOperatorPage = "../../../testdata/dcgm-fake-gpu-operator.prom"
	_exporterPage     = "../../../testdata/dcgm-exporter.prom"
	_legacyPage       = "../../../testdata/dcgm-exporter-legacy.prom"

	_h100 = "GPU-5f2d7c1a-9b3e-4a6d-8c0f-1e2a3b4c5d6e"
	_l40a = "GPU-8a1b6f0e-52d3-5c7a-9d1e-0c5b7f3a2e11"
	_l40b = "GPU-c3d9e2a7-1b44-5e0f-8a6c-7e2d9b4f6a05"
)

// page is a Scraper that returns a fixed page.
type page []byte

func (p page) Scrape(context.Context) ([]byte, error) { return p, nil }

func filePage(t *testing.T, path string) page {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

func builtin(t *testing.T) Profiles {
	t.Helper()
	p, err := BuiltinProfiles()
	if err != nil {
		t.Fatalf("built-in profiles: %v", err)
	}
	return p
}

func newBackend(t *testing.T, s Scraper, opts Options) *Backend {
	t.Helper()
	if opts.Profiles == nil {
		opts.Profiles = builtin(t)
	}
	b, err := New(s, opts)
	if err != nil {
		t.Fatalf("new backend: %v", err)
	}
	return b
}

func TestDiscoverFromFakeOperatorExporter(t *testing.T) {
	profiles := builtin(t)
	l40s, ok := profiles["NVIDIA-L40S"]
	if !ok {
		t.Fatal("the built-in profiles have no NVIDIA-L40S")
	}
	b := newBackend(t, filePage(t, _fakeOperatorPage), Options{Profiles: profiles, SimulatePower: true})

	got, err := b.Discover(context.Background())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	want := []gpu.Info{
		{UUID: _l40a, Index: 0}, {UUID: _l40b, Index: 1},
	}
	for i := range want {
		want[i].Model = "NVIDIA-L40S"
		want[i].MemoryBytes = 46068 << 20 // used + free, in MiB
		want[i].MinLimitMW = l40s.MinLimitMW
		want[i].MaxLimitMW = l40s.MaxLimitMW
		want[i].DefaultLimitMW = l40s.DefaultLimitMW
		want[i].SafeLimitMW = l40s.SafeLimitMW
	}
	if len(got) != len(want) {
		t.Fatalf("got %d GPUs, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("GPU %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestSimulatedPowerFollowsUtilization(t *testing.T) {
	prof := Profile{MinLimitMW: 100_000, MaxLimitMW: 350_000, DefaultLimitMW: 300_000, IdleMW: 50_000}
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	b := newBackend(t, filePage(t, _fakeOperatorPage), Options{
		Profiles:      Profiles{"NVIDIA-L40S": prof},
		SimulatePower: true,
		Now:           func() time.Time { return now },
	})

	sample := func() []gpu.Sample {
		t.Helper()
		s, err := b.Sample(context.Background())
		if err != nil {
			t.Fatalf("sample: %v", err)
		}
		if len(s) != 2 {
			t.Fatalf("got %d samples, want 2", len(s))
		}
		return s
	}

	// Idle: 50 W. At 80%: 50 W + 80% of the 300 W above idle = 290 W.
	first := sample()
	for i, want := range []gpu.Sample{
		{UUID: _l40a, PowerDrawMW: 50_000, EnforcedLimitMW: 300_000, UtilizationPct: 0},
		{
			UUID: _l40b, PowerDrawMW: 290_000, EnforcedLimitMW: 300_000, UtilizationPct: 80,
			PodNamespace: "default", PodName: "train-0", Pods: []gpu.Pod{{Namespace: "default", Name: "train-0"}},
		},
	} {
		if !reflect.DeepEqual(first[i], want) {
			t.Errorf("GPU %d: got %+v, want %+v", i, first[i], want)
		}
	}

	// 50 W for 10 s is 500 J; 290 W is 2900 J.
	now = now.Add(10 * time.Second)
	second := sample()
	if got, want := second[0].EnergyMJ, uint64(500_000); got != want {
		t.Errorf("GPU 0 energy: got %d mJ, want %d", got, want)
	}
	if got, want := second[1].EnergyMJ, uint64(2_900_000); got != want {
		t.Errorf("GPU 1 energy: got %d mJ, want %d", got, want)
	}
}

func TestSimulatedDrawIsHeldToTheEnforcedLimit(t *testing.T) {
	// At 80% the GPU would draw 290 W, but it enforces 200 W.
	prof := Profile{MinLimitMW: 100_000, MaxLimitMW: 350_000, DefaultLimitMW: 200_000, IdleMW: 50_000}
	b := newBackend(t, filePage(t, _fakeOperatorPage), Options{
		Profiles:      Profiles{DefaultProfile: prof},
		SimulatePower: true,
	})
	s, err := b.Sample(context.Background())
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if s[1].PowerDrawMW != 200_000 || s[1].EnforcedLimitMW != 200_000 {
		t.Errorf("got draw %d under limit %d, want both 200000", s[1].PowerDrawMW, s[1].EnforcedLimitMW)
	}
}

func TestMeasuredPowerFromRealExporter(t *testing.T) {
	profiles := builtin(t)
	h100 := profiles["NVIDIA-H100-80GB-HBM3"]

	tests := []struct {
		name         string
		path         string
		wantMemory   int64
		wantEnforced int64
	}{
		// 500 W is in the page.
		{"current names", _exporterPage, 85_520_809_984, 500_000},
		// No enforced limit in the page: the product's default is assumed.
		{"legacy names", _legacyPage, (1559 + 80000) << 20, h100.DefaultLimitMW},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBackend(t, filePage(t, tt.path), Options{Profiles: profiles})

			infos, err := b.Discover(context.Background())
			if err != nil {
				t.Fatalf("discover: %v", err)
			}
			wantInfo := gpu.Info{
				UUID: _h100, Index: 0, Model: "NVIDIA-H100-80GB-HBM3", PCIBusID: "00000000:17:00.0",
				MemoryBytes: tt.wantMemory,
				MinLimitMW:  h100.MinLimitMW, MaxLimitMW: h100.MaxLimitMW,
				DefaultLimitMW: h100.DefaultLimitMW, SafeLimitMW: h100.SafeLimitMW,
			}
			if len(infos) != 1 || infos[0] != wantInfo {
				t.Errorf("discovered %+v, want %+v", infos, wantInfo)
			}

			samples, err := b.Sample(context.Background())
			if err != nil {
				t.Fatalf("sample: %v", err)
			}
			wantSample := gpu.Sample{
				UUID: _h100, PowerDrawMW: 412_537, EnforcedLimitMW: tt.wantEnforced,
				UtilizationPct: 63, EnergyMJ: 1_234_567_800,
			}
			if len(samples) != 1 || !reflect.DeepEqual(samples[0], wantSample) {
				t.Errorf("sampled %+v, want %+v", samples, wantSample)
			}
		})
	}
}

func TestNoPowerWithoutSimulationIsAnError(t *testing.T) {
	b := newBackend(t, filePage(t, _fakeOperatorPage), Options{})
	if _, err := b.Discover(context.Background()); err != nil {
		t.Fatalf("discover needs no power: %v", err)
	}
	_, err := b.Sample(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no power draw") {
		t.Errorf("got %v, want an error about missing power draw", err)
	}
}

func TestUnknownProductNeedsDefaultProfile(t *testing.T) {
	p := Profile{MinLimitMW: 1, MaxLimitMW: 2, DefaultLimitMW: 2}

	b := newBackend(t, filePage(t, _fakeOperatorPage), Options{Profiles: Profiles{"Other": p}})
	if _, err := b.Discover(context.Background()); err == nil || !strings.Contains(err.Error(), "NVIDIA-L40S") {
		t.Errorf("got %v, want an error naming the product", err)
	}

	b = newBackend(t, filePage(t, _fakeOperatorPage), Options{Profiles: Profiles{DefaultProfile: p}})
	infos, err := b.Discover(context.Background())
	if err != nil || len(infos) != 2 || infos[0].MaxLimitMW != 2 {
		t.Errorf("with a default profile: %+v, %v", infos, err)
	}
}

func TestSharedGPUAndOddLines(t *testing.T) {
	// One GPU used by two pods, a label value with escapes, a timestamp, a
	// NaN, and a per-GPU metric the backend does not use.
	const text = `DCGM_FI_DEV_GPU_UTIL{gpu="0",UUID="GPU-1",modelName="M",pod="a\"b\\c"} 40 1700000000000
DCGM_FI_DEV_GPU_UTIL{gpu="0",UUID="GPU-1",modelName="M",pod="other"} 40
DCGM_FI_DEV_FB_USED{gpu="0",UUID="GPU-1",modelName="M",pod="other"} NaN
DCGM_FI_DEV_GPU_TEMP{gpu="0",UUID="GPU-1",modelName="M"} 55
`
	b := newBackend(t, page(text), Options{SimulatePower: true})
	s, err := b.Sample(context.Background())
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if len(s) != 1 || s[0].UUID != "GPU-1" || s[0].UtilizationPct != 40 {
		t.Errorf("got %+v, want one GPU at 40%%", s)
	}
}

func TestEveryPodOfASharedGPUIsKeptInOrder(t *testing.T) {
	// Three pods on one GPU, each named by two metrics, out of order.
	const text = `DCGM_FI_DEV_GPU_UTIL{gpu="0",UUID="GPU-1",modelName="M",namespace="b",pod="serve"} 40
DCGM_FI_DEV_GPU_UTIL{gpu="0",UUID="GPU-1",modelName="M",namespace="a",pod="train"} 40
DCGM_FI_DEV_GPU_UTIL{gpu="0",UUID="GPU-1",modelName="M",namespace="a",pod="notebook"} 40
DCGM_FI_DEV_FB_USED{gpu="0",UUID="GPU-1",modelName="M",namespace="b",pod="serve"} 10
DCGM_FI_DEV_FB_USED{gpu="0",UUID="GPU-1",modelName="M",namespace="a",pod="notebook"} 10
DCGM_FI_DEV_GPU_UTIL{gpu="1",UUID="GPU-2",modelName="M"} 0
`
	b := newBackend(t, page(text), Options{SimulatePower: true})
	s, err := b.Sample(context.Background())
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if len(s) != 2 {
		t.Fatalf("got %d GPUs, want 2", len(s))
	}
	want := []gpu.Pod{{Namespace: "a", Name: "notebook"}, {Namespace: "a", Name: "train"}, {Namespace: "b", Name: "serve"}}
	if !reflect.DeepEqual(s[0].Pods, want) || s[0].PodNamespace != "a" || s[0].PodName != "notebook" {
		t.Errorf("shared GPU: pods %v, reported with %s/%s; want %v and a/notebook", s[0].Pods, s[0].PodNamespace, s[0].PodName, want)
	}
	if len(s[1].Pods) != 0 || s[1].PodName != "" {
		t.Errorf("GPU with no pod: %+v", s[1])
	}
}

func TestBadPagesAreErrors(t *testing.T) {
	for name, text := range map[string]string{
		"no value":       `DCGM_FI_DEV_GPU_UTIL{gpu="0",UUID="GPU-1"}`,
		"not a number":   `DCGM_FI_DEV_GPU_UTIL{gpu="0",UUID="GPU-1"} many`,
		"open quote":     `DCGM_FI_DEV_GPU_UTIL{gpu="0,UUID=GPU-1} 1`,
		"no GPU index":   `DCGM_FI_DEV_GPU_UTIL{UUID="GPU-1"} 1`,
		"unquoted label": `DCGM_FI_DEV_GPU_UTIL{gpu=0} 1`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newBackend(t, page(text), Options{SimulatePower: true})
			if _, err := b.Discover(context.Background()); err == nil {
				t.Error("got no error")
			}
		})
	}
}

func TestNodeWithNoGPUs(t *testing.T) {
	b := newBackend(t, page("go_goroutines 3\n"), Options{})
	infos, err := b.Discover(context.Background())
	if err != nil || len(infos) != 0 {
		t.Errorf("discover: %+v, %v", infos, err)
	}
	samples, err := b.Sample(context.Background())
	if err != nil || len(samples) != 0 {
		t.Errorf("sample: %+v, %v", samples, err)
	}
}

func TestProfilesAreChecked(t *testing.T) {
	if _, err := New(page(""), Options{}); err == nil {
		t.Error("a backend with no profiles gave no error")
	}
	for name, yaml := range map[string]string{
		"empty":           "",
		"no minimum":      "profiles:\n  x: {max_limit_mw: 2, default_limit_mw: 2}\n",
		"max below min":   "profiles:\n  x: {min_limit_mw: 3, max_limit_mw: 2, default_limit_mw: 3}\n",
		"default outside": "profiles:\n  x: {min_limit_mw: 1, max_limit_mw: 2, default_limit_mw: 3}\n",
		"safe outside":    "profiles:\n  x: {min_limit_mw: 2, max_limit_mw: 3, default_limit_mw: 3, safe_limit_mw: 1}\n",
		"idle above max":  "profiles:\n  x: {min_limit_mw: 1, max_limit_mw: 2, default_limit_mw: 2, idle_mw: 3}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseProfiles([]byte(yaml)); err == nil {
				t.Error("got no error")
			}
		})
	}
	if _, err := LoadProfiles("no-such-file.yaml"); err == nil {
		t.Error("a missing file gave no error")
	}
}

// podList is a PodLister a test can repoint.
type podList struct {
	mu    sync.Mutex
	ips   []string
	err   error
	calls int
}

func (p *podList) PodIPs(_ context.Context, namespace, selector, node string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if namespace != DefaultNamespace || selector != DefaultPodSelector || node != "worker-1" {
		return nil, errors.New("unexpected lookup: " + namespace + " " + selector + " " + node)
	}
	return p.ips, p.err
}

func TestNodeScraperFindsThePodAndFindsItAgain(t *testing.T) {
	exporter := func(body string) (ip string, port int, stop func()) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/metrics" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(body))
		}))
		addr := srv.Listener.Addr().String()
		host, portStr, _ := strings.Cut(addr, ":")
		var p int
		for _, c := range portStr {
			p = p*10 + int(c-'0')
		}
		return host, p, srv.Close
	}

	ip, port, stop := exporter("first")
	pods := &podList{ips: []string{ip}}
	s := &NodeScraper{Pods: pods, NodeName: "worker-1", Port: port}

	for range 2 {
		got, err := s.Scrape(context.Background())
		if err != nil || string(got) != "first" {
			t.Fatalf("scrape: %q, %v", got, err)
		}
	}
	if pods.calls != 1 {
		t.Errorf("looked the pod up %d times, want once", pods.calls)
	}

	// The pod is replaced by one at another address.
	stop()
	ip2, port2, stop2 := exporter("second")
	defer stop2()
	pods.mu.Lock()
	pods.ips = []string{ip2}
	pods.mu.Unlock()
	s.Port = port2

	got, err := s.Scrape(context.Background())
	if err != nil || string(got) != "second" {
		t.Fatalf("scrape after the pod moved: %q, %v", got, err)
	}

	// No exporter pod on the node.
	stop2()
	pods.mu.Lock()
	pods.ips = nil
	pods.mu.Unlock()
	if _, err := s.Scrape(context.Background()); err == nil || !strings.Contains(err.Error(), "no running DCGM exporter pod") {
		t.Errorf("got %v, want an error about the missing pod", err)
	}
}

func TestNodeScraperClearsCachedURLOnTimeout(t *testing.T) {
	var hang atomic.Bool
	firstSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte("first"))
	}))
	defer firstSrv.Close()

	secondSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("second"))
	}))
	defer secondSrv.Close()

	hostPort := func(srv *httptest.Server) (string, int) {
		host, portStr, _ := strings.Cut(srv.Listener.Addr().String(), ":")
		var p int
		for _, c := range portStr {
			p = p*10 + int(c-'0')
		}
		return host, p
	}

	ip1, port1 := hostPort(firstSrv)
	ip2, port2 := hostPort(secondSrv)

	pods := &podList{ips: []string{ip1}}
	s := &NodeScraper{Pods: pods, NodeName: "worker-1", Port: port1}

	got, err := s.Scrape(context.Background())
	if err != nil || string(got) != "first" {
		t.Fatalf("initial scrape: %q, %v", got, err)
	}

	// Simulate the old pod IP hanging until the caller's context expires.
	hang.Store(true)
	pods.mu.Lock()
	pods.ips = []string{ip2}
	pods.mu.Unlock()
	s.Port = port2

	timeoutCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.Scrape(timeoutCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hanging scrape err = %v, want context.DeadlineExceeded", err)
	}

	// Next tick should re-query PodIPs and reach the replacement pod.
	got, err = s.Scrape(context.Background())
	if err != nil || string(got) != "second" {
		t.Fatalf("scrape after timeout: %q, %v", got, err)
	}
	if pods.calls != 2 {
		t.Errorf("looked the pod up %d times, want 2", pods.calls)
	}
}
