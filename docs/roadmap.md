# Roadmap

We build one use case at a time. Each step ends with something that runs and can be checked, and the next step starts only after that check passes.

Use case numbers (1.1, 2.2 and so on) are the ones in the product vision.

## Milestone 1: simulated site

Everything in this milestone runs on a laptop: a local Kubernetes cluster, fake GPUs and the mock inverter.

| Step | Use case | What gets built | Done when |
|---|---|---|---|
| 0 | Foundation: discovery and inventory | Node agent with fake GPUs. Inventory manager on Postgres. Controller stores supply readings and decisions. Setup script for a local cluster | After setup, every fake GPU is in Postgres. With the simulator and controller running, switching a scenario leaves readings and decisions in Postgres |
| 1 | 1.1 GPU power follows the supply | The agent applies each GPU's limit and reports what the GPU enforces. Limits carry an expiry time | Switching scenarios changes the enforced limit of every fake GPU, with no overdraw |
| 2 | 2.2 Safe floor when readings stop | Controller falls back when the inverter stops answering. Agent falls back when its limits expire | Cutting the inverter link, or stopping the controller, drops every GPU to its safe limit within 15 seconds |
| 3 | 3.2 Record of every power decision | Each decision links to the supply reading that caused it. A query lists decisions by GPU and time | Every limit change in a test run can be traced to a reading |
| 4 | 1.4 More GPUs on one connection | A site ceiling (inverter rating or breaker size) caps the total | The total never passes the ceiling, whatever the supply |
| 5 | 2.1 Graceful step-down on low battery | Limits step down as the battery nears its reserve | A replayed night shows limits falling in stages before the reserve |
| 6 | 3.1 Energy per GPU | Energy counters per GPU, stored over time | Energy per GPU for a run matches the sum of its readings |
| 7 | Replayed day and site view | The mock replays a recorded day. A console shows the site | A replayed day and night drives every limit with no overdraw |

**Already built before step 0:** the mock inverter, the SunSpec reader, multi-inverter aggregation and the decision maths for 1.1, run against an in-memory inventory.

**Where we are:** steps 0, 1 and 2 are built, and `make kind-check` checks them on a local cluster ([demo](demo.md)). Step 3 is next; its parts mostly exist, since every decision is already stored with its supply reading and can be listed by GPU and time.

**Built ahead of its milestone, on the simulated site:** 1.5, power moved to busy GPUs. The report lists energy and idle time by workload ([report.md](report.md#energy-by-workload)), and with `controller.idle_release` on a GPU that does no work gives the power held for it to GPUs that do ([settings.md](settings.md#idle-gpus)). `make demo-usage` runs it on the local cluster ([demo.md](demo.md#idle-gpus-give-up-their-power)). An idle GPU's own energy does not go down: it draws its idle power whatever its limit, and the gain is the power handed to working GPUs. Still to come for 1.5: real GPUs. Switching idle GPUs or servers off, lower clock speeds, packing work onto fewer GPUs and heat are not part of it.

**Built ahead of its milestone, on the simulated site:** 1.6, a power target for a set time, which the product vision places in milestone 3. A system outside WattPlane says how much all of compute may use and until when: a [power budget from outside](outside-budget.md). The controller plans with the lower of that and the site's own supply, and reports back whether and how fast it was met. `make demo-budget` runs it on the local cluster ([demo.md](demo.md#a-budget-from-outside)). Still to come for 1.6: a site with no inverter, where this budget is the only number; an HTTP front; real GPUs.

**Built ahead of its place in this list, on the simulated site:** 1.4, more GPUs on one connection (step 4). A site whose power comes through [a grid connection](grid-site.md) has a meter and a connection limit: the controller hands out the limit less what else the connection carries, so the GPUs use what the connection leaves and the total stays under it. The report counts every reading over the limit. `make demo-grid` runs it on the local cluster ([demo.md](demo.md#a-site-on-a-grid-connection)). The console asks where the GPUs are, a rack, a room, a venue or a shared connection, and works the limit of a room or a venue out from its breaker ([console.md](console.md#where-are-your-gpus)). A shared connection replays recorded days of what else is on it, a charging station's and an office building's, and `make demo-grid-days` checks that the GPUs give way within 15 seconds when that load rises ([grid-site.md](grid-site.md#recorded-days-of-other-load)). Still to come for 1.4: the apartment charging days, a real meter and real GPUs.

### Step 0 in detail

1. Housekeeping: docs, lint, code conventions.
2. Design: the gRPC messages and the Postgres tables. Reviewed before any service is built on them.
3. Inventory manager: gRPC service, Postgres, migrations.
4. Node agent: fake GPU backend, discovery, register and report.
5. Site controller: use the inventory manager in place of the mock; store readings and decisions.
6. Container image, Kubernetes manifests, setup script.

## Later milestones

| Milestone | Use cases |
|---|---|
| 2 Pilot site | A reader for the pilot site's inverters, real GPUs, 1.2 spare solar, 2.3 capping for heat, 3.3 savings checked by a meter, the limit helper |
| 3 Fleet | Fleet view across sites, 1.6 a power target for a set time on real sites, 3.1 energy per job and tenant, 2.1 jobs saved and nodes drained, 2.4 replicas moved on power loss |
| 4 Efficiency and health | 1.3 allowed slowdown per workload, 3.1 energy per token, 1.5 power moved to busy GPUs on real GPUs, 4.1 to 4.5 health checks |

No milestone is dated.
