# Development

## Requirements

- Go 1.24 or later (gRPC needs it)
- `make`
- [golangci-lint](https://golangci-lint.run/docs/welcome/install/) v2, for `make lint` and `make fmt`
- [buf](https://buf.build/docs/cli/installation/) with `protoc-gen-go` and `protoc-gen-go-grpc`, for `make proto` and `make proto-lint`, only when changing files under `proto/`
- Postgres 16, for the inventory manager and its tests

No inverter and no GPU are needed: the inverter is `wattplane-sim`, and the GPUs are the fake GPU operator's on a kind cluster.

## Commands

| Command | Does |
|---|---|
| `make build` | Builds every program into `bin/` |
| `make test` | Runs all tests |
| `make lint` | Runs the linters in `.golangci.yml` |
| `make fmt` | Formats code and sorts imports |
| `make proto-lint` | Lints and format-checks the `.proto` files |
| `make proto` | Regenerates `gen/` from the `.proto` files. Commit the result |
| `make inventory-manager` | Builds and starts the inventory manager. Needs `WATTPLANE_DATABASE_URL` |
| `make sim` | Builds and starts the mock inverter |
| `make controller` | Builds and starts the controller. Needs an inventory manager on `localhost:9090` and an inverter, such as `make sim` |
| `make kind-up` | Creates a local kind cluster with the fake GPU operator and installs the site on it: Postgres, the inventory manager, the mock inverter, the site controller and the console. Then starts the node agents and the mixed sample workloads, and prints `make console`: after the two commands a replay starts from the console with nothing else to set up. `make kind-up SEED=0` leaves out the console's two sample sites. Needs docker, kind, kubectl and helm. `make kind-down` deletes the cluster |
| `make kind-bare` | The same cluster and site with no node agents and no workloads: [the demo](demo.md) starts those by hand |
| `make kind-check` | `make kind-bare`, the node agents, and one use case checked end to end |

Run `make test lint` before every commit. Both must pass.

## Tests

- **`internal/mock`** starts the mock inverter on a real TCP port and reads every scenario back over Modbus: 608 scenario values, plus a check that nothing else decodes as a real value.
- **`internal/driver/sunspec`** tests the scanner, read splitting and decoding against in-memory registers, and the site reading against all 8 scenarios over Modbus.
- **`internal/site`** tests multi-inverter aggregation.
- **`internal/decision`** tests the per-GPU allocation, the stale fallbacks and the raise limits.
- **`internal/controller`** runs the control loop on an inventory manager on a real Postgres: readings and decisions stored, stale supply and stale nodes, settings taken up between ticks, and two mock inverters over Modbus.
- **`internal/inventorymanager`** starts the inventory manager on a real Postgres and calls every method over gRPC, the settings included. **`internal/inventorymanager/postgres`** tests the migrations.
- **`internal/kube`** tests the Kubernetes client against a stubbed API server.
- **`internal/gpu/dcgm`** reads recorded DCGM exporter pages (`testdata/dcgm-*.prom`): the fake GPU operator's, and NVIDIA's under both generations of metric names. It also tests the simulated power and the exporter pod lookup.
- **`internal/bmc/redfish`** reads a stubbed BMC: each of the three power resources, the fallback between them, credentials, and readings that must be turned down.
- **`internal/nodeagent`** runs the agent against a recording gRPC server: register, report, retry, registering again, setting limits, the fall to the safe limit, base power from a BMC reading, and settings changed while it runs. One test runs the agent from a stubbed Kubernetes API and exporter to the inventory manager on a real Postgres and reads every GPU back.
- **`hack/kind-up.sh check`** (`make kind-check`) is the test on a real cluster: kind, the fake GPU operator, the mock inverter and every wattplane service. It switches the supply, changes settings and stops the controller, and checks what the GPUs enforce each time. The `kind` workflow (`.github/workflows/kind.yml`) runs it and the `make demo` targets, but only when someone starts it by hand under Actions on GitHub. It no longer runs on pull requests or on pushes to main, so run the script yourself before a change that touches the cluster.

The inventory manager's tests, the controller's tests, and the node agent's test against the inventory manager, need a Postgres database. They are **skipped**, not failed, when `WATTPLANE_TEST_DATABASE_URL` is not set, so set it before trusting a green run:

```sh
docker run -d --name wattplane-test-pg -e POSTGRES_PASSWORD=test -p 5432:5432 postgres:16
export WATTPLANE_TEST_DATABASE_URL='postgres://postgres:test@localhost:5432/postgres?sslmode=disable'
make test
```

Each test works in a schema of its own and drops it at the end, so the tests can share one database and run in parallel.

The Redfish client has one more test that reads DMTF's [Redfish-Mockup-Server](https://github.com/DMTF/Redfish-Mockup-Server), the BMC of the kind cluster. It is skipped unless `WATTPLANE_TEST_REDFISH_URL` names one:

```sh
docker run --rm -p 8000:8000 dmtf/redfish-mockup-server:1.3.0
WATTPLANE_TEST_REDFISH_URL=http://127.0.0.1:8000 go test ./internal/bmc/...
```

The mock data in `testdata/` is the source of truth for expected values. Don't hard-code a register address or an expected number that the data file already holds.

## Conventions

We follow the [Uber Go Style Guide](https://github.com/uber-go/guide/blob/master/style.md). The points that come up most in this code:

- **Exit once, in `main`.** Each program's `main` calls `run() error` and is the only place that calls `os.Exit`. Nothing else exits or calls `log.Fatal`.
- **No panics** outside start-up checks of data built into the binary (the embedded SunSpec definitions).
- **Handle every error once.** Return it with context (`fmt.Errorf("read model %d: %w", id, err)`) or log it, not both. Use `errors.New` for fixed messages. Don't start messages with "failed to".
- **No mutable globals.** Unexported package-level names start with `_` (`_defs`, `_endID`). Error values are the exception: `ErrNoSunSpec`.
- **Check interface compliance at compile time:** `var _ site.Reader = (*SiteReader)(nil)`.
- **Don't leak goroutines.** Every goroutine stops on a context and is waited for.
- **Enums start at 1,** so the zero value means "not set" (`site.BatteryState`).
- **Use `time.Time` and `time.Duration`** for times, never bare integers.
- **Imports in two groups:** standard library, then everything else. `make fmt` does this.
- **Table-driven tests** where cases share a shape.

Project rules on top of the guide:

- **Milliwatts and millijoules inside the code,** matching NVML. Convert to watts only for display.
- **Read-only towards the energy side.** Nothing writes to an inverter or battery.
- **Keep it generic.** No customer or site names in code, comments, commit messages, test data or docs.
- **Few dependencies.** Add one only when the standard library can't reasonably do the job.
- **Generated code is committed.** `gen/` is written by `make proto`. Never edit it by hand.
- **Small commits,** one logical change each.

## Adding an inverter layout

Inverter families lay out SunSpec differently. The mapping from SunSpec points to a site reading is a table, `sunspec.Layout`, in `internal/driver/sunspec/site_driver.go`. To support another family, add a function that returns a new `Layout` and pass it to `NewSiteReaderWithLayout`. No decoding code changes.

A device that doesn't speak SunSpec gets its own package under `internal/driver/` that implements `site.Reader`.
