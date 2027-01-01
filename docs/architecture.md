# Architecture

This page says what WattPlane's services are, how they talk and what happens when one of them fails. It is for a person who runs WattPlane and wants to know what is on their cluster, and for a person who is about to change the code.

WattPlane runs one control loop for a site, every 2 seconds as installed:

1. **Read the site.** What the site can give right now: from the simulator on a simulated site, from the site's typed limit or from evcc on a real one.
2. **Read the GPUs.** Every server reports its GPUs, their limits, their draw and the work on them.
3. **Decide.** Take away what the servers draw without their GPUs, and share the rest out as one limit a GPU: firm work first.
4. **Apply and record.** The agents set the limits, and each change is stored with the reading that caused it.

If any part loses sight of another, the GPUs fall to their safe limit.

## The services

```mermaid
flowchart TB
    subgraph power["The site's power"]
        sim["wattplane-sim<br/>simulated sites"]
        evcc["evcc<br/>real Solar + battery sites"]
    end

    subgraph cluster["Kubernetes cluster"]
        subgraph nodes["Every GPU server"]
            agent["wattplane-node-agent<br/>DaemonSet"]
            dcgm["DCGM exporter"]
            bmc["BMC"]
        end
        ctl["wattplane-controller<br/>site controller"]
        im["wattplane-inventory-manager"]
        con["wattplane-console"]
        pg[("Postgres")]
    end

    agent -- "HTTP: metrics" --> dcgm
    agent -- "Redfish: server power" --> bmc
    agent -- "gRPC: register, report" --> im
    ctl -- "Modbus TCP, read only" --> sim
    ctl -- "HTTP GET, read only" --> evcc
    ctl -- "gRPC: readings, decisions" --> im
    con -- "gRPC" --> im
    con -- "HTTP" --> ctl
    con -- "HTTP: replays" --> sim
    im -- "SQL" --> pg
    you(["You"]) -- "browser" --> con
    ems(["Energy management system"]) -. "gRPC: external cap" .-> im
```

