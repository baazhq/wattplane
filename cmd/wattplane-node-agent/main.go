// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command wattplane-node-agent runs on every GPU node. It reads its node
// from Kubernetes and its GPUs from the DCGM exporter on the node, registers
// them with the inventory manager and reports a sample of each GPU every few
// seconds. The limit wanted for each GPU comes back with each report: the
// agent sets it through NVML (-limit-mode=autonomous) or logs it as a
// recommendation (-limit-mode=recommend). When the limits run out, because
// the site controller stopped or the inventory manager cannot be reached, it
// brings every GPU down to its safe limit.
//
// A third mode, -limit-mode=restore, sets every GPU to its default limit
// once. The agent does the same when it stops because its DaemonSet is
// being deleted, which is an uninstall, and never when it stops for another
// reason. Two flags run one job and exit: -restore-limits sets this
// server's GPUs to their default limits through NVML, and -remove-daemonset
// is what the chart runs before an uninstall.
//
// The node's base power, everything on it that is not a GPU, is a fixed
// value or is worked out from the power the server's BMC reports over
// Redfish.
//
// Every call to the inventory manager carries the site's token, from
// $WATTPLANE_SITE_TOKEN.
//
// Everything else the agent is told comes from the YAML file named by -config. A
// flag given on the command line wins over the file. The limit mode and the
// intervals are what the agent starts with: a value stored in the inventory
// manager's settings takes its place, with no restart.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/bmc/redfish"
	"github.com/baazhq/wattplane/internal/gpu"
	"github.com/baazhq/wattplane/internal/gpu/dcgm"
	"github.com/baazhq/wattplane/internal/gpu/nvml"
	"github.com/baazhq/wattplane/internal/kube"
	"github.com/baazhq/wattplane/internal/nodeagent"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

// _version is reported to the inventory manager as the agent version.
const _version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "wattplane-node-agent:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(os.Args[1:], os.LookupEnv)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}

	if cfg.restoreLimits {
		return restoreLimits(cfg)
	}

	var kubeClient *kube.Client
	if cfg.KubeAPI != "" {
		kubeClient, err = kube.New(cfg.KubeAPI, "", nil)
	} else {
		kubeClient, err = kube.InCluster()
	}
	if err != nil {
		return err
	}

	if cfg.removeDaemonSet {
		return removeDaemonSet(kubeClient, cfg)
	}

	var profiles dcgm.Profiles
	if cfg.PowerProfiles != "" {
		profiles, err = dcgm.LoadProfiles(cfg.PowerProfiles)
	} else {
		profiles, err = dcgm.BuiltinProfiles()
	}
	if err != nil {
		return err
	}

	var scraper dcgm.Scraper = &dcgm.NodeScraper{
		Pods:        kubeClient,
		NodeName:    cfg.NodeName,
		Namespace:   cfg.DCGM.Namespace,
		PodSelector: cfg.DCGM.Selector,
		Port:        cfg.DCGM.Port,
	}
	if cfg.DCGM.URL != "" {
		scraper = &dcgm.URLScraper{URL: cfg.DCGM.URL}
	}
	if cfg.TestReportRealPower {
		log.Printf("TEST ONLY: test_report_real_power is set: this agent reports its GPU power as real. Never set it on a real server")
	}
	mode := nodeagent.LimitMode(cfg.LimitMode)
	if mode != nodeagent.ModeRecommend && !cfg.NVML.Enabled && !cfg.SimulatePower {
		return fmt.Errorf("limit mode %s needs a way to set limits: turn on nvml (nvml.enabled in the config file, or -nvml)", mode)
	}

	var driver gpu.Driver
	if cfg.NVML.Enabled {
		lib, err := nvml.Open(nvml.Options{LibraryPath: cfg.NVML.Library, MatchByIndex: cfg.NVML.ByIndex})
		if err != nil {
			return err
		}
		defer func() { _ = lib.Close() }()
		driver = lib
	}
	backend, err := dcgm.New(scraper, dcgm.Options{Profiles: profiles, Driver: driver, SimulatePower: cfg.SimulatePower})
	if err != nil {
		return err
	}

	// Unencrypted for now, the site's token too; TLS comes before any
	// real site.
	conn, err := grpc.NewClient(cfg.Inventory,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(sitetoken.Credentials(cfg.siteToken)))
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", cfg.Inventory, err)
	}

	agentCfg := nodeagent.Config{
		Pods:               kubeClient,
		Cluster:            cfg.Cluster,
		NodeName:           cfg.NodeName,
		BasePowerMW:        int64(math.Round(cfg.BasePower.StaticWatts * 1000)),
		AgentVersion:       _version,
		LimitMode:          mode,
		NoLimitSetter:      !cfg.NVML.Enabled && !cfg.SimulatePower,
		SimulatedPower:     cfg.SimulatePower && !cfg.TestReportRealPower,
		TestSwitch:         cfg.SimulatePower && cfg.TestReportRealPower,
		RediscoverInterval: cfg.RediscoverInterval,
		RetryInterval:      cfg.RegisterRetry,
		RetryMax:           cfg.RegisterRetryMax,
	}
	if ds := cfg.DaemonSet; ds.Name != "" {
		agentCfg.Uninstalling = func(ctx context.Context) (bool, error) {
			return kubeClient.DaemonSetDeleting(ctx, ds.Namespace, ds.Name)
		}
	}
	if cfg.BasePower.Source == _sourceRedfish {
		opts := cfg.redfishOptions()
		bmc, err := redfish.New(opts)
		if err != nil {
			_ = conn.Close()
			return err
		}
		agentCfg.NodePower = bmcPower{bmc}
		// Simulated GPUs draw nothing a BMC could measure, so there is
		// nothing to take off its reading.
		agentCfg.GPUPowerExcluded = cfg.SimulatePower
		log.Printf("base power: read from the BMC at %s", opts.Endpoint)
	}

	agent, err := nodeagent.New(inventoryv1.NewAgentServiceClient(conn), kubeClient, backend, agentCfg)
	if err != nil {
		_ = conn.Close()
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runErr := agent.Run(ctx)
	return errors.Join(runErr, conn.Close())
}

