# Node agent

`wattplane-node-agent` runs on every GPU node. It does three things:

1. **Discover.** It reads its node from Kubernetes and its GPUs from the DCGM exporter on the node.
2. **Register.** It sends the node and its GPUs to the inventory manager (`RegisterNode`).
3. **Report.** It sends a reading of every GPU (`ReportSamples`) at the interval the inventory manager asks for, 2 seconds by default.

**It does not apply limits yet.** The limits in the `ReportSamples` response are ignored until roadmap step 1.

## Where each value comes from

The agent reads the same two sources on a real GPU node and on a development cluster. On a real node the GPU operator and NVIDIA's dcgm-exporter fill them. On a kind cluster the [fake GPU operator](https://github.com/run-ai/fake-gpu-operator) fills them for GPUs that do not exist.

| Value | Source |
|---|---|
| Node name, cluster name, base power | Agent configuration |
| Node labels, including the GPU operator's `nvidia.com/gpu.*` labels | Kubernetes Node object |
| Kernel version | Kubernetes Node object |
| Driver version | Node label `nvidia.com/cuda.driver-version.full`, or the `nvidia.com/cuda.driver.major`, `.minor` and `.rev` labels |
| GPU UUID, index, model, memory, PCI bus id | DCGM exporter (labels `UUID`, `gpu`, `modelName`, `pci_bus_id`, and the framebuffer metrics) |
| Utilization | DCGM exporter |
| Power draw, energy counter, enforced limit | DCGM exporter on a real node. **Simulated** with `-simulate-power` |
| Lowest, highest, default and safe power limit | A table by GPU product (`-power-profiles`) |

The agent reads no temperature. Temperature is read from the DCGM exporter directly by whatever needs it.

### What neither source gives

- **The limits a GPU accepts.** Node labels and the DCGM exporter do not carry them, so they come from a table by product name. The built-in table is `internal/gpu/dcgm/profiles.yaml`; `-power-profiles` replaces it. A product that is not listed gets the `default` entry.
- **The enforced limit, by default.** NVIDIA's exporter exports it only when its metric list turns it on (`DCGM_FI_DEV_BOARD_POWER_LIMIT_ENFORCED_WATTS`, or `DCGM_FI_DEV_ENFORCED_POWER_LIMIT` on older versions). Without it the agent reports the product's default limit.
- **Power on fake GPUs.** The fake GPU operator's exporter reports utilization and memory only. See below.
- **A way to set a limit.** The DCGM exporter is read-only. Applying limits (roadmap step 1) needs a write path to the GPU.

### Simulated power

Power is the only thing wattplane simulates, and only with `-simulate-power`. Each GPU then:

- enforces its product's default limit,
- draws its idle power plus its utilization's share of the rest, held down to the enforced limit,
- counts energy as that draw over time, from zero at agent start.

Utilization still comes from the exporter. On the fake GPU operator, a pod sets it with the `run.ai/simulated-gpu-utilization` annotation; a GPU with no pod is idle.

Without `-simulate-power`, an exporter that reports no power draw is an error, not a silent zero.

## Running it

In a cluster the agent runs as a DaemonSet with a service account that may `get` nodes and `list` pods in the GPU operator's namespace. See `deploy/kind/wattplane.yaml`.

| Flag | Default | Meaning |
|---|---|---|
| `-inventory` | `localhost:9090` | Address of the inventory manager |
| `-cluster` | `$WATTPLANE_CLUSTER` | Name of the Kubernetes cluster the node is in. Required |
| `-node-name` | `$NODE_NAME` | Kubernetes node name. Required |
| `-base-power-mw` | 0 | Everything on the node that is not a GPU, in milliwatts |
| `-simulate-power` | off | Simulate draw, enforced limit and energy. For fake GPUs |
| `-power-profiles` | built in | YAML file with the power limits of each GPU product |
| `-dcgm-namespace` | `gpu-operator` | Namespace of the DCGM exporter pods |
| `-dcgm-selector` | `app=nvidia-dcgm-exporter` | Label selector of the DCGM exporter pods |
| `-dcgm-port` | 9400 | Metrics port of the DCGM exporter pods |
| `-dcgm-url` | found through the Kubernetes API | URL of the node's exporter metrics, to skip the pod lookup |
| `-kube-api` | the cluster the pod runs in | Address of the Kubernetes API, such as that of `kubectl proxy` |
| `-rediscover-interval` | 30 s | How often to look for a change in the node and its GPUs |

The agent finds its exporter by listing the pods that match `-dcgm-selector` on its own node, and reads `/metrics` from the first running one. It looks again when that pod stops answering.

## On a kind cluster

```sh
hack/kind-up.sh        # needs docker, kind, kubectl and helm
hack/kind-up.sh down
```

The script creates a cluster with two workers, installs the fake GPU operator with 4 GPUs per worker, builds and loads the wattplane image, deploys Postgres, the inventory manager and the node agent, and then checks that all 8 GPUs are in Postgres with a fresh reading. The `kind` workflow runs the same script on every pull request.

One limit of the fake GPU operator: it derives a GPU's UUID from the node name and index only. Two clusters with the same node names get the same UUIDs, and the inventory treats a UUID as one GPU. Use one fake cluster per inventory.

## When things go wrong

| What happens | What the agent does |
|---|---|
| The inventory manager, the Kubernetes API or the DCGM exporter is not reachable at start | Tries to register again after 1 s, then 2 s, doubling up to 30 s |
| A report does not go through, or the exporter cannot be read | Logs it once and tries again every interval. Logs again when reports resume |
| The inventory manager answers `register_required` (its database was reset, or it does not know a GPU) | Registers again at once |
| The node's labels, kernel or GPUs change | Notices at the next rediscovery and registers again |

The agent stops only when it is told to (`SIGINT` or `SIGTERM`).