| Service | Runs as | What it does |
|---|---|---|
| `wattplane-inventory-manager` | Deployment | Keeps everything that is stored: servers, GPUs, readings, decisions, settings, sites and replays. It is the only service that talks to Postgres |
| `wattplane-controller`, the site controller | Deployment, one for the install | Runs one loop for each real site and one for the simulated side. A loop reads its site's power, reads that site's servers and GPUs from the inventory manager, and decides a limit for each GPU on every tick. A loop that fails or loses its reading stops no other |
| `wattplane-node-agent` | DaemonSet, one on each GPU server, at the site | Finds the server's GPUs, reports their readings and the work on them, reads the server's power from its BMC, and sets the limits through NVML ([install.md](install.md#add-your-gpu-servers)) |
| `wattplane-console` | Deployment | The web console ([console.md](console.md)). It reads and stores through the inventory manager, asks the controller how it is, and starts replays on the simulator |
| `wattplane-sim` | Deployment | The power side of every simulated site ([simulator.md](simulator.md)). No real site reads it |
| Postgres | StatefulSet | The database. The inventory manager makes its tables and brings them up to date when it starts |

Two programs are for a terminal. `wattplane-ctl` lists the sites, lists and changes settings, sets an external cap, lists the GPUs and exports a replay. With `--site` and a real site's id it is about that site, and with none about the simulated side. `wattplane-query` reads a SunSpec device ([simulator.md](simulator.md#wattplane-query)).

**One WattPlane, many real sites.** The inventory manager, the site controller, the console and Postgres run once, on a management node. Only the node agents run at a site, and each reaches the inventory manager over the network. A real site has its own GPU servers, power source, limit, cap and settings, and nothing done to one site changes another ([live.md](live.md#many-real-sites)). An agent's token names its site, so the agents' chart is installed once for each site, with that site's token.

**evcc** is a separate, open-source program, not part of WattPlane. Each real Solar + battery site has an evcc of its own, at the address stored with the site. The site controller sends it one request, `GET /api/state`, and reads the solar power, the battery's power and the battery's charge from the answer. It sends nothing else and changes nothing in evcc. WattPlane holds no code of evcc ([evcc.md](evcc.md)).

## How the services talk

- **gRPC between the services.** The messages are defined once, in the `.proto` files of `proto/`. Those files are under the Apache-2.0 licence, so that other software can call the API ([LICENSING.md](../LICENSING.md)).
- **No TLS between the agents and the server.** The agents' calls carry their site's token, and the calls that set an external cap carry the site's cap token, but the connection is not encrypted ([install.md](install.md#what-it-does-not-do)).
- **Read only towards the site's power.** WattPlane never writes to an inverter, a battery, a meter or evcc.
- **Only the inventory manager talks to Postgres.** No other service has the database's password.
- **HTTP where a person or a browser is on the other end:** the console, the controller's `/healthz`, `/status` and `/evcc/check`, and the simulator's control routes.

## The API

The inventory manager's API is eight gRPC services, split by who calls them.

| Service | Caller | What it is for |
|---|---|---|
| `AgentService` | Node agent | Registers a server with its GPUs, and reports their readings. The answer to a report carries the limits wanted for that server's GPUs. Every call carries a site's token, and the token says which site the server belongs to |
| `ControlService` | Site controller | Lists the real sites. For one site at a time it stores each reading of the site's power, hands out the site's servers and GPUs for the decision, and stores the decisions |
| `QueryService` | Console, tools | Lists servers and GPUs, and the history of readings, decisions and external caps |
| `RecommendationService` | Console | Lists the limits recommended while the agents only recommend, and dismisses one |
| `SettingsService` | Console, `wattplane-ctl` | Lists every setting with its value, default and range, and stores changes ([settings.md](settings.md)) |
| `RunService` | Console | Keeps each replay with its numbers, and the days a person uploaded |
| `SiteService` | Console, `wattplane-ctl` | Keeps the sites and each site's two tokens, the agents' and the cap's: makes, opens and deletes a site |
| `BudgetService` | An energy management system, `wattplane-ctl`, console | Sets, ends and reports an external cap ([external-cap.md](external-cap.md)). Every call carries a cap token, and the token says which site the cap is for |

## The tables

The schema is in the migrations, `internal/inventorymanager/postgres/migrations/`, with a comment on every column. What the main tables are for:

| Table | One row for | Grows |
|---|---|---|
| `nodes` | A GPU server, with its base power and when it was last seen | No |
| `gpus` | A GPU: what was found, its latest reading, the limit wanted and the limit enforced | No |
| `supply_readings`, `inverter_readings` | A tick of the control loop: what the site could give, or the error | Yes |
| `decisions` | A change of one GPU's limit, with its reason and the reading that caused it | Yes, on change only |
| `recommendations` | A limit recommended for one GPU while the agents only recommend | Yes, on change only |
| `gpu_samples`, `node_power_samples` | The history of GPU readings and of server power, which a replay's report is made from | Yes |
| `settings`, `site_settings`, `sites`, `site_tokens` | A stored setting of the simulated side, a setting of one site, a site, and a site's token for its agents or for its cap | No |
| `replay_runs`, `saved_traces` | A replay with its numbers, and a day a person uploaded | With each replay and upload |
| `outside_budgets` | An external cap that was set, with its end | With each cap |

Every row that belongs to a real site carries its `site_id`: its servers, readings, decisions, recommendations and caps. 0 is the simulated side.

## The data flow

**Discovery, when an agent starts and on a change.** The agent reads its server's labels from Kubernetes and lists its GPUs. The range of limits a GPU accepts comes from NVML. It registers them with the inventory manager.

**Readings, every 2 seconds as installed.** The agent reports each GPU's draw, its enforced limit, its utilization and the pod that holds it. The pod's label says whether its work is firm or flexible ([concepts.md](concepts.md#firm-and-flexible-work)). The agent also reads the server's power from its BMC over Redfish, from which the base power is worked out: what the server draws without its GPUs.

**The decision, on every tick.**

```mermaid
sequenceDiagram
    participant C as Site controller
    participant S as The site's power
    participant M as Inventory manager
    C->>S: read
    S-->>C: solar, battery, charge, or the meter
    C->>M: store the reading
    C->>M: get every server and GPU
    M-->>C: servers, GPUs, settings, external cap
    Note over C: decide a limit for each GPU
    C->>M: store the decisions
```

**Applying limits.** With every report an agent gets the limit wanted for each of its GPUs. When limits are set, it sets them through NVML, reads back what the GPU enforces and reports it. When limits are recommended only, which is how an install starts, it changes nothing and the limits are listed for a person ([install.md](install.md#recommend-only-set-limits-and-putting-limits-back)).

## When a part fails

| What is lost | What happens |
|---|---|
| The controller cannot read the site's power for 15 seconds | Every GPU is set to its safe limit |
| A server stops reporting | It is marked stale after 5 seconds. Its last limits are counted as still drawn, and the rest is shared among the servers that report |
| The controller stops, or cannot reach the inventory manager | Nothing renews the limits. They run out after 15 seconds, and every agent brings its GPUs down to the safe limit by itself |
| An agent cannot reach the inventory manager | The limits it holds run out after 15 seconds, and it brings its GPUs down to the safe limit by itself |
| An agent restarts | The GPUs keep the limits they have. A restart never puts limits back |

The safe limit, the 15 seconds and every other timing are settings ([settings.md](settings.md)), and [concepts.md](concepts.md#the-safe-limit) says what the safe limit is. While limits are recommended only, an agent sets nothing, the safe limit included.

## Units and signs

- Inside the code and the API, power is in milliwatts and energy in millijoules, as NVML has them. Watts are for people: the console, the settings and the reports.
- A battery's power is positive when it discharges and negative when it charges.
- On a Solar + battery site the servers draw the solar power plus the battery's power.

## The code layout

```
cmd/                          one directory for each program
proto/                        the gRPC API (Apache-2.0)
gen/                          the Go code generated from it (Apache-2.0)
examples/ems/                 an example client of the external cap (Apache-2.0)
internal/site/                a reading of the site's power, and the reader's interface
internal/driver/sunspec/      reads the simulator: SunSpec over Modbus TCP
internal/driver/evcc/         reads evcc's state on a real Solar + battery site
internal/decision/            the limit for each GPU
internal/controller/          the control loop and its status
internal/inventory/           the controller's view of the inventory
internal/inventorymanager/    the gRPC services and their SQL, with the migrations
internal/nodeagent/           the agent's loop: discover, register, report, limit
internal/gpu/                 reading GPUs (DCGM exporter) and setting limits (NVML)
internal/bmc/redfish/         a server's power from its BMC
internal/kube/                the small Kubernetes client the agent uses
internal/mock/                the simulator
internal/console/             the console's pages, sign-in, templates and static files
internal/report/              a replay's report
internal/sitetoken/           the site's token
internal/configfile/          reading each program's config file
deploy/charts/                the two Helm charts
deploy/kind/, hack/           the local cluster and the scripts
testdata/                     the simulator's scenarios and the recorded days
```

The decision depends on two interfaces only: a reader of the site's power, and the inventory. [CONTRIBUTING.md](../CONTRIBUTING.md) says how to build, test and send a change.
