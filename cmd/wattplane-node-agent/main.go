// Command wattplane-node-agent runs on every GPU node. It reads its node
// from Kubernetes and its GPUs from the DCGM exporter on the node, registers
// them with the inventory manager and reports a sample of each GPU every few
// seconds.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/gpu/dcgm"
	"github.com/baazhq/wattplane/internal/kube"
	"github.com/baazhq/wattplane/internal/nodeagent"
)

const (
	_clusterEnv  = "WATTPLANE_CLUSTER"
	_nodeNameEnv = "NODE_NAME"
	// _version is reported to the inventory manager as the agent version.
	_version = "dev"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "wattplane-node-agent:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		inventoryAddr = flag.String("inventory", "localhost:9090", "address of the inventory manager's gRPC API")
		cluster       = flag.String("cluster", "", "name of the Kubernetes cluster this node is in (default: $"+_clusterEnv+")")
		nodeName      = flag.String("node-name", "", "Kubernetes node name (default: $"+_nodeNameEnv+")")
		basePowerMW   = flag.Int64("base-power-mw", 0, "power of everything on the node that is not a GPU, in milliwatts")
		kubeAPI       = flag.String("kube-api", "", "address of the Kubernetes API, such as that of \"kubectl proxy\" (default: the cluster the pod runs in)")
		dcgmURL       = flag.String("dcgm-url", "", "URL of the node's DCGM exporter metrics (default: found through the Kubernetes API)")
		dcgmNamespace = flag.String("dcgm-namespace", dcgm.DefaultNamespace, "namespace of the DCGM exporter pods")
		dcgmSelector  = flag.String("dcgm-selector", dcgm.DefaultPodSelector, "label selector of the DCGM exporter pods")
		dcgmPort      = flag.Int("dcgm-port", dcgm.DefaultPort, "metrics port of the DCGM exporter pods")
		powerProfiles = flag.String("power-profiles", "", "YAML file with the power limits of each GPU product (default: built in)")
		simulatePower = flag.Bool("simulate-power", false, "simulate each GPU's power draw, enforced limit and energy; for fake GPUs, whose DCGM exporter reports no power")
		rediscover    = flag.Duration("rediscover-interval", nodeagent.DefaultRediscoverInterval, "how often to look for a change in the node and its GPUs")
	)
	flag.Parse()

	if *cluster == "" {
		*cluster = os.Getenv(_clusterEnv)
	}
	if *cluster == "" {
		return errors.New("no cluster name: set -cluster or $" + _clusterEnv)
	}
	if *nodeName == "" {
		*nodeName = os.Getenv(_nodeNameEnv)
	}
	if *nodeName == "" {
		return errors.New("no node name: set -node-name or $" + _nodeNameEnv)
	}
	if *rediscover <= 0 {
		return fmt.Errorf("-rediscover-interval %s: must be positive", *rediscover)
	}

	var (
		kubeClient *kube.Client
		err        error
	)
	if *kubeAPI != "" {
		kubeClient, err = kube.New(*kubeAPI, "", nil)
	} else {
		kubeClient, err = kube.InCluster()
	}
	if err != nil {
		return err
	}

	var profiles dcgm.Profiles
	if *powerProfiles != "" {
		profiles, err = dcgm.LoadProfiles(*powerProfiles)
	} else {
		profiles, err = dcgm.BuiltinProfiles()
	}
	if err != nil {
		return err
	}

	var scraper dcgm.Scraper = &dcgm.NodeScraper{
		Pods:        kubeClient,
		NodeName:    *nodeName,
		Namespace:   *dcgmNamespace,
		PodSelector: *dcgmSelector,
		Port:        *dcgmPort,
	}
	if *dcgmURL != "" {
		scraper = &dcgm.URLScraper{URL: *dcgmURL}
	}
	backend, err := dcgm.New(scraper, dcgm.Options{Profiles: profiles, SimulatePower: *simulatePower})
	if err != nil {
		return err
	}

	// Unencrypted for now; mutual TLS comes before any real site.
	conn, err := grpc.NewClient(*inventoryAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("inventory manager at %s: %w", *inventoryAddr, err)
	}

	agent, err := nodeagent.New(inventoryv1.NewAgentServiceClient(conn), kubeClient, backend, nodeagent.Config{
		Cluster:            *cluster,
		NodeName:           *nodeName,
		BasePowerMW:        *basePowerMW,
		AgentVersion:       _version,
		RediscoverInterval: *rediscover,
	})
	if err != nil {
		_ = conn.Close()
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runErr := agent.Run(ctx)
	return errors.Join(runErr, conn.Close())
}
