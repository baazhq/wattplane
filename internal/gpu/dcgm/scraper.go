// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package dcgm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Where the GPU operator, real or fake, runs the exporter.
const (
	DefaultNamespace   = "gpu-operator"
	DefaultPodSelector = "app=nvidia-dcgm-exporter"
	DefaultPort        = 9400
)

// _maxPage bounds how much of a metrics page is read.
const _maxPage = 16 << 20

// URLScraper fetches the metrics page at a fixed URL.
type URLScraper struct {
	URL string
	// Client is the HTTP client. Nil means a default one.
	Client *http.Client
}

var _ Scraper = (*URLScraper)(nil)

// Scrape implements Scraper.
func (s *URLScraper) Scrape(ctx context.Context) ([]byte, error) {
	return fetch(ctx, s.Client, s.URL)
}

// PodLister finds the IP addresses of running pods on a node. *kube.Client
// is one.
type PodLister interface {
	PodIPs(ctx context.Context, namespace, labelSelector, nodeName string) ([]string, error)
}

// NodeScraper fetches the metrics page of the exporter pod that runs on one
// node. It looks the pod up through the Kubernetes API, and again whenever
// the pod it knew stops answering.
type NodeScraper struct {
	// Pods and NodeName are required.
	Pods     PodLister
	NodeName string
	// Namespace, PodSelector and Port say which pod is the exporter. Zero
	// values mean the defaults above.
	Namespace   string
	PodSelector string
	Port        int
	// Client is the HTTP client. Nil means a default one.
	Client *http.Client

	mu  sync.Mutex
	url string
}

var _ Scraper = (*NodeScraper)(nil)

// Scrape implements Scraper.
func (s *NodeScraper) Scrape(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.url != "" {
		page, err := fetch(ctx, s.Client, s.url)
		if err == nil {
			return page, nil
		}
		// The pod may have been replaced: clear the cached URL so the next
		// call looks it up again, even if this call's context expired.
		s.url = ""
		if ctx.Err() != nil {
			return nil, err
		}
	}

	url, err := s.find(ctx)
	if err != nil {
		return nil, err
	}
	page, err := fetch(ctx, s.Client, url)
	if err != nil {
		return nil, err
	}
	s.url = url
	return page, nil
}

func (s *NodeScraper) find(ctx context.Context) (string, error) {
	namespace, selector, port := s.Namespace, s.PodSelector, s.Port
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if selector == "" {
		selector = DefaultPodSelector
	}
	if port == 0 {
		port = DefaultPort
	}

	ips, err := s.Pods.PodIPs(ctx, namespace, selector, s.NodeName)
	if err != nil {
		return "", fmt.Errorf("find the DCGM exporter pod: %w", err)
	}
	if len(ips) == 0 {
		return "", fmt.Errorf("no running DCGM exporter pod (%s in namespace %s) on node %s",
			selector, namespace, s.NodeName)
	}
	return "http://" + net.JoinHostPort(ips[0], strconv.Itoa(port)) + "/metrics", nil
}

func fetch(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(url + ": " + resp.Status)
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, _maxPage))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	return page, nil
}
