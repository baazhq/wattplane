// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package kube is a small client for the Kubernetes objects the node agent
// needs: its Node, the pods on its node and the DaemonSet it runs in. It
// reads them, and can do one other thing: delete that DaemonSet, which is
// how the agent's chart starts an uninstall. It speaks the API's JSON over
// HTTP directly, so the agent does not carry a Kubernetes client library.
package kube

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Where a pod finds its service account and the API server.
const (
	_serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
	_hostEnv           = "KUBERNETES_SERVICE_HOST"
	_portEnv           = "KUBERNETES_SERVICE_PORT"
)

// _maxBody bounds how much of a response is read.
const _maxBody = 8 << 20

// ErrNotFound is returned for an object the API server does not have.
var ErrNotFound = errors.New("not found")

// Node is the part of a Kubernetes Node the agent uses.
type Node struct {
	Labels        map[string]string
	KernelVersion string
}

// Client reads from one Kubernetes API server.
type Client struct {
	base      string
	http      *http.Client
	tokenFile string
}

// New returns a client for the API server at baseURL, such as the address
// of "kubectl proxy". If tokenFile is not empty, the token in it is sent
// with every request. A nil httpClient means a default one.
func New(baseURL, tokenFile string, httpClient *http.Client) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("kubernetes API address %q: not an http or https URL", baseURL)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{base: strings.TrimRight(baseURL, "/"), http: httpClient, tokenFile: tokenFile}, nil
}

// InCluster returns a client for the API server of the cluster the process
// runs in, using the pod's service account.
func InCluster() (*Client, error) {
	host, port := os.Getenv(_hostEnv), os.Getenv(_portEnv)
	if host == "" || port == "" {
		return nil, errors.New("not running in a Kubernetes pod: $" + _hostEnv + " is not set")
	}
	ca, err := os.ReadFile(_serviceAccountDir + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("read the cluster's CA certificate: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the cluster's CA certificate holds no certificate")
	}
	httpClient := &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	}
	return New("https://"+net.JoinHostPort(host, port), _serviceAccountDir+"/token", httpClient)
}

// Node returns the named node's labels and kernel version.
func (c *Client) Node(ctx context.Context, name string) (Node, error) {
	var obj struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Status struct {
			NodeInfo struct {
				KernelVersion string `json:"kernelVersion"`
			} `json:"nodeInfo"`
		} `json:"status"`
	}
	if err := c.get(ctx, "/api/v1/nodes/"+url.PathEscape(name), &obj); err != nil {
		return Node{}, fmt.Errorf("get node %s: %w", name, err)
	}
	return Node{Labels: obj.Metadata.Labels, KernelVersion: obj.Status.NodeInfo.KernelVersion}, nil
}

// PodLabels returns the labels of the named pod. A pod that is gone gives an
// error that wraps ErrNotFound.
func (c *Client) PodLabels(ctx context.Context, namespace, name string) (map[string]string, error) {
	var obj struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods/" + url.PathEscape(name)
	if err := c.get(ctx, path, &obj); err != nil {
		return nil, fmt.Errorf("get pod %s/%s: %w", namespace, name, err)
	}
	return obj.Metadata.Labels, nil
}

// PodIPs returns the IP addresses of the running pods on a node that match a
// label selector such as "app=name".
func (c *Client) PodIPs(ctx context.Context, namespace, labelSelector, nodeName string) ([]string, error) {
	var list struct {
		Items []struct {
			Status struct {
				Phase string `json:"phase"`
				PodIP string `json:"podIP"`
			} `json:"status"`
		} `json:"items"`
	}
	q := url.Values{
		"labelSelector": {labelSelector},
		"fieldSelector": {"spec.nodeName=" + nodeName},
	}
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods?" + q.Encode()
	if err := c.get(ctx, path, &list); err != nil {
		return nil, fmt.Errorf("list pods %s in %s: %w", labelSelector, namespace, err)
	}
	var ips []string
	for _, p := range list.Items {
		if p.Status.Phase == "Running" && p.Status.PodIP != "" {
			ips = append(ips, p.Status.PodIP)
		}
	}
	return ips, nil
}

// DaemonSetDeleting says whether the named DaemonSet is gone or is being
// deleted. Only the API server's own word counts: any failure to ask is an
// error, never a yes.
func (c *Client) DaemonSetDeleting(ctx context.Context, namespace, name string) (bool, error) {
	var obj struct {
		Metadata struct {
			DeletionTimestamp string `json:"deletionTimestamp"`
		} `json:"metadata"`
	}
	err := c.get(ctx, daemonSetPath(namespace, name), &obj)
	switch {
	case errors.Is(err, ErrNotFound):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("get daemonset %s/%s: %w", namespace, name, err)
	}
	return obj.Metadata.DeletionTimestamp != "", nil
}

// DaemonSetExists says whether the API server still has the named
// DaemonSet, being deleted or not.
func (c *Client) DaemonSetExists(ctx context.Context, namespace, name string) (bool, error) {
	var obj struct{}
	err := c.get(ctx, daemonSetPath(namespace, name), &obj)
	switch {
	case errors.Is(err, ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("get daemonset %s/%s: %w", namespace, name, err)
	}
	return true, nil
}

// DeleteDaemonSet deletes the named DaemonSet and its pods. The DaemonSet
// stays, marked as being deleted, until its last pod is gone, so each pod
// can see why it is stopping. A DaemonSet that is already gone is not an
// error.
func (c *Client) DeleteDaemonSet(ctx context.Context, namespace, name string) error {
	const body = `{"kind":"DeleteOptions","apiVersion":"v1","propagationPolicy":"Foreground"}`
	err := c.do(ctx, http.MethodDelete, daemonSetPath(namespace, name), strings.NewReader(body), nil)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("delete daemonset %s/%s: %w", namespace, name, err)
	}
	return nil
}

func daemonSetPath(namespace, name string) string {
	return "/apis/apps/v1/namespaces/" + url.PathEscape(namespace) + "/daemonsets/" + url.PathEscape(name)
}

func (c *Client) get(ctx context.Context, path string, into any) error {
	return c.do(ctx, http.MethodGet, path, nil, into)
}

// do sends one request and decodes the answer into into, unless into is
// nil.
func (c *Client) do(ctx context.Context, method, path string, body io.Reader, into any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.tokenFile != "" {
		// Read every time: the kubelet replaces the token before it expires.
		token, err := os.ReadFile(c.tokenFile)
		if err != nil {
			return fmt.Errorf("read service account token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, _maxBody))
	if err != nil {
		return err
	}

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted:
		// A failure's body is a Status object with a message for people.
		var st struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(answer, &st) == nil && st.Message != "" {
			return fmt.Errorf("%s: %s", resp.Status, st.Message)
		}
		return errors.New(resp.Status)
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(answer, into); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}
