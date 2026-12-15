// Command wattplane-node-agent runs on every GPU node. It reads its node
// from Kubernetes and its GPUs from the DCGM exporter on the node, registers
// them with the inventory manager and reports a sample of each GPU every few
// seconds. The limit wanted for each GPU comes back with each report: the
// agent sets it through NVML (-limit-mode=autonomous) or logs it as a
// recommendation (-limit-mode=recommend). When the limits run out, because
// the site controller stopped or the inventory manager cannot be reached, it
// brings every GPU down to its safe limit.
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
	"syscall"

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

	var kubeClient *kube.Client
	if cfg.KubeAPI != "" {
		kubeClient, err = kube.New(cfg.KubeAPI, "", nil)
	} else {
		kubeClient, err = kube.InCluster()
	}
	if err != nil {
		return err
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
	mode := nodeagent.LimitMode(cfg.LimitMode)
	if mode == nodeagent.ModeAutonomous && !cfg.NVML.Enabled && !cfg.SimulatePower {
		return errors.New("limit mode autonomous needs a way to set limits: turn on nvml (nvml.enabled in the config file, or -nvml)")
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
		RediscoverInterval: cfg.RediscoverInterval,
		RetryInterval:      cfg.RegisterRetry,
		RetryMax:           cfg.RegisterRetryMax,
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
