# Node agent Helm chart

`deploy/charts/node-agent` puts the node agent on every GPU server of a Kubernetes cluster: a DaemonSet, its service account, what it may read, its config file and the site's token. The console's install command installs it ([console.md](console.md#the-install-command)):

```sh
helm install wattplane-agent \
  <chart> \
  --namespace wattplane --create-namespace \
  --set inventory.address=<the inventory manager's host:port> \
  --set site.token=<the site's token>
```

It needs Helm 3 and access to the cluster. The servers show up in the console within a minute.

## What it makes

Every object is named after the release (`wattplane-agent` in the install command) unless `fullnameOverride` says otherwise.

| Object | What for |
|---|---|
| `ServiceAccount` | The agents' identity |
| `ClusterRole` and binding | `get` nodes; `get` and `list` pods in any namespace, for the class of the work on each GPU |
| `Role` and binding in the DCGM exporter's namespace | `list` pods, to find the exporter on the agent's node |
| `ConfigMap` | The agent's config file: `inventory`, `cluster` and everything under `config` |
| `Secret` `<release>-token` | The site's token, unless `site.existingSecret` names one of your own |
| `DaemonSet` | One agent on every node with the label of `nodeSelector`. A changed config file or token restarts the agents |

## Values

| Value | Default | What it does |
|---|---|---|
| `inventory.address` | none | `host:port` of the site's inventory manager, as the agents reach it. Required. The connection is not encrypted yet |
| `site.token` | none | The site's token. Required unless `site.existingSecret` is set |
| `site.existingSecret` | none | A Secret in the release's namespace with the token under the key `token`. The chart then makes none |
| `cluster` | `default` | The name WattPlane knows this cluster by. A server is known by this name and its node name, so two clusters of one site need two names |
| `image.repository`, `image.tag`, `image.pullPolicy` | `wattplane`, the chart's `appVersion`, `IfNotPresent` | The image with `/usr/local/bin/wattplane-node-agent` |
| `imagePullSecrets` | none | For a private registry |
| `config` | autonomous limits through NVML, DCGM exporter of the GPU operator, base power 0 W | Every other key of the agent's config file, as [node-agent.md](node-agent.md#the-config-file) describes it. Helm merges what you set into the defaults |
| `redfish.existingSecret` | none | A Secret with the BMC's account under `username` and `password`, for `config.base_power.source: redfish` |
| `nodeSelector` | `nvidia.com/gpu.deploy.dcgm-exporter: "true"` | The nodes that get an agent. The GPU operator puts this label on every node it runs a DCGM exporter on |
| `tolerations` | `nvidia.com/gpu` `NoSchedule` | |
| `securityContext` | root | Setting a power limit needs root |
| `extraEnv` | `NVIDIA_VISIBLE_DEVICES=all`, `NVIDIA_DRIVER_CAPABILITIES=utility` | With the NVIDIA container runtime these give the agent the driver's NVML library |
| `runtimeClassName` | none | Such as `nvidia`, where the NVIDIA runtime is not the node's default |
| `resources`, `podAnnotations`, `extraVolumes`, `extraVolumeMounts`, `extraContainers` | none | Passed into the DaemonSet's pods |

The defaults are for GPU servers run by the NVIDIA GPU operator. They have not met a real GPU yet: the chart is only checked on the kind cluster, whose differences are in `deploy/kind/node-agent-values.yaml` (the image built by `hack/kind-up.sh`, nvml-mock in place of the driver, simulated power and a mock BMC beside each agent). `hack/demo/check-agent-chart.sh` installs the chart there with the console's own command and that file ([by hand](demo.md#1-bring-it-up)), and the `kind` workflow runs it.

## Packaging

```sh
make chart
```

runs `helm lint` and writes `out/chart/node-agent-<version>.tgz`. The version is `version` in `Chart.yaml`, and the image tag the agents run is its `appVersion`; raise both for a release.

## What publishing would take

Nothing is published by this repository yet. To publish:

1. **A registry and a name** for the image and the chart, such as an OCI registry holding `wattplane` (the image) and `wattplane/node-agent` (the chart). Not chosen yet, and the first one will not be public.
2. **The image**: build it with the repository's `Dockerfile`, tag it with the chart's `appVersion` and push it. Set `image.repository` in `values.yaml` to where it went.
3. **The chart**: `make chart`, then `helm registry login <registry>` and `helm push out/chart/node-agent-<version>.tgz oci://<registry>/<path>`.
4. **The console**: set `agent_chart` in its config file to `oci://<registry>/<path>/node-agent`, and `agent_inventory` to the address the customer's agents reach the inventory manager at.
5. **A private registry** needs a pull secret on the customer's cluster: `imagePullSecrets` for the image, and `helm registry login` before `helm install` for the chart. The install command does not set up either.

Still to come before a real site: TLS between the agents and the inventory manager (the token travels unencrypted today), and a way for one console to serve several sites, each with its own token (`site_tokens` has one row today).