// bmcPower makes a Redfish client the agent's reader of the server's power.
type bmcPower struct{ client *redfish.Client }

func (b bmcPower) ReadPowerMW(ctx context.Context) (int64, error) {
	r, err := b.client.Read(ctx)
	return r.PowerMW, err
}

// restoreLimits is -restore-limits: it sets every GPU of this server to its
// default limit through NVML, prints what it did with each, and fails if
// any GPU could not be set. It asks nothing of Kubernetes, the DCGM
// exporter or the inventory manager.
func restoreLimits(cfg config) error {
	lib, err := nvml.Open(nvml.Options{LibraryPath: cfg.NVML.Library})
	if err != nil {
		return err
	}
	defer func() { _ = lib.Close() }()

	gpus, err := lib.RestoreDefaults(context.Background())
	if err != nil {
		return err
	}
	failed := 0
	for _, g := range gpus {
		switch {
		case g.Err != nil:
			failed++
			fmt.Printf("GPU %d (%s): %v\n", g.Index, g.UUID, g.Err)
		case g.Changed:
			fmt.Printf("GPU %d (%s): limit set from %s to the default of %s\n", g.Index, g.UUID, wattsText(g.WasMW), wattsText(g.DefaultMW))
		default:
			fmt.Printf("GPU %d (%s): already at the default of %s\n", g.Index, g.UUID, wattsText(g.DefaultMW))
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d GPUs could not be set to their default limit", failed, len(gpus))
	}
	fmt.Printf("All %d GPUs are at their default limit.\n", len(gpus))
	return nil
}

// wattsText formats milliwatts such as "350 W". Zero is a limit that could
// not be read.
func wattsText(mw int64) string {
	if mw <= 0 {
		return "an unknown limit"
	}
	return strconv.FormatFloat(float64(mw)/1000, 'f', -1, 64) + " W"
}

// removeDaemonSet is -remove-daemonset: it deletes the agents' DaemonSet
// and waits until it is gone. The DaemonSet stays, marked as being deleted,
// until its last pod has stopped; each agent sees the mark when it is told
// to stop and puts its GPUs back to their default limits first.
func removeDaemonSet(client *kube.Client, cfg config) error {
	ctx, cancel := context.WithTimeout(context.Background(), cfg.removeTimeout)
	defer cancel()

	ds := cfg.DaemonSet
	if err := client.DeleteDaemonSet(ctx, ds.Namespace, ds.Name); err != nil {
		return err
	}
	log.Printf("deleting daemonset %s/%s; waiting for its agents to put every GPU back to its default limit and stop", ds.Namespace, ds.Name)
	for {
		// Gone is the only answer that ends the wait: "being deleted" is
		// the state the agents are still stopping in.
		exists, err := client.DaemonSetExists(ctx, ds.Namespace, ds.Name)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Printf("%v; asking again", err)
		case err == nil && !exists:
			log.Printf("daemonset %s/%s is gone", ds.Namespace, ds.Name)
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("daemonset %s/%s was not gone after %s", ds.Namespace, ds.Name, cfg.removeTimeout)
		case <-time.After(time.Second):
		}
	}
}
