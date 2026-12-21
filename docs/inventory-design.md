# Inventory manager: API and database design

**Status: built.** `wattplane-inventory-manager` implements this design. The node agent and the site controller call it.

- `proto/wattplane/inventory/v1/*.proto`: the gRPC API
- `gen/wattplane/inventory/v1/`: the Go code generated from it (`make proto`)
- `internal/inventorymanager/postgres/migrations/`: the Postgres schema (`0001_init.sql`, then `0002_recommendations.sql` and `0003_settings.sql`)
- `internal/inventorymanager/`: the service; `internal/inventorymanager/postgres/`: its SQL

The inventory manager is the only service that connects to Postgres. Every other service calls its gRPC API.

## Who calls what

The API is eight services, split by caller. A caller gets only the methods it needs, which is what mutual TLS will enforce later. Today two things are enforced. Every `AgentService` call must carry the site's token, as the gRPC metadata `authorization: Bearer <token>`, or it fails with `UNAUTHENTICATED` ([console.md](console.md#the-install-command)). And every `BudgetService` call must carry the budget token, which is never the site's ([outside-budget.md](outside-budget.md#the-budget-token)).

| Service | Caller | Method | What it does |
|---|---|---|---|
| `AgentService` | node agent | `RegisterNode` | Stores the node and every GPU the agent discovered. Replaces the node's earlier registration |
| | | `ReportSamples` | Stores each GPU's latest reading and marks the node as seen. The response carries the limits wanted for the node's GPUs |
| `ControlService` | site controller | `RecordSupplyReading` | Stores one tick's supply reading, or the error if the read failed |
| | | `GetClusterSnapshot` | Returns every node and GPU, for the decision loop |
| | | `RecordDecisions` | Stores limit changes and sets each GPU's wanted limit, all or nothing |
| | | `ReportRunningSettings` | Keeps the value of every controller setting the controller is running with, for `ListSettings` to hand out |
| `QueryService` | console backend, tools | `ListNodes` | Nodes with their GPUs |
| | | `ListSupplyReadings` | Supply readings by time range, newest first, paged |
| | | `ListDecisions` | Decisions by time range, node or GPU, newest first, paged |
| | | `ListSamples` | The history of GPU samples by time stored, node or GPU, newest first, paged |
| | | `ListNodePower` | The history of node power readings by time stored or node, newest first, paged |
| | | `ListOutsideBudgets` | The budgets from outside that were in force at some time in a window, oldest first, each with when a later one replaced it |
| `RecommendationService` | console backend | `ListRecommendations` | Recommendations by status, time range, node or GPU, newest first, paged |
| | | `DismissRecommendation` | Marks a pending recommendation as dismissed |
| `SettingsService` | console backend, `wattplane-ctl` | `ListSettings` | Every setting with its stored value, default, range and description |
| | | `UpdateSettings` | Stores or removes values, all or nothing |
| `RunService` | console backend | `CreateRun` | Keeps a replay the console starts. Refused while another is going |
| | | `UpdateRun` | Stores a run's first and latest site time, when it ends how it ended and its numbers, and after that the two fixed limits it is compared with. A run that has ended cannot be set going again |
| | | `ListRuns` | The runs, newest first, paged, or only the one that is going |
| | | `SaveTrace` | Keeps a day of sun a person brought, as the content of a trace file of at most 3 MiB |
| | | `ListTraces` | The saved days, oldest first, without their content |
| | | `GetTrace` | One saved day with its content |
| `SiteService` | console backend | `EnsureSiteToken` | Stores the nonce and SHA-256 of the site's token when the site has none, and returns the site's either way |
| | | `ListSites` | The console's sites, oldest first, each with its settings and its last run. Makes the first site from the stored `site.` settings when there is none yet |
| | | `CreateSite` | Stores a new site from its `site.` settings and opens it |
| | | `OpenSite` | Opens a site: the open site's `site.` settings go into its row and this site's into the settings store |
| | | `DeleteSite` | Removes one site by its id, with its `site.` settings and every replay run kept against it, in one transaction. Keeps the other sites, the servers, the token, saved traces and the other settings. Fails with `FAILED_PRECONDITION` while a run is going |
| `BudgetService` | a system outside WattPlane, `wattplane-ctl`, console backend | `SetBudget` | Stores a [power budget from outside](outside-budget.md) with its end and puts it in force. Every call of this service must carry the budget token |
| | | `ClearBudget` | Ends the budget in force |
| | | `GetBudgetStatus` | The budget in force, what compute draws and is limited to, the lowest it can go, and whether and how fast the budget was met |

## Tables

```mermaid
erDiagram
    nodes ||--o{ gpus : has
    gpus ||--o{ decisions : "limit changes"
    supply_readings ||--o{ inverter_readings : "per inverter"
    supply_readings |o--o{ decisions : caused
    gpus ||--o{ recommendations : "limits to apply"
    decisions |o--o{ recommendations : "set the limit"

    nodes {
        bigint id PK
        text cluster UK
        text name UK
        jsonb labels
        bigint base_power_mw
        smallint base_power_source
        bigint total_power_mw
        timestamptz base_power_read_at
        timestamptz registered_at
        timestamptz last_seen_at
        smallint limit_mode
    }
    gpus {
        text uuid PK
        bigint node_id FK
        text model
        bigint min_limit_mw
        bigint max_limit_mw
        bigint safe_limit_mw
        timestamptz removed_at
        timestamptz sampled_at
        bigint power_draw_mw
        bigint enforced_limit_mw
        bigint desired_limit_mw
    }
    supply_readings {
        bigint id PK
        timestamptz read_at
        text error
        bigint available_now_mw
        bigint pv_mw
        bigint battery_mw
        double min_soc_pct
    }
    inverter_readings {
        bigint supply_reading_id PK
        integer position PK
        text inverter
        smallint battery_state
        bigint pv_mw
        bigint battery_mw
        double soc_pct
    }
    decisions {
        bigint id PK
        timestamptz decided_at
        text gpu_uuid FK
        text cluster
        text node_name
        bigint old_limit_mw
        bigint new_limit_mw
        text reason
        bigint supply_reading_id FK
    }
    recommendations {
        bigint id PK
        timestamptz created_at
        text gpu_uuid FK
        text cluster
        text node_name
        bigint current_limit_mw
        bigint recommended_limit_mw
        text reason
        bigint decision_id FK
        text status
        timestamptz resolved_at
    }
    control_state {
        boolean id PK
        timestamptz controller_seen_at
    }
    settings {
        text key PK
        text value
        timestamptz updated_at
    }
```

The diagram shows the main columns. The SQL file has all of them, with comments.

| Table | One row per | Written by | Grows? |
|---|---|---|---|
| `nodes` | GPU node | `RegisterNode`; `last_seen_at` by `ReportSamples` | No |
| `gpus` | physical GPU | `RegisterNode` (what was discovered), `ReportSamples` (latest reading), `RecordDecisions` (wanted limit) | No |
| `supply_readings` | tick of the control loop | `RecordSupplyReading` | Yes |
| `inverter_readings` | inverter per tick | `RecordSupplyReading` | Yes |
| `decisions` | limit change of one GPU | `RecordDecisions` | Yes, on change only |
| `recommendations` | limit recommended for one GPU | `ReportSamples` (made and resolved), `DismissRecommendation` | Yes, on change only |
| `control_state` | (single row) | `RecordSupplyReading` | No |
| `settings` | setting a person has stored | `UpdateSettings` | No |
| `running_settings` | setting whose value the site controller reported | `ReportRunningSettings` | No |

## How the three goals map to it

1. **Agent runs discovery and fills the database.** The agent calls `RegisterNode`. One `nodes` row and one `gpus` row per GPU appear. It then calls `ReportSamples` every few seconds, which fills the reading columns of `gpus`.
2. **Simulator and site controller talk over Modbus.** Each tick the controller reads the inverters and calls `RecordSupplyReading`. One `supply_readings` row and one `inverter_readings` row per inverter appear.
3. **Run a scenario; events settle in Postgres.** The controller calls `GetClusterSnapshot`, decides, and calls `RecordDecisions`. One `decisions` row appears per GPU whose limit changed, linked to the reading that caused it.

## Design choices

**GPU identity is the NVML UUID.** It is unique across sites and survives a reboot. A GPU that moves to another node keeps its row and its history.

**A node is identified by its cluster name and its node name.** A node name is unique only within one Kubernetes cluster, and a site may run more than one. The agent is configured with its cluster's name and sends it in `RegisterNode` and `ReportSamples`. Each decision copies the cluster and node name, and `ListDecisions` filters on either.

**Node status is computed, not stored.** A node is `stale` when `last_seen_at` is older than the stale window (default 5 seconds). A stored status would go wrong the moment the agent that should update it dies.

**A GPU that disappears is marked, not deleted.** If a node registers without a GPU it had before, `removed_at` is set. Its decisions stay readable. It comes back if the GPU returns. `ListNodes` returns removed GPUs on request, with the time they were removed.

**An agent that is out of step is told to register.** `ReportSamples` answers `register_required` when it does not know the node, or when a sample is for a GPU that is not a present GPU of that node. Such a sample is dropped; the node's other samples are stored.

**Only the latest GPU reading is kept.** `ReportSamples` overwrites the reading columns. A history of GPU readings comes with use case 3.1 (energy per GPU), as its own table.

**Every tick's supply reading is kept.** At one reading every 2 seconds, a site writes about 43,000 `supply_readings` rows a day. Each tick is a row, so a gap in the rows shows when the controller was not running. A retention period will be added later.

**A failed supply read is also a row.** It has `error` set and no numbers; a check constraint enforces one or the other. This way a "supply went stale" fallback has a recorded cause.

**Every decision points at its reading.** `decisions.supply_reading_id` links a limit change to the supply reading that caused it. This is the audit record of use case 3.2.

**Decisions are append-only.** Rows are inserted and never changed. A GPU with decisions cannot be deleted.

**`RecordDecisions` is one transaction.** It inserts the audit rows and sets `gpus.desired_limit_mw` together, so the record and the wanted state cannot disagree.

**Limits reach the agent in the `ReportSamples` response.** The agent already calls every few seconds, so no second connection or stream is needed. A limit takes at most one report interval to arrive.

**Limits expire.** The response says how long the limits stay valid (`limits_valid_for`), counted from when the agent receives it. Each `RecordSupplyReading` renews them, a failed read included, through `control_state.controller_seen_at`. If the controller stops, the validity runs down to zero and agents fall to the safe limit. If the agent cannot reach the inventory manager, its last validity runs out the same way. A duration is used, not a timestamp, so node clocks need not agree.

**The controller compares with the limit it last decided.** A decided limit takes up to a report interval to be set on the GPU, and in recommend mode it is never set by the agent. If the controller compared its target with the enforced limit, it would store the same decision on every tick. It compares with `desired_limit_mw`, and with the enforced limit only for a GPU that has no decision yet.

**Settings are rows, with the rules in the inventory manager.** A setting a person stored is one row of `settings`, as text. Which settings exist, their kinds, ranges, defaults and descriptions are code in the inventory manager, so `ListSettings` can describe them to a console and `UpdateSettings` can turn down a value before it is stored. A setting with no row has its default. See [Settings](settings.md).

**Settings ride on calls that already exist.** `RegisterNodeResponse` and `ReportSamplesResponse` carry the agents' settings (`AgentSettings`), and `GetClusterSnapshotResponse` the controller's (`ControllerSettings`). No program polls for settings or needs a restart: a change reaches an agent within one report interval and the controller on its next tick. A field that is unset means "use your own start-up flag".

**The safe limit is a site setting over a per-model default.** `gpu.safe_limit` is one value in watts for the site. The agent and the controller fit it into the range each GPU accepts. With none stored, each GPU has the safe limit its agent registered, from the per-model table.

**A node says what its agent does with limits.** `RegisterNode` carries `limit_mode`: `recommend` (a person applies the limits) or `autonomous` (the agent applies them). An agent that does not say is neither: nothing is recommended for its node.

**Recommendations are made by the inventory manager, not by the agent.** It already holds both sides: the limit wanted for a GPU and the limit the GPU reports as enforced. On each `ReportSamples` from a node in recommend mode, a GPU whose wanted limit differs from its enforced limit by more than one watt gets a `pending` recommendation, with the reason of the decision that set the limit. The agent needs no extra call.

**A recommendation is pending once, then resolved once.** A GPU has at most one pending recommendation; a unique index enforces it. Resolved rows are kept as the history of what was recommended and what became of it.

| Status | Set when |
|---|---|
| `pending` | The recommendation is made |
| `applied` | The GPU reports the recommended limit as enforced, to within one watt |
| `dismissed` | A person dismisses it through `DismissRecommendation`. The same limit is not recommended again until the wanted limit changes |
| `superseded` | The wanted limit changed, the GPU was removed, or its node left recommend mode |
| `expired` | The site controller stopped renewing limits (see "Limits expire"). The limit is recommended again if the controller returns |

Statuses change when the node next reports, so a stale node's pending recommendations stay pending.

**The inventory manager's clock stamps every row.** Times it assigns (`registered_at`, `last_seen_at`, `controller_seen_at`) and the staleness and validity sums come from one clock, not from the database's or a caller's. A request may leave `read_at`, `decided_at` or `sampled_at` unset to get that clock's time.

**Lists page by position, not by offset.** A page token holds the time and id of the last row returned, so a list read while new rows arrive neither repeats nor skips a row.

**No site column.** One site has one inventory manager and one database. A fleet service will collect from the sites.

**Units.** Power is `bigint` milliwatts everywhere. The energy counter is `numeric(20,0)` because NVML's counter is an unsigned 64-bit number.

## What each step uses

| Part | Used from |
|---|---|
| `RegisterNode`, `ReportSamples` request, `nodes`, `gpus` discovered and reading columns | Step 0 |
| `ControlService`, `supply_readings`, `inverter_readings`, `decisions`, `gpus.desired_limit_mw` | Step 0 |
| `QueryService` | Step 0, for the setup's checks |
| `ReportSamples` response (`limits`, `limits_valid_for`), `control_state` | When the agent applies limits |
| `NodeInfo.limit_mode`, `RecommendationService`, `recommendations` | When the agent has a recommend mode; shown by the console |
| `SettingsService`, `settings`, `AgentSettings`, `ControllerSettings` | Settings changed while everything runs; edited in the console |
| `SiteService`, `site_tokens`, the token check on `AgentService` | The console's install command |
| `BudgetService`, `outside_budgets`, its own token, `GetClusterSnapshot`'s `outside_budget` | A power budget handed in from outside |

## Left out on purpose

- **Workload fields** beyond the class: a sample carries a `workload_class` (firm or flexible) and the namespace and name of the pod using the GPU. A `priority` and the pod's UID are still left out: they are first needed for energy per job and for priority step-down.
- **`limit_owner`:** only wattplane sets limits, so there is nothing to record yet.
- **Health signals** (XID errors, ECC counts, PCIe link state): milestone 4.
- **Node context** beyond name, labels, kernel, driver and agent version.

Adding a field later is safe: protobuf and the migrations both allow it without breaking older agents.

## Defaults

The first three are [settings](settings.md): the key of the inventory manager's [config file](configuration.md#inventory-manager) is the default, and a stored value takes its place.

| Setting | Default | Where |
|---|---|---|
| Agent report interval | 2 s | `agent.report_interval`; inventory manager's `report_interval` |
| Node stale window | 5 s | `inventory.node_stale_after`; inventory manager's `node_stale_after` |
| Limit validity | 15 s | `inventory.limits_valid_for`; inventory manager's `limits_valid_for` |
| List page size | 100, at most 1000 | `QueryService`, `RecommendationService` |
| Recommendation tolerance | 1 W | Inventory manager |

## Settled questions

1. **How long do we keep supply readings?** Every tick is kept. The alternative, a row only when the supply changes, was turned down. A retention period is still to come.
2. **Is the node name enough to identify a node?** No. A node is identified by cluster name and node name.

## Running it

```sh
export WATTPLANE_DATABASE_URL='postgres://user:password@localhost:5432/wattplane'
bin/wattplane-inventory-manager -listen :9090
```

At start it applies any migration the database does not have yet (`-migrate=false` turns that off). The defaults below are keys of its [config file](configuration.md#inventory-manager). The standard gRPC health service is registered alongside the eight services.

## How this was checked

The design, before anything was built:

- `buf lint` and `buf build` pass on the proto files.
- The schema was applied to Postgres 16.
- The SQL behind each method was run by hand against it: register, re-register with a GPU missing, report, record a good and a failed reading, record decisions, snapshot, both lists and the validity calculation.
- Seven kinds of bad row were confirmed rejected:
  - a reading with both an error and numbers
  - a reading with neither
  - a reading with only some of its numbers
  - a GPU whose maximum limit is below its minimum
  - a decision for an unknown GPU
  - a second `control_state` row
  - deleting a GPU that has decisions

The service: tests in `internal/inventorymanager` start it on a new schema of a real Postgres and call every method over gRPC. See [Development](development.md#tests) for how to run them.
