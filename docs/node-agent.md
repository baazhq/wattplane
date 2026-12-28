# Node agent

The numbers of the kind cluster on this page are those of the `l40s` fleet: `make kind-up FLEET=l40s`.

`wattplane-node-agent` runs on every GPU node. It does four things:

1. **Discover.** It reads its node from Kubernetes and its GPUs from the DCGM exporter on the node.
2. **Register.** It sends the node and its GPUs to the inventory manager (`RegisterNode`).
3. **Report.** It sends a reading of every GPU (`ReportSamples`) at the interval the inventory manager asks for, 2 seconds by default.
4. **Limit.** Each `ReportSamples` answer carries the power limit the site controller wants on each GPU. The agent either sets it through NVML or logs it as a recommendation. It starts by setting nothing. See [Power limits](#power-limits).
5. **Safe limit.** When the limits stop being renewed, the agent brings every GPU down to its safe limit. See [When limits run out](#when-limits-run-out).
6. **Base power.** It reads the server's power from its BMC over Redfish and works out the node's base power, everything on the node that is not a GPU. See [Base power](#base-power).
7. **Restore.** When it is told to, and when it is uninstalled, it puts every GPU back to its default limit. A restart never does. See [Putting limits back](#putting-limits-back).

Each answer also carries the [settings](settings.md) in force, so a changed interval, mode or safe limit takes effect with no restart.

## Where each value comes from

The agent reads the same two sources on a real GPU node and on a development cluster. On a real node the GPU operator and NVIDIA's dcgm-exporter fill them. On a kind cluster the [fake GPU operator](https://github.com/run-ai/fake-gpu-operator) fills them for GPUs that do not exist.

| Value | Source |
|---|---|
| Node name, cluster name | Agent configuration |
| Base power | The server's BMC, over Redfish. A fixed value from the agent configuration when no BMC is read. See [Base power](#base-power) |
| Node labels, including the GPU operator's `nvidia.com/gpu.*` labels | Kubernetes Node object |
| Kernel version | Kubernetes Node object |
| Driver version | Node label `nvidia.com/cuda.driver-version.full`, or the `nvidia.com/cuda.driver.major`, `.minor` and `.rev` labels |
| GPU UUID, index, model, memory, PCI bus id | DCGM exporter (labels `UUID`, `gpu`, `modelName`, `pci_bus_id`, and the framebuffer metrics) |
| Utilization | DCGM exporter |
| The pod using each GPU | DCGM exporter (labels `namespace` and `pod`) |
| Workload class | The pod's label `wattplane.baaz.dev/class`, from the Kubernetes Pod object. See [Workload class](#workload-class) |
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

## Workload class

Every sample of a GPU carries a class, which says how the work on it takes a lower power limit: `firm` work keeps its power and `flexible` work gives way first. The site controller uses it when the supply does not cover every GPU at full power ([settings.md](settings.md#firm-and-flexible)).

The class is the value of one label on the pod that uses the GPU:

```yaml
metadata:
  labels:
    wattplane.baaz.dev/class: firm    # or flexible
```

That label is all WattPlane knows about a workload. It knows none by name.

- The agent takes the pod from the `namespace` and `pod` labels on the exporter metrics it already reads, and reads that pod's labels from the Kubernetes API. It needs `get` and `list` on pods.
- A GPU with no pod is `flexible`. So is a pod without the label, with any other value, or one that is gone.
- A pod's answer is remembered and read again once per rediscover interval (30 seconds), so a changed label is seen without a restart.
- While the Kubernetes API does not answer, a pod keeps the class it had. A pod the agent has never read is `flexible` until it can be: the class that gives way.
- A GPU shared by several pods is `firm` if any of its pods has the label `wattplane.baaz.dev/class: firm`. The pod sent with the sample is then the first firm pod, by namespace and then name. With no firm pod the GPU is `flexible`, and the pod sent is the first pod by the same order.

The agent sends the class, the pod's namespace and its name with each sample. They are stored on the GPU's row, and the class with every sample in `gpu_samples` ([database.md](database.md)).

## Base power

A node's base power is what everything on it that is not a GPU draws: CPUs, memory, fans, disks, network cards and the power supplies' own losses. The site controller takes every node's base power off the supply before it shares the rest among the GPUs, so a wrong value means GPUs get too much or too little.

It is stored in milliwatts (`nodes.base_power_mw`; mW, thousandths of a watt, the unit NVML uses). The config file takes watts.

### From the BMC

With `base_power.source: redfish` the agent asks the server's BMC for the server's power every 10 seconds, or as often as the `agent.base_power_poll_interval` setting says. The config needs three things: the BMC's address, a user name and a password. Redfish is the HTTP API every current BMC speaks: iDRAC, iLO, XClarity, OpenBMC, Supermicro. The agent only reads; it changes nothing on the BMC.

A BMC reports its chassis's power in one of three places, depending on its age. The agent tries them in this order and remembers the one that answered, so there is nothing to configure:

1. `PowerWatts.Reading` of the chassis's `EnvironmentMetrics`. Redfish 2020.4 and later.
2. `PowerControl[0].PowerConsumedWatts` of the chassis's `Power`. The older resource, which most BMCs in service still have.
3. The sum of `InputPowerWatts.Reading` of each power supply under `PowerSubsystem`. For a BMC that has neither.

It reads the first chassis that gives a reading.

A BMC measures the whole server, GPUs included. So with every report the agent takes off what the GPUs drew in that report's samples:

```
base power = BMC reading − sum of the GPUs' power draw      (never below zero)
```

The BMC and the GPUs are not read at the same instant, so the result moves a little when the GPUs' draw changes quickly.

The one exception is `simulate_power`: simulated GPUs draw nothing a BMC could measure, so nothing is taken off and the reading is the base power as it is.

Both numbers go to the inventory manager with every report: `nodes.total_power_mw` is the BMC's reading, `nodes.base_power_mw` what is left for the base, and `nodes.base_power_source` is `2`.

When the BMC does not answer:

- Before its first reading, the agent reports `static_watts`.
- After that, the last value stays, and `nodes.base_power_read_at` stops moving. The agent logs once when readings stop and once when they resume.

The BMC is read on its own schedule, apart from the reports, so a slow BMC never delays a report or a limit.

The BMC is read over HTTPS. Its certificate is not checked: a BMC's certificate is almost always self-signed and does not name its IP address. Keep BMCs on a private management network, as is usual. A BMC account with the read-only role is enough.

In a cluster, keep the user name and password out of the ConfigMap: leave both keys out and give the pod `$WATTPLANE_REDFISH_USERNAME` and `$WATTPLANE_REDFISH_PASSWORD` from a Secret.

Every node has its own BMC, and one config file serves every node: `${NODE_NAME}`, and any other environment variable, is filled in inside `address`. `${NODE_NAME}-bmc.mgmt.example` works where BMCs have DNS names; otherwise give each pod its BMC's IP in an environment variable and write `${BMC_IP}`.

### A fixed value

With `base_power.source: static`, the default, the base power is `static_watts` and never changes. `nodes.base_power_source` is `1`.

## Power limits

The inventory manager answers every report with the limit the site controller wants on each GPU and how long those limits stay valid. The limit mode says what the agent does with them. It is the `agent.limit_mode` setting if one is stored, otherwise the agent's `-limit-mode` flag. When it changes, the agent registers again to tell the inventory manager. An agent started without `-nvml` has no way to set a limit and stays in `recommend` mode whatever the setting says.

On real GPUs a person changes the mode from the console and needs no terminal for it: "Set limits" on the GPUs page stores `autonomous`, and "Stop setting limits" stores `recommend` ("Leave limits as they are") or `restore` ("Back to default limits"). The console starts no replay while limits are recommended only ([console.md](console.md#limits-on-real-gpus)).

| Mode | What the agent does |
|---|---|
| `recommend` (default) | Changes nothing on the GPU. It logs each wanted limit once, with the command that applies it, and logs again when the GPU enforces it |
| `autonomous` | Sets each wanted limit on its GPU through NVML. The agent then samples and reports again at once, so the inventory manager sees what the GPU enforces without waiting an interval |
| `restore` | Sets every GPU that enforces another limit to its default limit, once. After that it acts as in `recommend` mode. See [Putting limits back](#putting-limits-back) |

A recommendation in the log looks like this:

```
GPU 0 (GPU-8a1b...): recommended limit 200 W, enforcing 350 W; to apply: nvidia-smi -i GPU-8a1b... -pl 200
```

The agent tells the inventory manager its mode when it registers. For a node in `recommend` or `restore` mode the inventory manager stores each recommendation, pending until the GPU reports the wanted limit as enforced, so that a UI can list them (`RecommendationService`).

In `recommend` and `autonomous` mode:

- A limit is acted on only while it is valid, which is while the site controller keeps recording supply readings.
- A wanted limit outside the range the GPU accepts is never set and never rounded into range. The agent logs it and leaves the GPU alone.
- A GPU that already enforces the wanted limit is left alone.
- A set that fails is logged once and tried again at every report. See [A GPU that refuses a limit](#a-gpu-that-refuses-a-limit).

### A GPU that refuses a limit

Some drivers and some virtual machines refuse a power limit. The agent logs the failed set once and tries again at every report. It also sends what the driver said with the GPU's next sample, and with every sample until a set on that GPU goes through or the agent stops trying, because the limit mode changed or the GPU already enforces the wanted limit.

`ListNodes` returns the message in the GPU's latest sample (`limit_error`), and the console's GPUs page shows "Limit refused" in the GPU's "Limit now" cell. The site controller's plan does not change: it goes on wanting the limit.

### Putting limits back

To restore a GPU is to set its limit to its default limit, the one NVML reports as the default, and then leave the GPU alone. There are three ways to restore, and one thing that never does.

1. **The `restore` mode.** While `agent.limit_mode` is `restore`, each agent that can set limits brings every GPU that enforces another limit to its default, once, and logs it:

   ```
   GPU 0 (GPU-8a1b...): limit set from 155 W to the default of 350 W
   ```

   After that it acts as in `recommend` mode: it acts on no wanted limit and holds no safe limit. "Once" is for each time the agent enters the mode. A GPU is done when its set went through, or when it was found at its default. A set that fails is tried again at every report. A limit a person sets afterwards is left alone. Restoring does not wait for valid limits: it works with the site controller stopped.

2. **Uninstall.** `helm uninstall` of the agent's chart ends with every GPU of that cluster at its default limit, whatever the limit mode was. See [node-agent-chart.md](node-agent-chart.md#uninstalling). The agent's part: when it is told to stop (`SIGTERM`), it asks the Kubernetes API for its own DaemonSet, the one named by `daemonset` in its config file. Only if the API answers that the DaemonSet is gone or is being deleted does the agent restore, and then stop.

3. **By hand.** On the server, or in the agent's pod:

   ```sh
   wattplane-node-agent -restore-limits
   ```

   It sets every GPU NVML knows on this server to its default limit, prints what it did with each, and exits. It asks only NVML, so it needs no Kubernetes API, no DCGM exporter, no inventory manager and no token. It needs root. With `-config` it takes `nvml.library` from the file. While an agent on the same server is in `autonomous` mode with valid limits, that agent sets its limits again at its next report: stop it setting limits first.

**A restart never restores.** A pod that restarts, a rollout, a crash or a drained node leaves every limit as it is. So does an agent that cannot reach the Kubernetes API when it stops, or is not allowed to read its DaemonSet: with no plain answer it changes nothing, and says so in its last log lines. On a site with little power, GPUs that jump to full power while nobody is deciding is the dangerous direction.

### When limits run out

A limit is right only for the supply at the time it was decided. So every answer says how long the limits stay valid, 15 seconds by default, and the site controller renews them with every tick. They run out when:

- the site controller stops, or cannot reach the inventory manager; the inventory manager then answers with a validity of zero;
- the agent cannot reach the inventory manager for as long as its last limits were valid.

Either way nobody can vouch for the supply any more. The agent then brings every GPU that enforces more than its safe limit down to it, and holds it there until valid limits arrive again:

```
limits are no longer in force: the site controller has stopped renewing them, or the inventory manager cannot be reached; holding every GPU at its safe limit
GPU 0 (GPU-8a1b...): limit set from 225 W to the safe limit of 150 W
```

- The safe limit is the `gpu.safe_limit` setting, fitted into the range the GPU accepts. With none stored it is the GPU model's own safe limit from the power table.
- A GPU already at or below its safe limit is left alone. With the supply unseen, the agent never raises a limit.
- In `recommend` mode the agent sets nothing. It logs the safe limit once per GPU, with the command that applies it.
- In `restore` mode the agent holds no safe limit.
- When limits are valid again, the agent sets the wanted limits as usual.

One gap: an agent that starts while the inventory manager is unreachable does not know its GPUs' registration yet, and touches nothing until it has registered.

### NVML

`-nvml` makes the agent load the NVIDIA driver's library, `libnvidia-ml.so.1`, and use it for three things: the range and default limit of each GPU at discovery, the enforced limit in every sample, and setting a limit. This is the same call `nvidia-smi -pl` makes. The agent does not run `nvidia-smi`.

On a real node the agent's container needs:

- the driver's library, which the NVIDIA container runtime mounts into a container that asks for it (`runtimeClassName: nvidia` and `NVIDIA_VISIBLE_DEVICES=all`), or `-nvml-library` with a path mounted from the host;
- root, to set a limit. Reading limits needs no privilege, so `recommend` mode with `-nvml` runs as any user.

`-limit-mode=autonomous` and `-limit-mode=restore` need `-nvml`. The one exception is `-simulate-power` without `-nvml`: the limit is then set on the simulated power only, which is enough to try the control loop with no NVML at all.

The agent finds a GPU in NVML by the UUID the DCGM exporter reports. `-nvml-by-index` lets it fall back to the GPU's index when NVML does not know the UUID. It exists for the kind cluster below and must stay off on a real node, where the two always agree.

### Simulated power

Power is the only thing wattplane simulates, and only with `-simulate-power`. Each GPU then:

- enforces the limit NVML reports with `-nvml`, or else its product's default limit until a limit is set,
- draws its idle power plus its utilization's share of the rest, held down to the enforced limit,
- counts energy as that draw over time, from zero at agent start.

Utilization still comes from the exporter. On the fake GPU operator, a pod sets it with the `run.ai/simulated-gpu-utilization` annotation; a GPU with no pod is idle.

Without `-simulate-power`, an exporter that reports no power draw is an error, not a silent zero.

The agent tells the inventory manager whether its power is simulated when it registers (`simulated_power`), and the console goes by that alone: with every server simulated it is in "Simulation", with every server real in "Real GPUs", and with some of each it starts no replay ([console.md](console.md#simulation-or-real-gpus)). The test-only key `test_report_real_power` makes an agent with `simulate_power` say that its power is real. The agent reports the switch as a fact of its own (`test_switch`), which `ListNodes` returns, so that nothing made this way reads as made on real GPUs: the console's tags of real GPUs end "(test switch)", a run's line starts "Real GPUs (test switch), recorded day", and `make real-check` prints "TEST SWITCH: these GPUs are simulated and report their power as real. This is not a run on real GPUs." first and writes it as the first line of its report. It changes nothing else. `make console-modes` and `make real-check` on kind use it, and so do the screenshots of the pages for real GPUs. Never set it on a real server.

## Running it

In a cluster the agent runs as a DaemonSet with a service account that may `get` nodes and `list` pods in the GPU operator's namespace. The Helm chart `deploy/charts/wattplane-node-agent` makes all of it, from the console's install command ([node-agent-chart.md](node-agent-chart.md)); `deploy/kind/wattplane.yaml` has the same without Helm.

### The site's token

Every call to the inventory manager carries the site's token, from `$WATTPLANE_SITE_TOKEN`; the agent does not start without one. The inventory manager refuses a call without the site's token as `UNAUTHENTICATED`, and the agent logs it and tries again, as for any registration that does not go through. The token comes from a Secret, so it has no key in the config file and no flag. [console.md](console.md#the-install-command) says where it comes from.

### The config file

Everything the agent is told comes from one YAML file, named by `-config`, as for every wattplane program; [Configuration](configuration.md) has the rules they share. In a cluster it is a ConfigMap mounted into the pod. This is every key, with its default:

```yaml
# Address of the inventory manager.
inventory: localhost:9090
# Name of the Kubernetes cluster the node is in. Required here, or in
# $WATTPLANE_CLUSTER.
cluster: ""
# Kubernetes node name. Leave it out in a DaemonSet: it is then $NODE_NAME,
# which the pod spec fills in from spec.nodeName.
node_name: ""
# Address of the Kubernetes API. Empty: the cluster the pod runs in.
kube_api: ""

# recommend: log each wanted limit for a person to apply.
# autonomous: set it. Needs nvml.enabled.
# restore: set each GPU to its default limit once, then as recommend.
# Needs nvml.enabled.
# The agent.limit_mode setting takes its place while one is stored.
limit_mode: recommend
# The DaemonSet the agent's pod belongs to. When the agent is told to stop
# and this DaemonSet is gone or being deleted, the agent is being
# uninstalled, and sets every GPU to its default limit first. Left out: the
# agent never does that. The chart fills both in.
daemonset:
  namespace: ""
  name: ""
# How often to look for a change in the node and its GPUs. The
# agent.rediscover_interval setting takes its place while one is stored.
rediscover_interval: 30s
# When a registration does not go through, the agent waits register_retry,
# then twice as long each time, up to register_retry_max. Not a stored
# setting: these are the waits of an agent that cannot reach the inventory
# manager, which is where stored settings come from.
register_retry: 1s
register_retry_max: 30s

# YAML file with the power limits of each GPU product. Empty: built in.
power_profiles: ""
# Simulate each GPU's draw and energy. For fake GPUs only.
simulate_power: false
# Test only: with simulate_power, say that the GPU power is real, so that
# what is built for real GPUs can be checked on fake ones. Never set it on
# a real server.
test_report_real_power: false

dcgm:
  # URL of the node's exporter metrics. Empty: found through Kubernetes,
  # with the three keys below.
  url: ""
  namespace: gpu-operator
  selector: app=nvidia-dcgm-exporter
  port: 9400

nvml:
  # Read each GPU's limits from NVML and set limits through it.
  enabled: false
  # Path of libnvidia-ml.so.1. Empty: the loader's search path.
  library: ""
  # Find a GPU by index when NVML does not know its UUID. Development
  # clusters only.
  by_index: false

base_power:
  # static: the fixed value below. redfish: read from the server's BMC.
  source: static
  # Watts. The base power when the source is static; what is reported until
  # the BMC's first reading when it is redfish.
  static_watts: 0
  redfish:
    # The BMC's IP address or host name. Required when the source is
    # redfish. ${NODE_NAME} and other environment variables are filled in.
    address: ""
    # The BMC account. Left out: $WATTPLANE_REDFISH_USERNAME and
    # $WATTPLANE_REDFISH_PASSWORD, from a Secret.
    username: ""
    password: ""
```

A key the agent does not know is an error at start, so a misspelt key is not silently ignored.

### Flags

Every flag from before the config file still works, and a flag given on the command line wins over the file. They are for trying something by hand; a deployment should use the file. The BMC has no flags.

| Flag | Default | Meaning |
|---|---|---|
| `-config` | none | The YAML config file above |
| `-inventory` | `localhost:9090` | Address of the inventory manager |
| `-cluster` | `$WATTPLANE_CLUSTER` | Name of the Kubernetes cluster the node is in. Required |
| `-node-name` | `$NODE_NAME` | Kubernetes node name. Required |
| `-base-power-mw` | 0 | The file's `base_power.static_watts`, but in milliwatts: `200000` is 200 W |
| `-limit-mode` | `recommend` | `recommend` logs each wanted limit for a person to apply. `autonomous` sets it. `restore` sets each GPU to its default limit once. The `agent.limit_mode` setting takes its place while one is stored |
| `-daemonset-namespace`, `-daemonset-name` | none | The file's `daemonset.namespace` and `daemonset.name` |
| `-restore-limits` | off | Set every GPU of this server to its default limit through NVML, and exit. See [Putting limits back](#putting-limits-back) |
| `-remove-daemonset` | off | Delete the agent's DaemonSet, wait until it is gone, and exit. What the chart runs before an uninstall; it needs only the two flags above |
| `-remove-timeout` | 2 min | How long `-remove-daemonset` waits |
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
| `-rediscover-interval` | 30 s | How often to look for a change in the node and its GPUs. The `agent.rediscover_interval` setting takes its place while one is stored |
| `-register-retry` | 1 s | Wait before the first retry of a registration that did not go through. It doubles each time |
| `-register-retry-max` | 30 s | Longest wait between retries of a registration |

The agent finds its exporter by listing the pods that match `-dcgm-selector` on its own node, and reads `/metrics` from the first running one. It looks again when that pod stops answering.

### The exporter's own interval

The agent reads the exporter once per report, every 2 seconds unless the `agent.report_interval` setting says otherwise. It can only report what the exporter last collected, and NVIDIA's dcgm-exporter collects on its own interval, which is commonly 30 seconds. Left like that, fifteen reports in a row carry the same draw and utilization.

On a real site, set the exporter's interval to the report interval or less. It takes milliseconds, from `--collect-interval` or the `DCGM_EXPORTER_INTERVAL` environment variable; with the GPU operator that is an entry under `dcgmExporter.env`, such as `DCGM_EXPORTER_INTERVAL=1000`. Change the two together when `agent.report_interval` changes.

With NVML on, the enforced limit does not depend on this: the agent reads it from the driver on every report.

## On a kind cluster

```sh
hack/kind-up.sh        # the cluster, the site, the node agents and the sample workloads; needs docker, kind, kubectl and helm
hack/kind-up.sh bare   # the cluster and the site only
hack/kind-up.sh agents # the node agents on a bare cluster; or by hand, see demo.md
hack/kind-up.sh check  # both, and the use case checked end to end
hack/kind-up.sh down
```

The script creates a cluster with two workers, installs the fake GPU operator with 4 GPUs per worker and NVIDIA's nvml-mock, builds and loads the wattplane image, and deploys Postgres, the inventory manager, the mock inverter, the site controller and the node agent, with a mock BMC beside each agent. Only power is simulated; no limit, heartbeat or base power is written into the database by hand. It then checks:

1. All 8 GPUs are in Postgres with a fresh reading. Each node's base power is the 250 W its BMC reports from the start. It follows when the BMC is told to report 374 W, and again when it is set back to 250 W.
2. Limits follow the supply. With the mock inverter at `at_reserve` every GPU goes to its lowest limit, and at `midday_surplus` to its highest. The site controller decides, and the agents, in `autonomous` mode, set the limits through NVML.
3. A setting changed while everything runs takes effect: a margin that leaves each GPU the middle of its range. `nvidia-smi` on each node shows the same limit.
4. Every decision is in Postgres with the supply reading that caused it.
5. With the site controller scaled to zero, every GPU falls to the `gpu.safe_limit` the script stored, and returns when the controller does.

[The demo](demo.md) does the same by hand.

The `kind` workflow runs the same script, but only when someone starts it by hand on GitHub: it no longer runs on pull requests.

### NVML on the kind cluster

The GPUs, their labels and their metrics still come from the fake GPU operator, as before. [nvml-mock](https://github.com/NVIDIA/k8s-test-infra) only adds what the fake operator lacks: a `libnvidia-ml.so.1` on each worker that accepts a power limit and reports it back to every process on the node. The agent mounts it from `/var/lib/nvml-mock` and runs as root to write to it.

Two things to know:

- The fake GPU operator has its own nvml-mock pools (`backend: mock`), but its release 0.2.1 pins an nvml-mock build from before power limits could be set, so wattplane installs nvml-mock itself, at 0.9.0. Setting a limit works from nvml-mock 0.5.0.
- nvml-mock gives its GPUs the same UUIDs on every node, and they are not the UUIDs the fake operator's exporter reports. The GPU's identity stays the exporter's, and the agent addresses NVML by index (`-nvml-by-index`).

One limit of the fake GPU operator: it derives a GPU's UUID from the node name and index only. Two clusters with the same node names get the same UUIDs, and the inventory treats a UUID as one GPU. Use one fake cluster per inventory.

### The BMC on the kind cluster

A kind node is a container, with no BMC. Each agent pod has a second container running DMTF's [Redfish-Mockup-Server](https://github.com/DMTF/Redfish-Mockup-Server) with the mockup it ships, `public-rackmount1`: a one-chassis rack server whose `EnvironmentMetrics` reports 374 W. A hook of that container sets it to 250 W each time the container starts, so a server reports 250 W from the moment its pod is up. The agent reads it at `http://127.0.0.1:8000`, exactly as it reads a real BMC.

The GPUs' power is simulated on this cluster, so nothing is taken off the reading and each node's base power is 250 W.

The mockup server accepts a `PATCH`, which changes a reading until the container restarts. To make one node's BMC report 300 W:

```sh
kubectl -n wattplane exec <agent pod> -c redfish-mock -- \
  curl -X PATCH -H 'Content-Type: application/json' \
  -d '{"PowerWatts": {"Reading": 300}}' \
  http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics
```

`nodes.base_power_mw` follows within a few seconds, and the site controller shares out the difference on its next tick.

## When things go wrong

| What happens | What the agent does |
|---|---|
| The inventory manager, the Kubernetes API or the DCGM exporter is not reachable at start | Tries to register again after 1 s, then 2 s, doubling up to 30 s (`register_retry`, `register_retry_max`) |
| A report does not go through, or the exporter or NVML cannot be read | Logs it once and tries again every interval. Logs again when reports resume. Once the limits it holds run out, it brings its GPUs down to the safe limit |
| The site controller stops renewing limits | Brings its GPUs down to the safe limit, and sets the wanted limits again when the controller is back |
| The BMC does not answer, or gives no power reading | Logs it once and tries again every poll interval. The base power stays at its last value, or at `static_watts` if there never was a reading |
| NVML cannot be loaded at start (`-nvml`) | Exits with the error, and its pod is restarted |
| A limit cannot be set | Logs it once and tries again at every report. Reports what the driver said, and the console shows "Limit refused" |
| Limits must go back to their defaults now | Store `agent.limit_mode=restore`, or run `wattplane-node-agent -restore-limits` on the server. See [Putting limits back](#putting-limits-back) |
| The inventory manager answers `register_required` (its database was reset, or it does not know a GPU) | Registers again at once |
| The node's labels, kernel or GPUs change | Notices at the next rediscovery and registers again |

The agent stops only when it is told to (`SIGINT` or `SIGTERM`). It then leaves every limit as it is, unless it is being uninstalled.
