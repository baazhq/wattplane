# wattplane

wattplane sets every GPU's power limit to match what an energy site can supply, as the supply changes.
It reads the site's inverters over Modbus TCP (SunSpec) and reads every GPU from the DCGM exporter on its node.
It then keeps the GPUs' total draw inside the supply.
It only reads the energy side. Its only writes are GPU power limits.

**Status.** Working today, with no inverter and no GPU needed:

- a mock inverter (`wattplane-sim`) with 8 site scenarios
- a SunSpec reader and query client (`wattplane-query`)
- the site controller (`wattplane-controller`): every 2 seconds it reads the inverters, stores the reading in the inventory, reads every GPU from it and stores a limit decision per GPU
- the inventory manager (`wattplane-inventory-manager`): the gRPC API on Postgres
- the node agent (`wattplane-node-agent`): reads its node from Kubernetes and its GPUs from the DCGM exporter, registers them with the inventory manager and reports their readings. It sets each GPU's limit through NVML, or only recommends it, and brings every GPU down to a safe limit when the limits stop being renewed
- settings stored in Postgres and changed while everything runs (`wattplane-ctl`), ready for a console
- a local kind cluster with the fake GPU operator, where all of this runs together (`make kind-up`)

To see it work end to end, follow [the demo](docs/demo.md). What comes next is in the [roadmap](docs/roadmap.md).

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

Switch the scenario and read again:

```bash
bin/wattplane-ctl scenario at_reserve
```

The site controller needs an inventory manager with GPUs in it, which node agents fill. The quickest way to run all of it is the local cluster:

```bash
make kind-up
```

Docker needs 4 GB of memory and 2 CPUs for it: 32 simulated H100 on four servers. `make kind-up FLEET=l40s` is a smaller fleet that needs 3 GB and 2 CPUs.

That creates the cluster, installs the site and starts the node agents and the sample workloads. `make console` then opens the [web console](docs/console.md): sign in, open a site and press "Start replay". `make kind-up SEED=0` starts with no site, so the first one is yours to make. [The demo](docs/demo.md) walks through the same by hand, from `make kind-bare`. `make demo` then replays a recorded day of sun three times, following the supply and at two fixed limits, and writes a report that compares the runs to `out/demo/report.html`. It takes a little over 30 minutes. `make demo-days` replays three days in a row, two of them with weak sun.

## Docs

| Doc | What it covers |
|---|---|
| [Architecture](docs/architecture.md) | The services, how they talk, and what is built so far |
| [Inventory design](docs/inventory-design.md) | The inventory manager's gRPC API and Postgres tables |
| [Web console](docs/console.md) | The pages: sites, replaying a day, results and GPUs, the look, `make console`, and how sign-in works |
| [Demo](docs/demo.md) | One use case end to end on a local cluster, step by step, and `make demo`: one recorded day replayed three times and compared |
| [Database reference](docs/database.md) | Every table and column: what it holds, its unit and where the value comes from |
| [Configuration](docs/configuration.md) | The config file of each program, every key and flag, and where secrets and settings go |
| [Settings](docs/settings.md) | Every setting, how it is stored and how to change it while everything runs |
| [A power budget from outside](docs/outside-budget.md) | A system outside WattPlane says how much compute may use and until when: the calls, the token, what the controller does and `make demo-budget` |
| [The sample charging site, number by number](docs/charging-site-numbers.md) | Where each number of the default cluster's "Apartment garage" comes from, and the sums behind what its pages print |
| [A site on a grid connection](docs/grid-site.md) | A meter and a connection limit in place of the sun and the battery: what the controller does, what is stored and reported, recorded days of other load on a shared connection, `make demo-grid` and `make demo-grid-days` |
| [Run reports](docs/report.md) | Exporting a run to files, the numbers of a run and the HTML report |
| [Node agent](docs/node-agent.md) | Discovery, reports, power limits, the fall to the safe limit, base power from the BMC and the config file |
| [Node agent Helm chart](docs/node-agent-chart.md) | The chart the console's install command installs, its values, `make chart` and what publishing would take |
| [Roadmap](docs/roadmap.md) | The order of work, one use case at a time |
| [Development](docs/development.md) | Building, testing, linting, code layout and conventions |
| [Mock inverter and query client](docs/mock-and-query.md) | Flags, HTTP routes and how SunSpec decoding works |
| [Use case 1.1: GPU power follows the supply](docs/gpu_follows_supply.md) | Supply reader, inventory contract and the decision maths |
| [Third-party software](docs/third-party.md) | Licenses of bundled and linked code |

## License

WattPlane is licensed under the GNU Affero General Public License v3.0 (AGPL-3.0-only). See [LICENSE](LICENSE). Third-party components keep their own licenses; see [docs/third-party.md](docs/third-party.md).
