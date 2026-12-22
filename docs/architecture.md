# Architecture

wattplane runs one control loop per site, every few seconds:

1. **Read the supply.** Ask the inverters what the site can give right now.
2. **Read the GPUs.** Every node reports its GPUs, their limits and their draw.
3. **Decide.** Subtract everything that isn't a GPU, keep a margin, and split the rest into a limit per GPU.
4. **Apply and record.** Set the limits and store each change with the reading that caused it.

If any part loses sight of another, the GPUs fall to a safe limit.

## Services

```mermaid
flowchart TB
    subgraph site["Energy site"]
        inv["Inverters<br/>(wattplane-sim in development)"]
    end

    subgraph cluster["Kubernetes cluster, namespace wattplane"]
        subgraph nodes["Every GPU node"]
            agent["node-agent<br/>DaemonSet<br/>discovers GPUs, reports readings,<br/>applies limits"]
            gpus["DCGM exporter<br/>(of the GPU operator, or of the<br/>fake GPU operator in development)"]
        end
        ctl["site-controller<br/>Deployment<br/>supply reader + decision loop"]
        im["inventory-manager<br/>Deployment<br/>the only service that talks to the database"]
        pg[("Postgres<br/>nodes, gpus,<br/>supply_readings, decisions")]
    end

    agent -- "HTTP: metrics" --> gpus
    agent -- "gRPC: Register, Report" --> im
    ctl -- "Modbus TCP, read-only" --> inv
    ctl -- "gRPC: snapshot, readings, decisions" --> im
    im -- "SQL" --> pg
    you(["Operator"]) -. "HTTP: switch scenario" .-> inv
    you -. "HTTP: /status" .-> ctl
```

| Service | Runs as | Does | State |
|---|---|---|---|
| `wattplane-sim` | Deployment (development only) | Mock inverter. Serves SunSpec registers for one of 8 scenarios over Modbus TCP | Built |
| `wattplane-controller` (site controller) | Deployment, one per site | Reads 1..n inverters and aggregates the supply. Every tick it stores the reading in the inventory manager, reads every node and GPU from it, and stores a limit decision per GPU | Built |
| `wattplane-node-agent` | DaemonSet, one per GPU node | Discovers the node's GPUs, reports inventory and live readings, applies limits | Built; reads the DCGM exporter; sets limits through NVML, or only recommends them. Every call carries the site's token. Installed by a Helm chart, [Node agent Helm chart](node-agent-chart.md). See [Node agent](node-agent.md) |
| `wattplane-inventory-manager` | Deployment | Owns the Postgres schema and migrations. Every other service reads and writes inventory through its gRPC API | Built; the node agent and the controller call it. It also stores the [settings](settings.md) |
| `wattplane-console` | Deployment | The web console: sign-in, the overview and the GPUs page. Reads the fleet from the inventory manager, and asks the controller and the simulator how they are | First pages built. See [Web console](console.md) |
| Postgres | StatefulSet | Stores nodes, GPUs, supply readings and decisions | Planned |

`wattplane-query` is a command-line client for people, not a service: it reads a SunSpec device and prints its points or a site summary.

## How the services talk

- **gRPC between services.** The messages are defined once in `.proto` files, so the agent, the controller and the inventory manager share one contract. Traffic is unencrypted inside a local cluster for now; mutual TLS comes before any real site.
- **Modbus TCP to the inverters, read-only.** wattplane never writes to an inverter or battery.
- **HTTP only where a person is on the other end:** the simulator's scenario switch, and the controller's `/healthz` and `/status`.
- **Only the inventory manager talks to Postgres.** A future console backend, fleet service or billing job calls the inventory manager; none of them gets database credentials.

A browser cannot speak native gRPC. A future web console will call a small console backend over HTTP with JSON, and that backend will call the inventory manager over gRPC.

## Data flow

**Discovery (agent start, then on change).** The node agent reads its node's labels from Kubernetes and lists its GPUs from the DCGM exporter: identity (UUID, model, PCI bus). Power bounds (minimum, maximum and default limit) come from NVML when the agent uses it, and otherwise from a table by GPU product, as the safe limit always does. It registers them with the inventory manager, which upserts the node and GPU rows.

