# wattplane

wattplane sets every GPU's power limit to match what an energy site can supply, as the supply changes.
It reads the site's inverters over Modbus TCP (SunSpec) and reads every GPU from the DCGM exporter on its node.
It then keeps the GPUs' total draw inside the supply.
It only reads the energy side. Its only writes are GPU power limits.

**Status.** Working today, with no inverter and no GPU needed:

- a mock inverter (`wattplane-sim`) with 8 site scenarios
- a SunSpec reader and query client (`wattplane-query`)
- the site controller's decision loop (`wattplane-controller`) against a mock inventory

- the inventory manager (`wattplane-inventory-manager`): the gRPC API on Postgres
- the node agent (`wattplane-node-agent`): reads its node from Kubernetes and its GPUs from the DCGM exporter, registers them with the inventory manager and reports their readings
- a local kind cluster with the fake GPU operator (`make kind-up`)

Next: the controller on the inventory manager, in the same local cluster. See the [roadmap](docs/roadmap.md).

**Site assumption: off-grid.** Solar and a battery feed a hybrid inverter, and the inverter feeds the GPU nodes. There is no grid. The register map follows the SunSpec layout as used by Fronius GEN24-style hybrid inverters.

## Quick start

Needs Go 1.24 or later.

```bash
make build
```

Start the mock inverter:

```bash
bin/wattplane-sim -scenario night_discharge
```

In a second terminal, read the site summary over Modbus:

```bash
bin/wattplane-query -site
```

In a third terminal, run the controller against the mock inverter and a mock 2-node cluster:

```bash
bin/wattplane-controller -cluster testdata/wattplane-cluster-mock.yaml
```

Switch the scenario and watch the controller change the GPU limits:

```bash
curl -X POST localhost:8020/scenario/at_reserve
```

```bash
curl -s localhost:8080/status
```

## Docs

| Doc | What it covers |
|---|---|
| [Architecture](docs/architecture.md) | The services, how they talk, and what is built so far |
| [Inventory design](docs/inventory-design.md) | The inventory manager's gRPC API and Postgres tables |
| [Roadmap](docs/roadmap.md) | The order of work, one use case at a time |
| [Development](docs/development.md) | Building, testing, linting, code layout and conventions |
| [Mock inverter and query client](docs/mock-and-query.md) | Flags, HTTP routes and how SunSpec decoding works |
| [Use case 1.1: GPU power follows the supply](docs/gpu_follows_supply.md) | Supply reader, inventory contract and the decision maths |
| [Third-party software](docs/third-party.md) | Licenses of bundled and linked code |

## License

Proprietary. All rights reserved. No license is granted to use, copy or distribute this software.

Third-party components keep their own licenses; see [docs/third-party.md](docs/third-party.md).
