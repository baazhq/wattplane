# Contributing

This page says how to build WattPlane, test it and send a change.

By sending a change you agree that it is licensed like the files it touches: Apache-2.0 in `proto/`, `gen/` and `examples/`, AGPL-3.0-only everywhere else. [LICENSING.md](LICENSING.md) says which licence covers which folder.

## What you need

- Go 1.24 or later
- `make`
- [golangci-lint](https://golangci-lint.run/docs/welcome/install/) v2, for `make lint` and `make fmt`
- Postgres 16, for the inventory manager and its tests
- [buf](https://buf.build/docs/cli/installation/) with `protoc-gen-go` and `protoc-gen-go-grpc`, at the versions the `Makefile` names, only when you change a file under `proto/`
- Docker, [kind](https://kind.sigs.k8s.io), kubectl and helm, for the local cluster and the checks that run on it

No GPU and no inverter are needed. The site's power is the simulator, `wattplane-sim`, and the GPUs are simulated ones on a local kind cluster ([docs/quick-start.md](docs/quick-start.md)).

## Commands

| Command | What it does |
|---|---|
| `make build` | Builds every program into `bin/` |
| `make test` | Runs all the tests |
| `make lint` | Runs the linters of `.golangci.yml`, `hack/check-headers.sh` and `make docs-check` |
| `make docs-check` | Checks the README, the files beside it and every page of `docs/` |
| `make fmt` | Formats the code and sorts the imports |
| `make proto-lint` | Lints and format-checks the `.proto` files |
| `make proto` | Writes `gen/` again from the `.proto` files. Commit the result |
| `make inventory-manager` | Builds and starts the inventory manager. Needs `WATTPLANE_DATABASE_URL` |
| `make sim` | Builds and starts the simulator |
| `make controller` | Builds and starts the site controller. Needs an inventory manager on `localhost:9090` and `make sim` |
| `make kind-up` | Creates the local cluster with simulated GPUs, installs WattPlane on it and starts the node agents and the sample workloads. `FLEET=l40s`, `SERVERS=n` and `SEED=0` are in [docs/quick-start.md](docs/quick-start.md) |
| `make kind-bare` | The same cluster with no node agents and no workloads |
| `make console` | Forwards a local port to the console of the local cluster and prints the sign-in |
| `make kind-down` | Deletes the local cluster |
| `make chart` | Checks both Helm charts and packages them into `out/chart/` |
| `make publish` | Builds and pushes the image and both charts. See [Building and publishing](#building-and-publishing) |

Run `make test lint` before every commit. Both must pass.

## Tests

`make test` runs the Go tests. They start real parts where they can: the simulator on a TCP port, read back over Modbus, and the inventory manager on a real Postgres, called over gRPC.

The tests of the inventory manager, of the site controller, and one of the node agent need a Postgres database. They are **skipped**, not failed, when `WATTPLANE_TEST_DATABASE_URL` is not set, so set it before you trust a green run:

```sh
docker run -d --name wattplane-test-pg -e POSTGRES_HOST_AUTH_METHOD=trust -p 127.0.0.1:5432:5432 postgres:16
export WATTPLANE_TEST_DATABASE_URL='postgres://postgres@localhost:5432/postgres?sslmode=disable'
make test
```

Each test works in a schema of its own and drops it at the end, so the tests share one database and run in parallel.

The Redfish client has one more test, which reads DMTF's [Redfish-Mockup-Server](https://github.com/DMTF/Redfish-Mockup-Server), the BMC of the local cluster. It is skipped unless `WATTPLANE_TEST_REDFISH_URL` names one:

```sh
docker run --rm -p 8000:8000 dmtf/redfish-mockup-server:1.3.0
WATTPLANE_TEST_REDFISH_URL=http://127.0.0.1:8000 go test ./internal/bmc/...
```

The data in `testdata/` is the source of truth for expected values. Do not write a register address or an expected number into a test that the data file already holds.

## Checks

Every `make` target that checks something. The first five need no cluster. The others run on the local kind cluster, over HTTP and `kubectl`, the way a person would. Each script under `hack/demo/` names at its top the fleet it was written for: one written for `l40s` brings that fleet up when no cluster is up, and with another fleet up it changes nothing and says so.

| Target | What it proves | About | Fleet |
|---|---|---|---|
| `make test` | The Go tests pass | 2 min | None |
| `make lint` | The linters, the licence line of every source file, and `make docs-check` | 2 min | None |
| `make docs-check` | Every link and heading of the pages is there, every picture is in `docs/img/`, each page is within its budget of words and in the index, and no page holds a word the docs do not use | Seconds | None |
| `make proto-lint` | The `.proto` files pass `buf lint` and are formatted | Seconds | None |
| `make chart` | Both charts pass `helm lint` and package | Seconds | None |
| `make kind-check` | Base power comes from the BMC, limits follow the site's power and the settings, and fall to the safe limit when the controller stops | 6 min | `l40s` |
| `make console-words` | No page of the console says a retired word or keeps a retired colour, and each page keeps to its number of words | 2 min | `l40s` |
| `make console-sites` | Sites and New site with the five site types, the garage's busiest day ending "Limit held" with every overshoot under 10 seconds, the same day with a fixed cap, Compare, the sunny day ending "No downtime", a rack, a room and a venue, deleting a site | 55 min | The one that is up |
| `make console-replay` | On the solar sample site: stopped replays, the recorded day at each speed and a three-day run, each result against `wattplane-ctl report` and the simulator's own sum | 1 hour | The one that is up |
| `make console-upload` | A file of your own readings is checked, saved and replayed, and a file breaking each rule is refused with that rule's line | 15 min | `l40s` |
| `make console-regions` | The regions and their days, the warning of too little sun, and a three-day run on each clock | 55 min | `l40s` |
| `make console-modes` | On GPUs that report real power: Recommend only changes no limit, "Set limits" sets them, a restarted agent leaves them, and "Back to default limits" and `helm uninstall` put them back | 5 min | `l40s` |
| `make demo-restore` | The agent chart starts by setting nothing, and limits go back to their defaults in the three ways [docs/install.md](docs/install.md#recommend-only-set-limits-and-putting-limits-back) names and in no other | 6 min | `l40s` |
| `make demo-install` | The server chart installs in a namespace of its own with only the account set, the console's install command works as shown, and an upgrade and an uninstall work | 6 min | `l40s` |
| `make demo-live` | A real rack and a real Solar + battery site, the second read through evcc: Live, a simulated site and a replay beside the real one, "Set limits", an evcc address that does not answer, the night rule and a stopped inverter | 8 min | The one that is up |
| `make console-realsites` | Two real sites side by side in the console: each page shows its own site, "Set limits" on one, an external cap on one, deleting one, and a whole replay beside a live site | 10 min | The one that is up, two servers or more |
| `make demo-sites` | Three real sites at once beside the simulated side, each with a GPU server of its own: a stopped evcc, an external cap, deleting a site and a replay, each changing no other site's limits | 8 min | The one that is up, four servers: h100, or l40s with `SERVERS=4` |
| `make demo` | One recorded day replayed three times, following the site, at the best fixed cap and at full power, with a report in `out/demo/report.html` | 30 min | `l40s` |
| `make demo-days` | Three days in a row with weaker sun, with the rule for the day and without it | 1 hour | `l40s` |
| `make demo-usage` | Idle GPUs give up their power: three days with `controller.idle_release` off and on | 1 hour | `l40s` |
| `make demo-budget` | An external cap is met within 15 seconds, held, and lifted | 15 min | `l40s` |
| `make demo-grid` | A site on a grid connection: no reading over the limit, an external cap under it, the safe limit with no limit stored. Then `make demo` | 15 min and `make demo` | `l40s` |
| `make demo-grid-days` | A recorded day of charger load: GPUs lowered within 15 seconds as the chargers rise, flexible work first | 15 min | `l40s` |
| `make real-check` | The first-run check on real GPUs ([docs/install.md](docs/install.md#the-first-run-check)). It changes the power limit of every GPU for a few minutes | 5 min | Real GPUs only |

Only `make test`, `make lint` and `make docs-check` run by themselves, on every pull request ([How a change is sent](#how-a-change-is-sent)). The checks on kind are started by hand, with `make` or under Actions as the workflow `kind`.

## The local cluster by hand

`make kind-bare` stops before the node agents and the workloads. To start and stop them yourself:

```sh
KC="kubectl --context kind-wattplane"

# The node agents, one on each GPU server, with a simulated BMC beside it.
$KC apply -f deploy/kind/wattplane.yaml -l wattplane.baaz.dev/component=node-agent
$KC -n wattplane rollout status daemonset/wattplane-node-agent
$KC delete -f deploy/kind/wattplane.yaml -l wattplane.baaz.dev/component=node-agent

hack/kind-up.sh agents             # or let the script start the same agents

# The workloads. A GPU with no pod draws its idle power whatever its limit is.
hack/demo/usage.sh mixed           # the mixed set of make kind-up
$KC -n demo get pods -o wide
$KC -n demo delete pod --all       # stop them

# A pod's simulated use is an annotation, and a running pod takes a change of it.
$KC -n demo annotate pod <pod> --overwrite run.ai/simulated-gpu-utilization=0

# The programs' own tools.
$KC -n wattplane exec deploy/wattplane-inventory-manager -- wattplane-ctl settings
$KC -n wattplane exec deploy/wattplane-inventory-manager -- wattplane-ctl gpus
```

To put the agents on through the console's install command, as on a real cluster, run the command "Add your GPU servers" shows from the repository's root, with `--kube-context kind-wattplane -f deploy/kind/node-agent-values.yaml` added. Do not run both sets of agents at once.

## Adding an input

1. Add the key to the program's `config` struct in `cmd/<program>/config.go`, with its default in `defaults()` and its check in `loadConfig`.
2. If it is a secret, give it an environment variable or a `..._file` key, so that it can come from a Secret.
3. If a person should be able to change it while everything runs, also add it to the settings in `internal/inventorymanager/settings.go`.
4. Add it to [docs/configuration.md](docs/configuration.md), to the chart's values and to the ConfigMap in `deploy/kind/wattplane.yaml`.

## Real inverters

A real inverter connects through evcc, a separate program that WattPlane only reads ([docs/evcc.md](docs/evcc.md)). The SunSpec reader of `internal/driver/sunspec` reads the simulator.

## The console

[docs/dev/console-design.md](docs/dev/console-design.md) is for a change to the console: the paths, the rules for words and numbers, the look with its sizes and colours, and the console's own checks.

## Conventions

We follow the [Uber Go Style Guide](https://github.com/uber-go/guide/blob/master/style.md). The points that come up most in this code:

- **Exit once, in `main`.** Each program's `main` calls `run() error` and is the only place that calls `os.Exit`. Nothing else exits or calls `log.Fatal`.
- **No panics** outside start-up checks of data built into the binary.
- **Handle every error once.** Return it with context (`fmt.Errorf("read model %d: %w", id, err)`) or log it, not both. Use `errors.New` for fixed messages. Do not start messages with "failed to".
- **No mutable globals.** Unexported package-level names start with `_` (`_defs`, `_endID`). Error values are the exception: `ErrNoSunSpec`.
- **Check interface compliance at compile time:** `var _ site.Reader = (*SiteReader)(nil)`.
- **Do not leak goroutines.** Every goroutine stops on a context and is waited for.
- **Enums start at 1,** so the zero value means "not set".
- **Use `time.Time` and `time.Duration`** for times, never bare integers.
- **Imports in two groups:** standard library, then everything else. `make fmt` does this.
- **Table-driven tests** where cases share a shape.

Project rules on top of the guide:

- **Milliwatts and millijoules inside the code,** as NVML has them. Convert to watts only for people.
- **Read-only towards the energy side.** Nothing writes to an inverter, a battery, a meter or evcc.
- **Keep it generic.** No customer or site names in code, comments, commit messages, test data or docs.
- **Few dependencies.** Add one only when the standard library cannot reasonably do the job, and add it to [THIRD_PARTY.md](THIRD_PARTY.md).
- **Generated code is committed.** `gen/` is written by `make proto`. Never edit it by hand.
- **Every source file opens with its licence line.** `hack/check-headers.sh -fix` writes it. A file under `proto/`, `gen/` or `examples/` imports no package of WattPlane outside `gen/`.
- **Small commits,** one logical change each.

## Building and publishing

```sh
make chart
```

checks both charts with `helm lint` and writes `out/chart/wattplane-server-<version>.tgz` and `out/chart/wattplane-node-agent-<version>.tgz`. Both charts carry the same `appVersion`, which is the image's tag.

```sh
make publish
```

builds the image, tags it with the charts' `appVersion`, and pushes all three to Docker Hub, the account `baazhq`. It is run by hand, from a machine that is signed in to Docker Hub: no workflow publishes.

`PLATFORMS` names the processors the one image tag holds. Its default is `linux/amd64,linux/arm64`, whatever machine runs the command, so an image published from an Arm laptop starts on x86-64 GPU servers. Every program is cross-compiled for each of the two, the node agent with the C compiler of the processor it is built for, so the build runs no emulator. It needs Docker's `buildx` plugin, and a Docker that can hold one image for two processors: the containerd image store, which Docker Desktop uses, or a builder made with `docker buildx create --driver docker-container --use`. Without either, `make publish` says so and stops before it builds or pushes anything. `make publish PLATFORMS=linux/amd64` builds for one processor only.

| What | Where it goes | How it is named in a command |
|---|---|---|
| The image | The repository `baazhq/wattplane` | `baazhq/wattplane:<appVersion>` |
| The server chart | The repository `baazhq/wattplane-server` | `oci://registry-1.docker.io/baazhq/wattplane-server` |
| The agent chart | The repository `baazhq/wattplane-node-agent` | `oci://registry-1.docker.io/baazhq/wattplane-node-agent` |

Docker Hub has no folders under an account, so a chart lands in the repository of its own name. That is why no chart is named `wattplane`: a chart of the same version would take over the image's tag.

Sign in first with `docker login` and `helm registry login registry-1.docker.io`. `PUBLISH_DRY_RUN=1 make publish` builds and packages everything, the image for every processor of `PLATFORMS`, and prints each push in place of running it. `REGISTRY` names another place: an account on Docker Hub, or a registry with its host and a path, such as `make publish REGISTRY=registry.example/team`, without `oci://`. The packaged charts carry it as their `registry` value, so the image they pull and the install command the console shows name it with nothing else set.

The image carries its licence, `org.opencontainers.image.licenses=AGPL-3.0-only`, and `org.opencontainers.image.source`, the address of its source. A changed version names its own: `SOURCE=<address> make publish`.

Without a registry, install from the repository: build the image with the `Dockerfile`, bring it to your nodes under a name of your own, and run

```sh
helm install wattplane deploy/charts/wattplane-server \
  --namespace wattplane --create-namespace \
  --set image.repository=<your image> --set image.tag=<its tag> \
  --set console.agentChart=./deploy/charts/wattplane-node-agent \
  --set console.email=you@example.com --set console.password='<a password>'
```

The console's install command then names the chart in the repository, and needs the same two `image` values added to it.

## How a change is sent

1. Open a pull request against `main`.
2. `make test` and `make lint` pass on your machine, with `WATTPLANE_TEST_DATABASE_URL` set.
3. The workflow `ci` runs `make test`, `make lint` and `make docs-check` on the pull request by itself, with a Postgres of its own, and fails if a test that needs Postgres was skipped.
4. A change that touches the cluster, the charts or the console's pages says which check of [Checks](#checks) was run on kind, since none of them runs by itself.
5. A change to the pages of `docs/` keeps each page within its budget and in the index: `make docs-check` says when it does not.

To report a security problem, do not open an issue: see [SECURITY.md](SECURITY.md).
