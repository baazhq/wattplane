# Installing on a real cluster

Two Helm charts put WattPlane on a Kubernetes cluster with real GPUs:

| Chart | What it installs | Where |
|---|---|---|
| `wattplane-server` (`deploy/charts/wattplane-server`), installed as the release `wattplane` | Postgres, the inventory manager, the site controller, the simulator and the web console | Once, on any nodes |
| `wattplane-node-agent` (`deploy/charts/wattplane-node-agent`) | The node agent | On every GPU server, with the command the console shows ([node-agent-chart.md](node-agent-chart.md)) |

The image and both charts are on Docker Hub, under the account `baazhq`: the image `baazhq/wattplane` and the charts `oci://registry-1.docker.io/baazhq/wattplane-server` and `oci://registry-1.docker.io/baazhq/wattplane-node-agent`. To build them yourself, see [below](#building-and-publishing).

**No TLS yet.** The agents and the inventory manager talk without TLS, and the site's token travels in the clear. Keep both on the same cluster network.

For a local cluster with fake GPUs, see [demo.md](demo.md).

## What you need

- A Kubernetes cluster whose GPU servers are run by the NVIDIA GPU operator, with its DCGM exporter.
- Helm 3 and `kubectl` with access to the cluster.
- A default storage class, for the database's volume of 10 GiB, or a Postgres of your own.

## 1. Install WattPlane

```sh
helm install wattplane oci://registry-1.docker.io/baazhq/wattplane-server \
  --namespace wattplane --create-namespace \
  --set console.email=you@example.com \
  --set console.password='<a password>'
```

The account is all the chart must be told. Helm hashes the password, and only the hash reaches the cluster. The chart makes every other secret itself, once: the database's password, the key that signs the console's cookies, the key the site's token is made with, and the token of a [power budget from outside](outside-budget.md).

When the pods are ready, open the console:

```sh
kubectl -n wattplane port-forward service/wattplane-console 8090:8090
```

and sign in at `http://localhost:8090`. The installation starts with no site and no GPU server.

A site can replay recorded days, or follow the place's power as it is now: [live.md](live.md) has the steps of a real site, and [evcc.md](evcc.md) connects the inverter and the battery of a real Solar + battery site.

## 2. Add your GPU servers

Make a site in the console, then open "Add servers". The page shows a command with the site's token:

```sh
helm install wattplane-agent \
  oci://registry-1.docker.io/baazhq/wattplane-node-agent \
  --namespace wattplane --create-namespace \
  --set inventory.address=wattplane-inventory-manager.wattplane:9090 \
  --set site.token=<the site's token>
```

Run it as it is shown. The servers appear in the console within a minute.

**The agents start in recommend mode.** They read your GPUs and set no limit on any of them. `helm uninstall wattplane-agent` puts every GPU back to its default limit. [node-agent-chart.md](node-agent-chart.md) has the chart's values, and [node-agent.md](node-agent.md#putting-limits-back) what to do when something goes wrong.

## 3. Run the first-run check

```sh
make real-check
```

runs `hack/real-check.sh` against the cluster of your current `kubectl` context. **It changes the power limit of every GPU for a few minutes**: down to the lowest limit each accepts, then to its safe limit, then back to its default. Run it before anything that matters uses the GPUs.

| Step | Passes when |
|---|---|
| 1. Read | Every GPU reports its model, a limit range that came from the driver, the limit it enforces and its power draw, and the pod on it where there is one |
| 2. Recommend | With the simulator's supply taken away (the scenario `at_reserve`), a recommendation is stored for every GPU, and no GPU's enforced limit changes for 30 seconds |
| 3. Set | With `agent.limit_mode=autonomous`, every GPU enforces the wanted limit within two report intervals. It prints the slowest |
| 4. Fail safe | Still setting limits, with the supply back and then the site controller stopped: every GPU is at its safe limit within `inventory.limits_valid_for` plus one report interval, counted from the controller's last supply reading. It prints the time |
| 5. Restore | With `agent.limit_mode=restore`, every GPU is back at its default limit |

A failed step does not stop the ones after it. Steps 3 and 4 allow one second over their limit, for a set limit to be read back and reported. The check ends with the site controller running, the supply back and `agent.limit_mode=recommend`, whether it passed or failed.

It writes `out/real-check/report.txt`, on a pass and on a fail: the date, the cluster, each GPU's model and driver version, and the five results.

It refuses to start when any server reports simulated power, when a server does not report, or while a replay runs. `WATTPLANE_NAMESPACE` and `WATTPLANE_RELEASE` name the `wattplane-server` chart's namespace and release when they are not `wattplane`, and `KUBE_CONTEXT` another context.

The check reads the GPUs with `wattplane-ctl gpus` and waits with `wattplane-ctl await`, run beside the inventory manager.

## What the chart makes

Every object is named after the release, `wattplane` in the command above.

| Object | What for |
|---|---|
| `StatefulSet` and `Service` `<release>-postgres` | The bundled Postgres, with one volume. Not made with `postgres.enabled=false` |
| `Deployment`, `Service`, `ConfigMap` `<release>-inventory-manager` | The inventory manager. The agents reach it at this Service, port 9090 |
| `Deployment`, `Service`, `ConfigMap` `<release>-sim` | The simulator: the power supply of every replay of a recorded day, on real GPUs too |
| `Deployment`, `Service`, `ConfigMap` `<release>-controller` | The site controller. It reads the simulator unless `controller.inverters.addresses` says otherwise |
| `Deployment`, `Service`, `ConfigMap` `<release>-console` | The web console |
| `Deployment`, `Service`, `ConfigMap`, `PersistentVolumeClaim` `<release>-evcc` | evcc, a separate program, from its own published image. Only with `evcc.enabled=true` ([evcc.md](evcc.md)) |
| `Secret` `<release>-database` | The database's password and URL |
| `Secret` `<release>-console` | The account's email and password hash, the session key and the token key |
| `Secret` `<release>-budget-token` | The token of a power budget from outside |

Each program reads one config file from its ConfigMap, as [configuration.md](configuration.md) describes it. No ConfigMap holds an account, a key or a token.

The console's config file has `seed_demo_sites: false`, and `agent_chart` and `agent_inventory` set for this cluster, so its install command is right as shown. `simulate_power` is not a value of this chart: whether GPU power is simulated is the agents' business.

## Values

| Value | Default | What it does |
|---|---|---|
| `console.email` | none | The email of the console's one account. Required at the first install |
| `console.password` | none | Its password. Helm hashes it. Required at the first install, unless `console.passwordHash` is set |
| `console.passwordHash` | none | A bcrypt hash in place of the password: what `wattplane-console -hash-password` prints |
| `console.sessionKey`, `console.tokenKey` | made once | The key that signs the cookies, and the key the site's token is made with. The token key must never change: the agents run with the token it made |
| `console.existingSecret` | none | A Secret of your own with the keys `email`, `password-hash`, `session-key` and `token-key`. The chart then makes none |
| `console.agentChart` | `oci://registry-1.docker.io/baazhq/wattplane-node-agent` | The agents' chart in the install command |
| `console.agentInventory` | the inventory manager's Service | `host:port` of the inventory manager as the agents reach it. Set it for agents on another cluster |
| `console.docsUrl` | `https://docs.wattplane.example/` | Where the "Docs" links lead |
| `console.sourceUrl` | `https://github.com/baazhq/wattplane` | Where the "Source code" links lead. A changed version points at its own source, as the licence asks |
| `console.service.type`, `.port`, `.annotations` | `ClusterIP`, 8090 | The console's Service. It serves plain HTTP: put TLS in front of it before it leaves the cluster |
| `postgres.enabled` | `true` | The bundled Postgres. `false`: set `database.url` or `database.existingSecret` |
| `postgres.image` | `postgres:16` | |
| `postgres.password` | made once | |
| `postgres.persistence.enabled`, `.size`, `.storageClass` | `true`, `10Gi`, the cluster's default | The database's volume. Without it the database is lost with its pod |
| `database.url` | none | A Postgres that exists: `postgres://user:password@host:5432/database?sslmode=...` |
| `database.existingSecret` | none | A Secret of your own with that URL under the key `url` |
| `budget.token`, `budget.existingSecret` | made once | The token of a power budget from outside, or a Secret of your own with it under the key `token` |
| `inventoryManager.config` | 2 s reports, 5 s stale, limits valid 15 s | Keys of the inventory manager's config file |
| `inventoryManager.service.type`, `.port`, `.annotations` | `ClusterIP`, 9090 | The Service the agents reach. For agents on another cluster pick a type that reaches them, and remember that nothing is encrypted |
| `simulator.config` | the scenario `midday_surplus`, a replay at 144 times | Keys of the simulator's config file |
| `controller.inverters.addresses` | the chart's simulator | `host:port` of each inverter or meter the site controller reads |
| `controller.inverters.unit`, `.timeout` | 1, 3 s | |
| `controller.config` | the site's clock `UTC`, a tick every 2 s | Every other key of the site controller's config file. `evcc.timeout` is set here, as `controller.config.evcc.timeout`: how long one read of evcc may take, `3s` |
| `evcc.url` | none | Where an evcc that already runs answers, such as `http://192.168.1.20:7070`, for [a real Solar + battery site](evcc.md). It becomes the site controller's `evcc.url` |
| `evcc.enabled` | `false` | `true`: the chart runs evcc itself, from the image `evcc/evcc:0.321.1`, with a volume claim of 1 GiB for `/root/.evcc` and a Service on port 7070. The site controller then reads that Service. Together with `evcc.url` it fails the install |
| `evcc.link` | none | The address a person's browser opens for evcc's own pages. It becomes the console's `evcc_link`, and the button "Open evcc" |
| `evcc.interval` | `10s` | Used only with `evcc.enabled`: the chart gives evcc an `evcc.yaml` whose top-level `interval:` is this, and nothing else |
| `registry` | `baazhq` | Where the image and the charts are: an account on Docker Hub, or a registry with its host and a path, such as `registry.example/team`. `make chart` and `make publish` write `REGISTRY` into the packaged charts |
| `image.repository`, `image.tag`, `image.pullPolicy` | `baazhq/wattplane`, the chart's `appVersion`, `IfNotPresent` | The one image every program runs |
| `imagePullSecrets` | none | Names of Secrets with the credentials of a private repository, as `[{name: ...}]`. Every pod pulls with them |
| `nodeSelector`, `tolerations`, `podAnnotations` | none | For every pod of the chart |
| `*.resources` | none | Per program: `postgres`, `inventoryManager`, `simulator`, `controller`, `console` |

## Upgrading and removing

```sh
helm upgrade wattplane oci://registry-1.docker.io/baazhq/wattplane-server --namespace wattplane
```

An upgrade keeps what the chart made at the first install: the password, the keys, the tokens. Values you set again replace them.

```sh
helm uninstall wattplane-agent --namespace wattplane
helm uninstall wattplane --namespace wattplane
```

Remove the agents first: that is what puts every GPU back to its default limit. `helm uninstall wattplane` leaves three things on the cluster, so that the next install of the same release in the same namespace finds its data and its agents' token again:

- the database's volume, `data-wattplane-postgres-0`;
- the Secret `wattplane-database`, whose password opens that database;
- the Secret `wattplane-console`, with the token key.

Delete them by hand to start over.

## Building and publishing

```sh
make chart
```

checks both charts with `helm lint` and writes `out/chart/wattplane-server-<version>.tgz` and `out/chart/wattplane-node-agent-<version>.tgz`. Both charts carry the same `appVersion`, which is the image's tag.

```sh
make publish
```

builds the image, tags it with the charts' `appVersion`, and pushes all three to Docker Hub, the account `baazhq`. It is run by hand, from a machine that is signed in to Docker Hub: no workflow publishes.

| What | Where it goes | How it is named in a command |
|---|---|---|
| The image | the repository `baazhq/wattplane` | `baazhq/wattplane:<appVersion>` |
| The server chart | the repository `baazhq/wattplane-server` | `oci://registry-1.docker.io/baazhq/wattplane-server` |
| The agent chart | the repository `baazhq/wattplane-node-agent` | `oci://registry-1.docker.io/baazhq/wattplane-node-agent` |

Docker Hub has no folders under an account, so a chart lands in the repository of its own name. That is why no chart is named `wattplane`: a chart of the same version would take over the image's tag.

Sign in first with `docker login` and `helm registry login registry-1.docker.io`. `PUBLISH_DRY_RUN=1 make publish` builds and packages everything and prints each push in place of running it. `REGISTRY` names another place: an account on Docker Hub, or a registry with its host and a path, such as `make publish REGISTRY=registry.example/team`, without `oci://`. The packaged charts carry it as their `registry` value, so the image they pull and the install command the console shows name it with nothing else set.

To install from a private repository, make a Secret with its credentials in each namespace, name it in `imagePullSecrets` of both charts, and run `helm registry login` before `helm install`:

```sh
kubectl -n wattplane create secret docker-registry wattplane-pull \
  --docker-username=<user> --docker-password=<access token>
helm install wattplane oci://registry-1.docker.io/baazhq/wattplane-server \
  --namespace wattplane \
  --set 'imagePullSecrets[0].name=wattplane-pull' \
  --set console.email=you@example.com --set console.password='<a password>'
```

The console's command for the agents does not carry `imagePullSecrets`: add the same `--set` to it.

The image carries the labels `org.opencontainers.image.licenses=AGPL-3.0-only` and `org.opencontainers.image.source`, the address of its source. A changed version names its own: `SOURCE=<address> make publish`.

Without a registry, install from the repository: build the image with the `Dockerfile`, bring it to your nodes under a name of your own, and run

```sh
helm install wattplane deploy/charts/wattplane-server \
  --namespace wattplane --create-namespace \
  --set image.repository=<your image> --set image.tag=<its tag> \
  --set console.agentChart=./deploy/charts/wattplane-node-agent \
  --set console.email=you@example.com --set console.password='<a password>'
```

The console's install command then names the chart in the repository, and needs the same two `image` values added to it.

## Checked on kind

`make demo-install` (`hack/demo/check-install.sh`) installs the chart on the kind cluster, in a namespace of its own, with nothing set but the account and the image built there. It checks that every program becomes ready on a bundled Postgres with a volume, that no ConfigMap holds a value of a Secret, that the console signs in and starts with no site, that its install command run as shown brings both servers in recommend mode with no limit changed, that the site controller reads the simulator, that an upgrade keeps every secret, and what an uninstall leaves. It has not met a real cluster yet.

`make real-check` refuses to run there, as it should. Its five steps were run on the kind cluster once, with agents given the test-only key `test_report_real_power` ([node-agent.md](node-agent.md#the-config-file)), and passed against nvml-mock. A run with that key says so: its first line, on the terminal and in `out/real-check/report.txt`, is "TEST SWITCH: these GPUs are simulated and report their power as real. This is not a run on real GPUs."
