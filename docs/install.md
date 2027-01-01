# Install

This page is for a person who puts WattPlane on a Kubernetes cluster with real GPUs. It goes from the two Helm charts to the first-run check, and says what to do when something goes wrong. For a local cluster with simulated GPUs, see the [quick start](quick-start.md).

| Chart | What it installs | Where |
|---|---|---|
| `wattplane-server`, installed as the release `wattplane` | Postgres, the inventory manager, the site controller, the simulator and the web console | Once, on a management node or cluster |
| `wattplane-node-agent` | The node agent | On every GPU server, once for each site, with the command that site's page in the console shows |

The image and both charts are on Docker Hub, under the account `baazhq`: the image `baazhq/wattplane` and the charts `oci://registry-1.docker.io/baazhq/wattplane-server` and `oci://registry-1.docker.io/baazhq/wattplane-node-agent`. [CONTRIBUTING.md](../CONTRIBUTING.md#building-and-publishing) says how to build them yourself.

## What you need

- A Kubernetes cluster whose GPU servers are run by the NVIDIA GPU operator, with its DCGM exporter.
- Helm 3 and `kubectl` with access to the cluster.
- A default storage class, for the database's volume of 10 GiB, or a Postgres of your own.

## Install the server

```sh
helm install wattplane oci://registry-1.docker.io/baazhq/wattplane-server \
  --namespace wattplane --create-namespace \
  --set console.email=you@example.com \
  --set console.password='<a password>'
```

The account is all the chart must be told. Helm hashes the password, and only the hash reaches the cluster. The chart makes every other secret itself, once: the database's password, the key that signs the console's cookies, the key the sites' tokens are made with, and the token of an [external cap](external-cap.md#the-token) on the simulated side.

When the pods are ready, open the console:

```sh
kubectl -n wattplane port-forward service/wattplane-console 8090:8090
```

and sign in at `http://localhost:8090`. The install starts with no site and no GPU server. The console serves plain HTTP and has one account: reach it this way, or behind access control of your own.

## Add your GPU servers

Make a site in the console. For a real site "Create site" leads to its "Add GPU servers" page; later it is "Add servers" on the site's GPUs page. The page shows a command with the site's token:

```sh
helm install wattplane-agent \
  oci://registry-1.docker.io/baazhq/wattplane-node-agent \
  --namespace wattplane --create-namespace \
  --set inventory.address=wattplane-inventory-manager.wattplane:9090 \
  --set site.token=<the site's token>
```

Run it as it is shown, where the site's servers are. A server that sends this token joins this site and no other. The servers appear in the console within a minute. One agent runs on every node the GPU operator runs a DCGM exporter on. It runs as root, because the driver lets only root change a GPU's power limit.

**Set the DCGM exporter's interval to 2 seconds or less.** The agent reports every 2 seconds and can only report what the exporter last collected. NVIDIA's exporter commonly collects every 30 seconds. With the GPU operator, add `DCGM_EXPORTER_INTERVAL=1000`, in milliseconds, under `dcgmExporter.env`.

### Several real sites

One WattPlane runs many real sites ([live.md](live.md#many-real-sites)). Nothing more is installed on the management node for a further site: make the site in the console and run its command.

- **A site on a cluster of its own.** Run the command as shown, on that cluster. `inventory.address` must be an address at which that cluster reaches the management node's inventory manager, so replace the one shown when the site is elsewhere. Give each cluster a name with `--set cluster=NAME`: a server is known by its cluster's name and its node name.
- **Sites that share a cluster.** On the site's page choose "A cluster shared with other sites". It shows two commands: one labels the site's servers, `kubectl label node <server> <server> wattplane-site=lab-rack`, and one installs the chart under a release of the site's own, `wattplane-agent-lab-rack`, with `--set nodeSelector.wattplane-site=lab-rack` beside the site's token. Each site's agents then run only on that site's servers.

A server belongs to one site at a time. To move one, remove it from its site's release or label and add it to the other's: the other site takes it once the first has not heard from it for its `inventory.node_stale_after` ([settings.md](settings.md#a-real-site)).

## Recommend only, Set limits, and putting limits back

The agents start in Recommend only. They read your GPUs, store the limit WattPlane wants for each, and set nothing. "Set limits" on a site's GPUs page turns limits on for that site's GPUs and for no other site's, and "Stop setting limits" turns them off, with the choice to leave the limits or put every GPU back to its default ([console.md](console.md#set-limits)).

A GPU is put back to its default limit, the one the driver reports as the default, in three ways:

1. **"Back to default limits"** in the console. Each agent sets every GPU to its default once, and WattPlane ends in Recommend only.
2. **Removing the agents.** `helm uninstall wattplane-agent` ends with every GPU of the cluster at its default limit, whatever the mode was. `kubectl delete daemonset` of the agents' DaemonSet does the same. `helm uninstall --no-hooks` does not.
3. **By hand**, on the server or in the agent's pod, as root:

   ```sh
   wattplane-node-agent -restore-limits
   ```

   It asks only the driver, so it needs no Kubernetes API, no inventory manager and no token. Stop setting limits first, or a running agent sets its limits again.

**A restart never puts limits back.** A pod that restarts, an upgrade, a crash or a drained node leaves every limit as it is. On a site with little power, GPUs that jump to full power while nothing is deciding is the dangerous direction.

**When limits stop arriving**, each agent brings every GPU that enforces more than its safe limit down to it, by itself, and holds it there until limits arrive again. Limits stay in force for 15 seconds after the site controller's last tick (`inventory.limits_valid_for`). The safe limit is `gpu.safe_limit`, fitted into the range each GPU accepts, and each GPU model's own safe limit when none is stored.

## The first-run check

```sh
make real-check
```

runs against the cluster of your current `kubectl` context, from a clone of the repository. **It changes the power limit of every GPU for a few minutes**: down to the lowest limit each accepts, then to its safe limit, then back to its default. Run it before anything that matters uses the GPUs.

| Step | Passes when |
|---|---|
| 1. Read | Every GPU reports its model, a limit range from the driver, the limit it enforces and its power draw, and the pod on it where there is one |
| 2. Recommend | With the simulated site's power taken away, a recommendation is stored for every GPU, and no GPU's limit changes for 30 seconds |
| 3. Set | With limits turned on, every GPU enforces the wanted limit within two report intervals. It prints the slowest |
| 4. Fail safe | With the site controller stopped, every GPU is at its safe limit within `inventory.limits_valid_for` plus one report interval. It prints the time |
| 5. Restore | Every GPU is back at its default limit |

A failed step does not stop the ones after it. The check ends with the site controller running and the agents in Recommend only, whether it passed or failed, and writes `out/real-check/report.txt`: the date, the cluster, each GPU's model and driver version, and the five results.

It refuses to start when a server reports simulated power, when a server does not report, or while a replay runs. `WATTPLANE_NAMESPACE` and `WATTPLANE_RELEASE` name the server chart's namespace and release when they are not `wattplane`, and `KUBE_CONTEXT` another context.

## Where the site's power comes from

The GPUs are real. The site is simulated or real, and you choose which when you make it ([concepts.md](concepts.md#simulated-sites-and-real-sites)).

- **A simulated site** replays a recorded day on your GPUs. The chart's simulator plays the power side, and the limits that reach your GPUs are the ones that day asks for. The tag reads "Simulated site, real GPUs".
- **A real site** follows the place's power as it is now. [live.md](live.md) has the steps.

A real Solar + battery site is read through an evcc of its own, at the address typed for that site on New site. The chart's `evcc` block gives the address New site offers: an evcc that runs already (`evcc.url`) or one the chart runs (`evcc.enabled`). [evcc.md](evcc.md) has both.

## Base power

A server's base power is what everything on it that is not a GPU draws. WattPlane takes it off the site's limit before it shares the rest among the GPUs, so a wrong value means the GPUs get too much or too little.

**As a fixed number**, which is how the chart installs: `config.base_power.static_watts` of the agent chart, 0 until you set it.

**From the server's BMC**, over Redfish:

```sh
kubectl -n wattplane create secret generic wattplane-bmc \
  --from-literal=username=<user> --from-literal=password='<password>'
helm upgrade wattplane-agent oci://registry-1.docker.io/baazhq/wattplane-node-agent \
  --namespace wattplane --reuse-values \
  --set config.base_power.source=redfish \
  --set 'config.base_power.redfish.address=${NODE_NAME}-bmc.mgmt.example' \
  --set redfish.existingSecret=wattplane-bmc
```

`${NODE_NAME}`, and any other environment variable of the pod, is filled in inside the address, so one value serves every server. The agent asks the BMC for the server's power every 10 seconds (`agent.base_power_poll_interval`) and takes off what the GPUs drew. It only reads, and an account with the read-only role is enough. It finds the reading by itself in `EnvironmentMetrics`, in `Power` or in the power supplies of `PowerSubsystem`, whichever the BMC has. The BMC's certificate is not checked, since a BMC's certificate is almost always self-signed: keep BMCs on a private management network. When the BMC stops answering, the last value stays.

## The label for firm and flexible work

One label on a pod says how the work on its GPU takes a lower limit ([concepts.md](concepts.md#firm-and-flexible-work)):

```yaml
metadata:
  labels:
    wattplane.baaz.dev/class: firm      # or: flexible
```

A GPU with no pod is flexible. So is a pod without the label or with any other value. A changed label is seen within 30 seconds. A GPU shared by several pods is firm if any of them is.

## When something goes wrong

| What happens | What the agent does, and what to do |
|---|---|
| The inventory manager, the Kubernetes API or the DCGM exporter cannot be reached at start | It tries again after 1 s, then 2 s, doubling up to 30 s |
| A call without the site's token, or with a wrong one | The inventory manager refuses it, and the server never appears. Run the console's command as shown |
| A report does not go through, or the exporter or the driver cannot be read | It logs once and tries again every interval. Once its limits run out, it brings its GPUs down to the safe limit |
| The site controller stops | Every GPU goes to its safe limit, and back when the controller returns |
| The BMC does not answer | The base power stays at its last value, or at `static_watts` if there never was a reading |
| The driver's library cannot be loaded | The agent exits with the error. On a node whose default runtime is not NVIDIA's, set `runtimeClassName: nvidia` |
| A GPU refuses a limit, as some drivers and virtual machines do | The agent tries again at every report, and the console shows "Limit refused" with the driver's words |
| A wanted limit is outside the range the GPU accepts | It is never set and never rounded into range. The agent logs it |
| Limits must go back to their defaults now | "Back to default limits", or `wattplane-node-agent -restore-limits` on the server |
| The same draw in many reports in a row | The DCGM exporter collects too seldom: see its interval above |

## Values of the server chart

| Value | As installed | What it does |
|---|---|---|
| `console.email` | none | The email of the console's one account. Required at the first install |
| `console.password` | none | Its password. Required at the first install, unless `console.passwordHash` is set |
| `console.passwordHash` | none | A bcrypt hash in place of the password: what `wattplane-console -hash-password` prints |
| `console.sessionKey`, `console.tokenKey` | made once | The key that signs the cookies, and the key the site's token is made with. The token key must never change: the agents run with the token it made |
| `console.existingSecret` | none | A Secret of your own with the keys `email`, `password-hash`, `session-key` and `token-key` |
| `console.agentChart` | the agent chart on Docker Hub | The agents' chart in the install command |
| `console.agentInventory` | the inventory manager's Service | `host:port` of the inventory manager as the agents reach it |
| `console.docsUrl` | `https://github.com/baazhq/wattplane/blob/main/docs/` | Where the "Docs" links lead |
| `console.sourceUrl` | `https://github.com/baazhq/wattplane` | Where the "Source code" links lead. A changed version points at its own source, as the licence asks |
| `console.service.type`, `.port`, `.annotations` | `ClusterIP`, 8090 | The console's Service |
| `postgres.enabled` | `true` | The bundled Postgres. `false`: set `database.url` or `database.existingSecret` |
| `postgres.image`, `postgres.password` | `postgres:16`, made once | |
| `postgres.persistence.enabled`, `.size`, `.storageClass` | `true`, `10Gi`, the cluster's default | The database's volume. Without it the database is lost with its pod |
| `database.url`, `database.existingSecret` | none | A Postgres that exists, as a URL, or a Secret with that URL under the key `url` |
| `budget.token`, `budget.existingSecret` | made once | The token of an external cap, or a Secret with it under the key `token` |
| `inventoryManager.config` | 2 s reports, 5 s stale, limits valid 15 s | Keys of the inventory manager's config file |
| `inventoryManager.service.type`, `.port`, `.annotations` | `ClusterIP`, 9090 | The Service the agents reach |
| `simulator.config` | | Keys of the simulator's config file |
| `controller.config` | the site's clock `UTC`, a tick every 2 s | Keys of the site controller's config file. Set `controller.config.site.time_zone` to the site's time zone |
| `evcc.url`, `evcc.enabled`, `evcc.link`, `evcc.interval` | none, `false`, none, `10s` | [evcc.md](evcc.md) |
| `registry` | `baazhq` | Where the image and the charts are: an account on Docker Hub, or a registry with its host and a path |
| `image.repository`, `image.tag`, `image.pullPolicy` | `baazhq/wattplane`, the chart's `appVersion`, `IfNotPresent` | The one image every program runs |
| `imagePullSecrets` | none | Secrets with the credentials of a private repository, as `[{name: ...}]` |
| `nodeSelector`, `tolerations`, `podAnnotations`, `*.resources` | none | For the chart's pods |

Every program reads one config file from its ConfigMap ([configuration.md](configuration.md)). No ConfigMap holds an account, a key or a token.

## Values of the agent chart

| Value | As installed | What it does |
|---|---|---|
| `inventory.address` | none | `host:port` of the inventory manager, as the agents reach it. Required |
| `site.token`, `site.existingSecret` | none | The site's token, or a Secret with it under the key `token`. One is required. The token says which site the servers join |
| `cluster` | `default` | The name WattPlane knows this cluster by. A server is known by this name and its node name, so two clusters of one site need two names |
| `config` | `limit_mode: recommend`, the driver's library on, base power 0 W | Keys of the agent's config file ([configuration.md](configuration.md#node-agent)) |
| `uninstall.timeoutSeconds` | 120 | How long `helm uninstall` waits for the agents to put every limit back |
| `redfish.existingSecret` | none | A Secret with the BMC's account under `username` and `password` |
| `nodeSelector` | `nvidia.com/gpu.deploy.dcgm-exporter: "true"` | The nodes that get an agent. Where sites share a cluster, add the label that sets one site's servers apart, such as `wattplane-site: lab-rack`, and install the chart once for each site ([Several real sites](#several-real-sites)) |
| `tolerations` | `nvidia.com/gpu` `NoSchedule` | |
| `runtimeClassName` | none | Such as `nvidia`, where the NVIDIA runtime is not the node's default |
| `registry`, `image.*`, `imagePullSecrets` | as the server chart | |
| `securityContext`, `extraEnv`, `resources`, `podAnnotations`, `extraVolumes`, `extraVolumeMounts`, `extraContainers` | root, the driver's library | Passed into the agents' pods |

To install from a private repository, make a Secret with its credentials in the namespace, name it in `imagePullSecrets` of both charts, and run `helm registry login` first. The console's command for the agents does not carry `imagePullSecrets`: add the same `--set` to it.

## Upgrading and removing

```sh
helm upgrade wattplane oci://registry-1.docker.io/baazhq/wattplane-server --namespace wattplane
```

An upgrade keeps what the chart made at the first install: the password, the keys and the tokens. Values you set again replace them.

```sh
helm uninstall wattplane-agent --namespace wattplane
helm uninstall wattplane --namespace wattplane
```

Remove the agents first, every site's release of them: that is what puts every GPU back to its default limit. If that step fails, `helm uninstall` says so and the release stays: read `kubectl -n wattplane logs job/wattplane-agent-uninstall` and run it again.

`helm uninstall wattplane` leaves three things on the cluster, so that the next install of the same release finds its data and its agents' token again: the database's volume `data-wattplane-postgres-0`, the Secret `wattplane-database` and the Secret `wattplane-console`. Delete them by hand to start over.

## What it does not do

- **No TLS between the agents and the server.** The node agents and the inventory manager talk in the clear, and so do the site's token and the token of an external cap. Keep them on one cluster network, and carry the connection from a site elsewhere to the management node over a private network of your own. This holds for every site, simulated or real.
- **The charts are checked on a local cluster.** `make demo-install` installs the server chart on the local cluster with nothing set but the account, runs the console's install command as shown, upgrades and uninstalls. It has not met a real cluster yet.
