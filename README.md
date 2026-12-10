# wattplane

wattplane makes the GPUs on a node follow the power an off-grid energy site can supply.
It reads a hybrid inverter over Modbus TCP using SunSpec, and works out how many watts the node may draw.
It then sets GPU power limits through NVML so the node stays within that budget.
It only reads the energy side. Its only writes are GPU power limits.

**Status: phase 1, in progress.** Working now: the SunSpec scanner, decoder and site driver, multi-inverter supply aggregation, the mock inverter (`wattplane-sim`), a query client (`wattplane-query`), the cluster inventory contract/mock (`internal/inventory`), and the per-GPU decision loop (`internal/decision`, `wattplane-controller`). Still to come: the real Node Agent and Postgres Inventory (see [docs/gpu_follows_supply.md](docs/gpu_follows_supply.md)).

## Site assumption: off-grid

Solar and a battery feed a hybrid inverter, and the inverter feeds the node. There is no grid, and the node is the only load, so the node draws `pv_w + battery_w`. Battery power is positive when discharging and negative when charging.

The register map follows the SunSpec layout as used by Fronius GEN24-style hybrid inverters: models 1, 103, 120, 124 and 160, int+SF encoding. Model 160 inputs 1-2 are the PV strings, input 3 is battery charge and input 4 is battery discharge.

## Try it

Needs Go 1.22 or later. No inverter and no GPU are needed.

```bash
make build
```

Start the mock inverter. It serves one scenario from `testdata/wattplane-sunspec-mock.yaml`:

```bash
bin/wattplane-sim -scenario night_discharge -addr :5020
```

In another terminal, read it the way the agent will, over Modbus:

```bash
bin/wattplane-query -addr localhost:5020
```

```bash
bin/wattplane-query -model 124,160 -point ChaState,MinRsvPct,ChaSt,DCW
```

```bash
bin/wattplane-query -point ChaState,DCW -json -watch 2s
```

```bash
bin/wattplane-query -site -watch 2s
```

Switch scenarios while it runs:

```bash
curl -X POST localhost:8020/scenario/midday_surplus
```

```bash
curl localhost:8020/scenarios
```

Or let the mock step through every scenario on its own: `bin/wattplane-sim -cycle 10s`.

Run the site controller against the mock inverter and mock 2-node cluster, then inspect live per-GPU decisions:

```bash
bin/wattplane-controller -addrs localhost:5020 -cluster testdata/wattplane-cluster-mock.yaml
curl -s localhost:8080/status
```

See [docs/mock-and-query.md](docs/mock-and-query.md) for flags, the HTTP routes and how decoding works, and [docs/gpu_follows_supply.md](docs/gpu_follows_supply.md) for Use Case 1.1 (multi-inverter supply, mock cluster, and decision loop).

## Layout

```
cmd/wattplane-sim/            mock inverter
cmd/wattplane-query/          read-only SunSpec client (raw points & -site summary)
cmd/wattplane-controller/     site controller (multi-inverter supply reader & decision loop)
internal/site/                canonical Reading struct, Reader interface, and MultiReader
internal/driver/sunspec/      SunSpec driver (models, scanner, decoder, site_driver.go)
internal/inventory/           cluster inventory contract and YAML/in-memory mock store
internal/decision/            per-GPU power decision math (mW) with hysteresis
internal/controller/          controller loop and /healthz, /status HTTP server
internal/mock/                loads the data file, serves registers
testdata/                     mock inverter & cluster data
docs/                         documentation and implementation plans
```

## Docs

- [Mock inverter and query client](docs/mock-and-query.md) — flags, HTTP control routes, and SunSpec decoding details.
- [Use Case 1.1: GPU power follows the supply](docs/gpu_follows_supply.md) — multi-inverter supply reader, cluster inventory contract, and per-GPU decision loop plan.

## License

Apache-2.0. The SunSpec model definitions in `internal/driver/sunspec/models/` come from [sunspec/models](https://github.com/sunspec/models), also Apache-2.0.
