// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package kube_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baazhq/wattplane/internal/kube"
)

const _token = "test-token"

// apiServer answers like a Kubernetes API server that holds one node and
// its pods, and wants _token.
func apiServer(t *testing.T) *kube.Client {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/nodes/worker-1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":{"name":"worker-1","labels":{"zone":"a","kubernetes.io/hostname":"worker-1"}},
			"status":{"nodeInfo":{"kernelVersion":"6.8.0-test","osImage":"ignored"}}}`))
	})
	mux.HandleFunc("GET /api/v1/namespaces/gpu-operator/pods", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("labelSelector") != "app=nvidia-dcgm-exporter" || q.Get("fieldSelector") != "spec.nodeName=worker-1" {
			_, _ = w.Write([]byte(`{"items":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[
			{"status":{"phase":"Pending"}},
			{"status":{"phase":"Running","podIP":"10.0.0.7"}},
			{"status":{"phase":"Succeeded","podIP":"10.0.0.8"}}]}`))
	})
	mux.HandleFunc("GET /api/v1/namespaces/demo/pods/work-1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":{"name":"work-1","namespace":"demo","labels":{"wattplane.baaz.dev/class":"firm"}},
			"status":{"phase":"Running"}}`))
	})
	mux.HandleFunc("GET /api/v1/namespaces/demo/pods/bare", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":{"name":"bare","namespace":"demo"}}`))
	})
	ds := "/apis/apps/v1/namespaces/wattplane/daemonsets/"
	mux.HandleFunc("GET "+ds+"running", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":{"name":"running","namespace":"wattplane"}}`))
	})
	mux.HandleFunc("GET "+ds+"going", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":{"name":"going","deletionTimestamp":"2026-01-02T03:04:05Z","finalizers":["foregroundDeletion"]}}`))
	})
	mux.HandleFunc("GET "+ds+"forbidden", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","message":"daemonsets.apps \"forbidden\" is forbidden"}`))
	})
	mux.HandleFunc("DELETE "+ds+"running", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"propagationPolicy":"Foreground"`) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"metadata":{"name":"running","deletionTimestamp":"2026-01-02T03:04:05Z"}}`))
	})
	mux.HandleFunc("GET /api/v1/nodes/forbidden", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","message":"nodes \"forbidden\" is forbidden"}`))
	})
	mux.HandleFunc("GET /api/v1/nodes/garbled", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`not json`))
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+_token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(_token+"\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	c, err := kube.New(srv.URL+"/", tokenFile, srv.Client())
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return c
}

func TestNodeReturnsLabelsAndKernel(t *testing.T) {
	node, err := apiServer(t).Node(context.Background(), "worker-1")
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	if node.KernelVersion != "6.8.0-test" {
		t.Errorf("kernel version %q", node.KernelVersion)
	}
	if len(node.Labels) != 2 || node.Labels["zone"] != "a" {
		t.Errorf("labels %v", node.Labels)
	}
}

func TestPodIPsReturnsRunningPodsOnTheNode(t *testing.T) {
	c := apiServer(t)

	ips, err := c.PodIPs(context.Background(), "gpu-operator", "app=nvidia-dcgm-exporter", "worker-1")
	if err != nil {
		t.Fatalf("pod IPs: %v", err)
	}
	if len(ips) != 1 || ips[0] != "10.0.0.7" {
		t.Errorf("got %v, want only the running pod's IP", ips)
	}

	ips, err = c.PodIPs(context.Background(), "gpu-operator", "app=nvidia-dcgm-exporter", "worker-2")
	if err != nil {
		t.Fatalf("pod IPs on another node: %v", err)
	}
	if len(ips) != 0 {
		t.Errorf("got %v on a node with no such pod", ips)
	}
}

func TestPodLabels(t *testing.T) {
	c := apiServer(t)

	labels, err := c.PodLabels(context.Background(), "demo", "work-1")
	if err != nil {
		t.Fatalf("pod labels: %v", err)
	}
	if len(labels) != 1 || labels["wattplane.baaz.dev/class"] != "firm" {
		t.Errorf("got labels %v", labels)
	}
	if labels, err := c.PodLabels(context.Background(), "demo", "bare"); err != nil || len(labels) != 0 {
		t.Errorf("a pod with no labels: got %v, %v", labels, err)
	}
	if _, err := c.PodLabels(context.Background(), "demo", "gone"); !errors.Is(err, kube.ErrNotFound) {
		t.Errorf("missing pod: got %v, want ErrNotFound", err)
	}
}

func TestErrors(t *testing.T) {
	c := apiServer(t)

	if _, err := c.Node(context.Background(), "missing"); !errors.Is(err, kube.ErrNotFound) {
		t.Errorf("missing node: got %v, want ErrNotFound", err)
	}
	if _, err := c.Node(context.Background(), "forbidden"); err == nil || !strings.Contains(err.Error(), "is forbidden") {
		t.Errorf("forbidden node: got %v, want the server's message", err)
	}
	if _, err := c.Node(context.Background(), "garbled"); err == nil {
		t.Error("a response that is not JSON gave no error")
	}
}

func TestNewRejectsBadAddress(t *testing.T) {
	for _, addr := range []string{"", "localhost:8001", "ftp://host"} {
		if _, err := kube.New(addr, "", nil); err == nil {
			t.Errorf("address %q gave no error", addr)
		}
	}
}

func TestMissingTokenFileIsAnError(t *testing.T) {
	c, err := kube.New("http://127.0.0.1:1", filepath.Join(t.TempDir(), "none"), nil)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.Node(context.Background(), "n"); err == nil {
		t.Error("got no error")
	}
}

func TestDaemonSetDeletingTakesOnlyTheServersWord(t *testing.T) {
	c := apiServer(t)
	ctx := context.Background()

	for name, want := range map[string]bool{"running": false, "going": true, "gone": true} {
		got, err := c.DaemonSetDeleting(ctx, "wattplane", name)
		if err != nil || got != want {
			t.Errorf("daemonset %s: got %v, %v; want %v", name, got, err, want)
		}
	}
	// No answer is never a yes.
	if got, err := c.DaemonSetDeleting(ctx, "wattplane", "forbidden"); err == nil || got {
		t.Errorf("a daemonset the agent may not read: got %v, %v; want false and an error", got, err)
	}

	for name, want := range map[string]bool{"running": true, "going": true, "gone": false} {
		got, err := c.DaemonSetExists(ctx, "wattplane", name)
		if err != nil || got != want {
			t.Errorf("daemonset %s exists: got %v, %v; want %v", name, got, err, want)
		}
	}
}

func TestDeleteDaemonSet(t *testing.T) {
	c := apiServer(t)
	ctx := context.Background()

	if err := c.DeleteDaemonSet(ctx, "wattplane", "running"); err != nil {
		t.Errorf("delete: %v", err)
	}
	if err := c.DeleteDaemonSet(ctx, "wattplane", "gone"); err != nil {
		t.Errorf("delete a daemonset that is gone: %v", err)
	}
}
