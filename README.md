# wattplane

wattplane makes the GPUs on a node follow the power an off-grid energy site can supply.
It reads a hybrid inverter over Modbus TCP using SunSpec, and works out how many watts the node may draw.
It then sets GPU power limits through NVML so the node stays within that budget.
It only reads the energy side. Its only writes are GPU power limits.

**Status: phase 1, in progress.** Working now: the SunSpec scanner, decoder and site driver, the mock inverter (`wattplane-sim`) and a query client (`wattplane-query`). Still to come: the budget logic, the GPU backends and the agent.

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

See [docs/mock-and-query.md](docs/mock-and-query.md) for flags, the HTTP routes and how decoding works.

## Layout

```
cmd/wattplane-sim/            mock inverter
cmd/wattplane-query/          read-only SunSpec client (raw points & -site summary)
internal/site/reading.go      canonical Reading struct and Reader interface
internal/driver/sunspec/      SunSpec driver (models, scanner, decoder, site_driver.go)
internal/mock/                loads the data file, serves registers
testdata/                     mock data: register layout, 8 scenarios, expected values
docs/
```

## License

Apache-2.0. The SunSpec model definitions in `internal/driver/sunspec/models/` come from [sunspec/models](https://github.com/sunspec/models), also Apache-2.0.
