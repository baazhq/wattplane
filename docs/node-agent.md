# Node agent

`wattplane-node-agent` runs on every GPU node. It does four things:

1. **Discover.** It reads its node from Kubernetes and its GPUs from the DCGM exporter on the node.
2. **Register.** It sends the node and its GPUs to the inventory manager (`RegisterNode`).
3. **Report.** It sends a reading of every GPU (`ReportSamples`) at the interval the inventory manager asks for, 2 seconds by default.
4. **Limit.** Each `ReportSamples` answer carries the power limit the site controller wants on each GPU. The agent either sets it through NVML or logs it as a recommendation. See [Power limits](#power-limits).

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
| Power draw, energy counter | DCGM exporter on a real node. **Simulated** with `-simulate-power` |
| Enforced limit | NVML with `-nvml`. Without it, the DCGM exporter on a real node, or simulated with `-simulate-power` |
| Lowest, highest and default power limit | NVML with `-nvml`. Without it, a table by GPU product (`-power-profiles`) |
| Safe power limit | The table by GPU product, moved into the GPU's real range when NVML gives one |

The agent reads no temperature. Temperature is read from the DCGM exporter directly by whatever needs it.

### What neither source gives

- **The limits a GPU accepts.** Node labels and the DCGM exporter do not carry them. With `-nvml` the agent asks the GPU's driver. Without it they come from a table by product name: the built-in table is `internal/gpu/dcgm/profiles.yaml`, and `-power-profiles` replaces it. A product that is not listed gets the `default` entry. The table is also used for a GPU whose driver reports no power limit.
- **The enforced limit, by default.** NVIDIA's exporter exports it only when its metric list turns it on (`DCGM_FI_DEV_BOARD_POWER_LIMIT_ENFORCED_WATTS`, or `DCGM_FI_DEV_ENFORCED_POWER_LIMIT` on older versions). With `-nvml` the agent reads it back from the driver instead. With neither, the agent reports the product's default limit.
- **Power on fake GPUs.** The fake GPU operator's exporter reports utilization and memory only. See below.
- **A way to set a limit.** The DCGM exporter is read-only. Limits are set through NVML.

## Power limits

The inventory manager answers every report with the limit the site controller wants on each GPU and how long those limits stay valid. `-limit-mode` says what the agent does with them.

| Mode | What the agent does |
|---|---|
| `recommend` (default) | Changes nothing on the GPU. It logs each wanted limit once, with the command that applies it, and logs again when the GPU enforces it |
| `autonomous` | Sets each wanted limit on its GPU through NVML. The next sample reads back what the GPU enforces |

A recommendation in the log looks like this:

```
GPU 0 (GPU-8a1b...): recommended limit 200 W, enforcing 350 W; to apply: nvidia-smi -i GPU-8a1b... -pl 200
```

The agent tells the inventory manager its mode when it registers. For a node in `recommend` mode the inventory manager stores each recommendation, pending until the GPU reports the wanted limit as enforced, so that a UI can list them (`RecommendationService`).

In both modes:

- A limit is acted on only while it is valid, which is while the site controller keeps recording supply readings. The fall to the safe limit when limits run out is roadmap step 2.
- A wanted limit outside the range the GPU accepts is never set and never rounded into range. The agent logs it and leaves the GPU alone.
- A GPU that already enforces the wanted limit is left alone.
- A set that fails is logged once and tried again at every report.

### NVML

`-nvml` makes the agent load the NVIDIA driver's library, `libnvidia-ml.so.1`, and use it for three things: the range and default limit of each GPU at discovery, the enforced limit in every sample, and setting a limit. This is the same call `nvidia-smi -pl` makes. The agent does not run `nvidia-smi`.

On a real node the agent's container needs:

- the driver's library, which the NVIDIA container runtime mounts into a container that asks for it (`runtimeClassName: nvidia` and `NVIDIA_VISIBLE_DEVICES=all`), or `-nvml-library` with a path mounted from the host;
- root, to set a limit. Reading limits needs no privilege, so `recommend` mode with `-nvml` runs as any user.

`-limit-mode=autonomous` needs `-nvml`. The one exception is `-simulate-power` without `-nvml`: the limit is then set on the simulated power only, which is enough to try the control loop with no NVML at all.

The agent finds a GPU in NVML by the UUID the DCGM exporter reports. `-nvml-by-index` lets it fall back to the GPU's index when NVML does not know the UUID. It exists for the kind cluster below and must stay off on a real node, where the two always agree.

### Simulated power

Power is the only thing wattplane simulates, and only with `-simulate-power`. Each GPU then:

- enforces the limit NVML reports with `-nvml`, or else its product's default limit until a limit is set,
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
| `-limit-mode` | `recommend` | `recommend` logs each wanted limit for a person to apply. `autonomous` sets it |
| `-nvml` | off | Read each GPU's limits from NVML and set limits through it |
| `-nvml-library` | the loader's search path | Path of `libnvidia-ml.so.1` |
| `-nvml-by-index` | off | Find a GPU by index when NVML does not know its UUID. Development clusters only |
| `-simulate-power` | off | Simulate draw and energy, and the enforced limit when `-nvml` is off. For fake GPUs |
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

The script creates a cluster with two workers, installs the fake GPU operator with 4 GPUs per worker and NVIDIA's nvml-mock, builds and loads the wattplane image, and deploys Postgres, the inventory manager and the node agent. It then checks two things:

1. All 8 GPUs are in Postgres with a fresh reading.
2. Every GPU takes a limit. The script writes a wanted limit of 200 W for every GPU, and the site controller's heartbeat, straight into Postgres, because the site controller does not run on the cluster yet. The agents, in `autonomous` mode, set it through NVML. The check passes when every GPU reports 200 W enforced and `nvidia-smi` on each node shows the same.

The `kind` workflow runs the same script on every pull request.

### NVML on the kind cluster

The GPUs, their labels and their metrics still come from the fake GPU operator, as before. [nvml-mock](https://github.com/NVIDIA/k8s-test-infra) only adds what the fake operator lacks: a `libnvidia-ml.so.1` on each worker that accepts a power limit and reports it back to every process on the node. The agent mounts it from `/var/lib/nvml-mock` and runs as root to write to it.

Two things to know:

- The fake GPU operator has its own nvml-mock pools (`backend: mock`), but its release 0.2.1 pins an nvml-mock build from before power limits could be set, so wattplane installs nvml-mock itself, at 0.9.0. Setting a limit works from nvml-mock 0.5.0.
- nvml-mock gives its GPUs the same UUIDs on every node, and they are not the UUIDs the fake operator's exporter reports. The GPU's identity stays the exporter's, and the agent addresses NVML by index (`-nvml-by-index`).

One limit of the fake GPU operator: it derives a GPU's UUID from the node name and index only. Two clusters with the same node names get the same UUIDs, and the inventory treats a UUID as one GPU. Use one fake cluster per inventory.

## When things go wrong

| What happens | What the agent does |
|---|---|
| The inventory manager, the Kubernetes API or the DCGM exporter is not reachable at start | Tries to register again after 1 s, then 2 s, doubling up to 30 s |
| A report does not go through, or the exporter or NVML cannot be read | Logs it once and tries again every interval. Logs again when reports resume |
| NVML cannot be loaded at start (`-nvml`) | Exits with the error, and its pod is restarted |
| A limit cannot be set | Logs it once and tries again at every report |
| The inventory manager answers `register_required` (its database was reset, or it does not know a GPU) | Registers again at once |
| The node's labels, kernel or GPUs change | Notices at the next rediscovery and registers again |

The agent stops only when it is told to (`SIGINT` or `SIGTERM`).