**Live readings (every few seconds).** The agent reports each GPU's draw, enforced limit, utilization and energy counter. The inventory manager updates the GPU rows and the node's last-seen time. A node that stops reporting becomes `stale`.

**The decision loop (every poll interval).**

```mermaid
sequenceDiagram
    participant C as site-controller
    participant I as Inverters
    participant M as inventory-manager
    participant P as Postgres
    C->>I: read SunSpec models (Modbus)
    I-->>C: PV, battery, charge level, limits
    C->>M: record supply reading
    M->>P: insert supply_readings
    C->>M: get cluster snapshot
    M->>P: select nodes, gpus
    M-->>C: every node and GPU
    Note over C: decide a limit per GPU
    C->>M: record decisions
    M->>P: insert decisions, set desired limits
```

**Applying limits.** The agent picks up each GPU's desired limit from the inventory manager with every report. In `autonomous` mode it sets it on the GPU through NVML, reads back what the GPU enforces, and reports it. In `recommend` mode, the default, it logs the limit for a person to apply and changes nothing.

## Fail-safe behaviour

| What is lost | What happens | State |
|---|---|---|
| Controller can't read an inverter for 15 s | Every GPU is set to its safe limit | Built |
| A node stops reporting | The node is marked stale. Its last limits are counted as still drawn, and the remaining budget is split among live nodes | Built in the decision maths |
| Controller stops, or can't reach the inventory manager | Nothing renews the limits. They run out after 15 s, and every agent brings its GPUs down to the safe limit by itself | Built |
| Agent can't reach the inventory manager | The limits it holds run out after 15 s, and it brings its GPUs down to the safe limit by itself | Built |

The safe limit, the 15 seconds and every other timing are [settings](settings.md). In `recommend` mode the agent sets nothing: it logs the safe limit for a person to apply.

## Units and signs

- Power is in **milliwatts** and energy in **millijoules** inside the code, matching NVML. Watts are for display only.
- Battery power is **positive when discharging** and negative when charging.
- Off-grid, the nodes draw `pv + battery`.

## Code layout

```
cmd/wattplane-sim/            mock inverter
cmd/wattplane-query/          SunSpec query client
cmd/wattplane-controller/     site controller
cmd/wattplane-inventory-manager/  inventory manager (gRPC on Postgres)
cmd/wattplane-node-agent/     node agent
cmd/wattplane-ctl/            lists and changes settings; switches the mock inverter's scenario
cmd/wattplane-console/        web console
internal/site/                Reading, Supply, the Reader interface, multi-inverter aggregation
internal/driver/sunspec/      SunSpec scanner, decoder, register layouts, Modbus client
internal/inventory/           the controller's view of the inventory, and its gRPC client of the inventory manager
internal/decision/            per-GPU limit maths
internal/controller/          the control loop and its HTTP status
internal/inventorymanager/    the inventory manager's gRPC service and its SQL
internal/gpu/                 the GPU backend contract; internal/gpu/dcgm reads the DCGM exporter, internal/gpu/nvml sets limits through NVML
internal/bmc/redfish/         reads a server's power from its BMC over Redfish, for the node's base power
internal/kube/                the small Kubernetes API client the agent uses
internal/nodeagent/           the node agent's loop: discover, register, report, limit
internal/mock/                mock inverter data loader and Modbus server
internal/console/             the console's pages, sign-in, templates and static files
internal/sitetoken/           the site's token: made by the console, sent by the agent, checked by the inventory manager
testdata/                     mock inverter scenarios, DCGM exporter pages
deploy/kind/, hack/           the local kind cluster and its setup script
deploy/charts/wattplane-node-agent/     the node agent's Helm chart, for a real cluster
```

The decision loop depends only on two interfaces: a supply reader and `inventory.Store`. The store is `inventory.Client`, a gRPC client of the inventory manager. There is no other implementation: tests run the loop on a real inventory manager and Postgres.
