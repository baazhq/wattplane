# Database reference

Every table and every column in wattplane's Postgres database: what it holds, its unit, and where the value comes from. [Inventory design](inventory-design.md) explains why the tables are shaped this way; this page is the field-by-field reference.

Only the inventory manager connects to the database. Everything else reaches it through the inventory manager's gRPC API, so "written by" below always names an API call and the program that makes it.

## Units and names

A column's suffix is its unit:

| Suffix | Unit | Example |
|---|---|---|
| `_mw` | **milliwatts**, thousandths of a watt. Not megawatts. | `200000` is 200 W |
| `_mj` | millijoules, thousandths of a joule | `3600000000` is 1 kWh |
| `_wh` | watt-hours | |
| `_pct` | percent, 0 to 100 | |
| `_c` | degrees Celsius | |
| `_bytes` | bytes | |
| `_at` | a moment in time, `timestamptz` | |

Power is stored in milliwatts because that is the unit NVML, NVIDIA's driver library, reports and accepts. Storing the driver's own unit as a whole number means no rounding between what a GPU says and what the database holds. To read a column in watts, divide by 1000:

```sql
SELECT name, base_power_mw / 1000.0 AS base_power_w FROM nodes;
```

Settings and the agent's config file are written by people, so they are in watts.

Battery power is positive when the battery is discharging and negative when it is charging.

## Where values come from

| Source | What it is | On the kind cluster |
|---|---|---|
| Kubernetes | The Node object of each GPU node, read by the node agent | The same |
| GPU operator | The `nvidia.com/*` labels it puts on each node | The fake GPU operator |
| DCGM exporter | NVIDIA's metrics exporter on each node, read by the node agent | The fake GPU operator's exporter |
| NVML | The NVIDIA driver's library, which the node agent reads limits from and sets limits through | NVIDIA's nvml-mock |
| Power table | `internal/gpu/dcgm/profiles.yaml`, the limits of each GPU model, for what NVML does not give | The same |
| BMC | The server's management controller, read by the node agent over Redfish | DMTF's Redfish mockup server |
| Inverter | Each solar and battery inverter, read by the site controller over SunSpec Modbus | The mock inverter, `wattplane-sim` |
| Site controller | Its own decisions | The same |
| Agent config | The node agent's [config file](configuration.md#node-agent) | The same |
| A person | Through `wattplane-ctl` today, a console later | The same |

Only power is simulated on the kind cluster: the supply, each GPU's draw, and each server's draw.

## `nodes`

One row per GPU node. A node is identified by its cluster and its name together. The row is written when the node's agent registers (`RegisterNode`), which it does at start and again whenever the node's labels or GPUs change.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The row's number. Other tables point at it | Postgres |
| `cluster` | text | The name of the Kubernetes cluster the node is in. A site can run more than one cluster | Agent config: `cluster` |
| `name` | text | The Kubernetes node name | Agent config: `node_name`, which defaults to the pod's `$NODE_NAME` |
| `labels` | jsonb | Every label on the node, including the GPU operator's `nvidia.com/gpu.*` labels. Kept for display and debugging; no power maths uses it | Kubernetes |
| `kernel_version` | text | The node's kernel version | Kubernetes: `status.nodeInfo.kernelVersion` |
| `driver_version` | text | The NVIDIA driver version | GPU operator: the label `nvidia.com/cuda.driver-version.full`, or the older `.major`, `.minor`, `.rev` labels |
| `agent_version` | text | The version of the node agent that registered | The agent itself |
| `base_power_mw` | bigint, mW | The power of everything on the node that is not a GPU: CPUs, memory, fans, disks, network cards, power supply losses. The site controller takes it off the supply before it shares the rest among the GPUs. See [below](#how-base-power-is-worked-out) | BMC, or agent config. `base_power_source` says which |
| `base_power_source` | smallint | Where `base_power_mw` is from. `0` the agent did not say (an agent from before this column). `1` static: the fixed `base_power.static_watts` of the agent config. `2` bmc: worked out from a BMC reading | The agent |
| `total_power_mw` | bigint, mW | The power of the whole server as its BMC last reported it. NULL if the agent reads no BMC, or has no reading yet | BMC |
| `base_power_read_at` | timestamptz | When the agent took that BMC reading, by the node's clock. NULL when there is none. If it stops moving, the BMC has stopped answering and `base_power_mw` is the last good value | The agent |
| `limit_mode` | smallint | What the agent does with limits. `0` not said, `1` recommend: it sets nothing and each wanted limit becomes a row in `recommendations`. `2` autonomous: it sets the limits itself. `3` restore: it sets each GPU to its default limit once and then acts as in recommend, recommendations included | The `agent.limit_mode` setting, or else agent config: `limit_mode` |
| `simulated_power` | boolean | True if the agent makes up the power its GPUs draw, because they are not real GPUs. NULL in a row from before this column, until the node registers again; `ListNodes` returns it as false | Agent config: `simulate_power` |
| `can_set_limits` | boolean | True if the agent has a way to set a limit: NVML is loaded, or the power is simulated. NULL as above | The agent |
| `test_switch` | boolean | True if the agent runs with its test switch: its GPUs are simulated and it reports their power as real, so `simulated_power` is false. NULL as above | Agent config: `simulate_power` with `test_report_real_power` |
| `registered_at` | timestamptz | When the agent last registered | The inventory manager's clock |
| `last_seen_at` | timestamptz | When the agent last reported. A node whose last report is older than the `inventory.node_stale_after` setting counts as stale. Stale is worked out when the table is read; it is not stored | The inventory manager's clock, at every `ReportSamples` |

`base_power_mw`, `base_power_source`, `total_power_mw` and `base_power_read_at` are written by `RegisterNode` and, when the agent reads a BMC, again by every `ReportSamples`.

### How base power is worked out

A BMC measures the whole server at its power supplies, GPUs included. So:

```
base_power_mw = total_power_mw − the sum of power_draw_mw of the node's GPUs
```

never below zero. The two are read a moment apart, so the value moves a little when the GPUs' draw changes quickly.

The one exception is simulated GPU power (`simulate_power`, as on the kind cluster): a BMC cannot measure it, so nothing is taken off and `base_power_mw = total_power_mw`.

Until the BMC gives its first reading the agent reports `base_power.static_watts` with source `1`. If the BMC later stops answering, the last value stays.

## `gpus`

One row per physical GPU, keyed by the UUID its driver gives it. The columns fall in three groups with three writers.

**Discovered.** Written by `RegisterNode`, from the node agent.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `uuid` | text | The GPU's UUID, such as `GPU-8a1b6f0e-...`. It stays with the card if the card moves to another node | DCGM exporter: label `UUID` |
| `node_id` | bigint | The node the GPU is in: `nodes.id` | The registration |
| `gpu_index` | integer | The GPU's number on its node, from 0. What `nvidia-smi -i` takes | DCGM exporter: label `gpu` |
| `model` | text | The product name, such as `NVIDIA-L40S` | DCGM exporter: label `modelName` |
| `pci_bus_id` | text | The GPU's PCI address, such as `00000000:17:00.0`. For identifying a card; nothing uses it. Empty if the exporter does not report it | DCGM exporter: label `pci_bus_id` |
| `memory_bytes` | bigint, bytes | The GPU's memory | DCGM exporter: total framebuffer, or used plus free |
| `min_limit_mw` | bigint, mW | The lowest power limit the GPU accepts | NVML. Without NVML, the power table |
| `max_limit_mw` | bigint, mW | The highest power limit the GPU accepts | NVML. Without NVML, the power table |
| `default_limit_mw` | bigint, mW | The limit the GPU has when nobody has set one. What a restore sets | NVML. Without NVML, the power table |
| `limit_range_source` | smallint | Where `min_limit_mw`, `max_limit_mw` and `default_limit_mw` came from. `0` not said (a row from before this column). `1` the driver, through NVML. `2` the power table, `internal/gpu/dcgm/profiles.yaml` | The agent |
| `safe_limit_mw` | bigint, mW | The GPU model's own safe limit: what the GPU falls to when the supply cannot be seen or the site controller stops, unless the `gpu.safe_limit` setting names one value for the whole site. `0` means "use `min_limit_mw`" | The power table, moved into the range NVML reports |
| `slowdown_temp_c` | integer, °C | The temperature at which the GPU slows itself down. Always `0` today: the agent reads no temperature | Nothing yet |
| `first_seen_at` | timestamptz | When the GPU was first registered | The inventory manager's clock |
| `removed_at` | timestamptz | Set when the node registers without this GPU, and cleared if the GPU comes back. NULL for a GPU that is present. Rows are kept so that old decisions still point at something | The inventory manager, at `RegisterNode` |

**Latest sample.** Overwritten by every `ReportSamples`, about every 2 seconds. Only the latest sample is kept here; the history is in `gpu_samples`. All NULL until the first report.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `sampled_at` | timestamptz | When the agent took the sample, by the node's clock | The agent |
| `power_draw_mw` | bigint, mW | What the GPU draws now | DCGM exporter. **Simulated** by the agent when `simulate_power` is on, as on the kind cluster |
| `enforced_limit_mw` | bigint, mW | The power limit the GPU is enforcing now. After the agent sets a limit, this is where it shows | NVML. Without NVML, the DCGM exporter, or simulated |
| `gpu_temp_c` | integer, °C | The GPU's temperature. Always `0` today: the agent reads no temperature, it is read from the DCGM exporter directly by whatever needs it | Nothing yet |
| `mem_temp_c` | integer, °C | The GPU memory's temperature. Always `0` today, as above | Nothing yet |
| `utilization_pct` | double precision, % | How busy the GPU is | DCGM exporter |
| `energy_mj` | numeric(20,0), mJ | The GPU's energy counter: all the energy it has used since its driver loaded. It only grows, and starts again from zero when the driver or the agent restarts | DCGM exporter. **Simulated** when `simulate_power` is on |
| `workload_class` | smallint | The class of the work on the GPU: `0` unspecified, `1` firm (it keeps its power), `2` flexible (it gives way first). NULL in a row from before this column, until the next report. The agent always reports `1` or `2` | The agent: the pod's label `wattplane.baaz.dev/class`, `2` for a GPU with no pod or a pod without the label |
| `pod_namespace` | text | The namespace of the pod using the GPU. NULL if no pod is | The agent: the DCGM exporter's `namespace` label |
| `pod_name` | text | The name of the pod using the GPU. NULL as above | The agent: the DCGM exporter's `pod` label |
| `limit_error` | text | What the driver said when it refused the last limit the agent tried to set on the GPU. NULL when the last set went through, or none was tried. Not in `gpu_samples` | The agent: NVML's answer to the set |

**Desired.** Written by `RecordDecisions`, from the site controller.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `desired_limit_mw` | bigint, mW | The limit the site controller last decided for the GPU. The inventory manager hands it to the agent in the answer to the next report. NULL until the controller decides one | Site controller |
| `desired_limit_set_at` | timestamptz | When the controller decided it | Site controller's clock |

A GPU follows the supply when `enforced_limit_mw` reaches `desired_limit_mw`.

## `supply_readings`

One row per tick of the site controller's loop, every 2 seconds by default: what the site could supply at that moment, summed over its inverters. Rows are only inserted. Written by `RecordSupplyReading`, from the site controller.

A tick whose read failed has `error` set and every number NULL.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The row's number. `decisions` and `inverter_readings` point at it | Postgres |
| `read_at` | timestamptz | When the controller read the inverters | Site controller's clock |
| `recorded_at` | timestamptz | When the row was stored. `gpu_samples` and `node_power_samples` are stamped by the same clock, and a report joins them to the readings on it | The inventory manager's clock |
| `error` | text | Why the read failed. NULL for a good reading | Site controller |
| `available_now_mw` | bigint, mW | The most power the site can supply right now: per inverter, solar power plus what the battery may discharge (nothing once it is down to its reserve), capped at the inverter's AC rating; then summed. This is the number limits are decided from | Worked out by the site controller from the inverter readings |
| `pv_mw` | bigint, mW | Solar power being produced, all inverters | Inverter |
| `battery_mw` | bigint, mW | Battery power, all inverters. Positive when discharging | Inverter |
| `load_mw` | bigint, mW | Power the site is drawing through the inverters | Inverter |
| `rated_ac_mw` | bigint, mW | The inverters' AC ratings, summed | Inverter |
| `max_discharge_mw` | bigint, mW | The most the batteries may discharge, summed | Inverter |
| `min_soc_pct` | double precision, % | The state of charge of the emptiest battery | Inverter |
| `max_reserve_pct` | double precision, % | The highest reserve any battery is set to keep | Inverter |
| `site_time` | timestamptz | The time at the site when the reading was taken, by the inverters' own clock. When a day is replayed faster than real time, this clock moves through the day while `read_at` and `recorded_at` stay on real time. It is the time of the first inverter, in the order of `inverters.addresses`, that reported one. NULL if no inverter reported a time | Inverter |
| `usable_wh` | double precision, Wh | Battery energy stored above the reserve and the reserve margin (`controller.reserve_margin`), summed over the inverters. NULL when the battery is not paced: when no `controller.battery_until` setting is stored, or a limit is held (`controller.hold_limit`) | Site controller, from the inverter readings |
| `battery_share_mw` | bigint, mW | The battery power the plan was allowed to count on: `usable_wh` spread over the hours left until `controller.battery_until`, never over less than half an hour, at most the inverters' discharge power, rounded down to 10 W. NULL as above | Site controller |
| `budget_mw` | bigint, mW | What the plan could hand out, before the `controller.margin` setting was taken off: `pv_mw` plus `battery_share_mw`, and at most `rated_ac_mw`. NULL as above | Site controller |
| `budget_rule` | text | How the budget was set, as a short stable word. `supply`: all the supply could give. `battery_paced`: the battery's share was held down to make it last. `night_saving`: the batteries held less than the coming night needs, so part of the sun was left for them or the night's share was cut. `held`: one limit was held on every GPU. `outside`: a budget from outside was lower than what the site's own supply allowed, and `budget_mw` is that budget; or a held limit gave way to a budget from outside ([settings.md](settings.md#holding-one-limit)), and `budget_mw` is the lower of that budget and the site's own figure. `outside_missing`: a budget from outside is required (`controller.outside_budget_required`) and none was in force, so every GPU went to its safe limit. NULL as above, and never NULL under `outside` | Site controller |
| `night_need_wh` | double precision, Wh | The energy the batteries should hold for the night the plan was looking at: the fleet's lowest draw over the hours the night still has to cover, plus `controller.night_allowance`, and at most 90% of what the batteries hold when full. NULL unless `controller.ready_by` is stored and the battery is paced | Site controller |
| `outside_budget_id` | bigint | The [budget from outside](outside-budget.md) that was in force when the reading was taken: `outside_budgets.id`. Set whichever number won, the site's own or the budget's. NULL with none in force, and if the budget's row has since been deleted | Site controller, from the cluster snapshot |
| `outside_budget_mw` | bigint, mW | That budget's watts, copied. NULL with none in force | Same |
| `other_load_mw` | bigint, mW | On a reading of a meter, at [a site on a grid connection](grid-site.md): the load that shares the connection with compute, summed over the meters, and never below zero. NULL on an inverter's reading and on a failed read. On a meter's reading `available_now_mw` is `connection_limit_mw` less this, never below zero, the solar and battery columns are zero, and the reading has no rows in `inverter_readings` | Meter |
| `connection_limit_mw` | bigint, mW | The connection's limit when the reading was taken: `site.connection_limit`. NULL on an inverter's reading, and on a meter's reading taken with no limit stored; `budget_rule` is then `connection_limit_missing` | Site controller, from the setting |

`site_time`, the four budget columns and the two of the budget from outside can be NULL in a good reading and set in a failed one: they are outside the rule that a failed read has every number NULL.

## `inverter_readings`

Each inverter's share of one supply reading: one row per inverter per good tick. A reading of a meter has none. Deleted with its supply reading. Written by `RecordSupplyReading`.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `supply_reading_id` | bigint | The supply reading it belongs to: `supply_readings.id` | The inventory manager |
| `position` | integer | The inverter's place in the controller's `inverters.addresses` list, from 0 | Site controller's config file |
| `inverter` | text | The address the controller reads it at, such as `10.0.0.9:502` | Site controller's config file |
| `read_at` | timestamptz | When this inverter was read | Site controller's clock |
| `battery_state` | smallint | What the battery is doing: `0` unknown, `1` off, `2` empty, `3` discharging, `4` charging, `5` full, `6` holding, `7` testing | Inverter: SunSpec storage model |
| `pv_mw` | bigint, mW | Solar power being produced | Inverter |
| `battery_mw` | bigint, mW | Battery power. Positive when discharging | Inverter |
| `load_mw` | bigint, mW | Power drawn through the inverter | Inverter |
| `soc_pct` | double precision, % | The battery's state of charge | Inverter |
| `reserve_pct` | double precision, % | The charge the battery is set to keep back | Inverter |
| `rated_ac_mw` | bigint, mW | The inverter's AC rating | Inverter: nameplate |
| `capacity_wh` | double precision, Wh | The battery's capacity | Inverter: nameplate |
| `max_charge_mw` | bigint, mW | The most the battery may charge at | Inverter |
| `max_discharge_mw` | bigint, mW | The most the battery may discharge at | Inverter |
| `site_time` | timestamptz | The time on this inverter's own clock when it was read: SunSpec model 160 `Tms` of input 1. NULL if it reported none | Inverter |

## `decisions`

The audit record: one row for every change of one GPU's wanted limit, with why. Rows are only inserted, never changed. Written by `RecordDecisions`, from the site controller, in the same transaction that sets `gpus.desired_limit_mw`.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The row's number | Postgres |
| `decided_at` | timestamptz | When the controller decided | Site controller's clock |
| `recorded_at` | timestamptz | When the row was stored | Postgres clock |
| `gpu_uuid` | text | The GPU: `gpus.uuid` | Site controller |
| `cluster` | text | The cluster of the node the GPU was in. Copied, so the record still reads correctly if the GPU moves | Site controller |
| `node_name` | text | The node the GPU was in. Copied, as above | Site controller |
| `old_limit_mw` | bigint, mW | The limit wanted before. `0` for a GPU's first decision | Site controller |
| `new_limit_mw` | bigint, mW | The limit wanted now | Site controller |
| `reason` | text | A short stable word. `supply_follow`: the supply was shared among the GPUs. `supply_max`: there was more than the GPUs can use. `supply_floor`: there was less than their lowest limits need. `supply_stale`: supply readings stopped, so the GPU went to its safe limit. `held`: one limit is held on every GPU. `idle_release` and `idle_wake`: the GPU gave up its power while idle, or got it back. `outside_budget`: the limit was decided under a budget from outside that was lower than the site's own, or that a held limit gave way to. `outside_budget_missing`: a budget from outside is required and none was in force, so the GPU went to its safe limit | Site controller |
| `available_site_mw` | bigint, mW | The supply the decision was computed from, after the `controller.margin` setting was taken off | Site controller |
| `stale` | boolean | True when it was a fallback because supply readings stopped | Site controller |
| `supply_reading_id` | bigint | The supply reading that caused it: `supply_readings.id`. NULL if there was none, or if the reading has since been deleted | Site controller |
| `workload_class` | smallint | The GPU's workload class when the decision was made: `0` unspecified, `1` firm, `2` flexible. Copied, so the record still reads correctly after the GPU's work changes. NULL in a row from before this column, and for a GPU that had no sample | Site controller: the class in the snapshot the decision was made from. If it names none, `gpus.workload_class` at that moment |

## `gpu_samples`

The history of GPU samples: one row per GPU per report of its node, where `gpus` keeps only the latest. Rows are only inserted. Read through `ListSamples`, newest first by `recorded_at`. Every `ReportSamples` call appends its samples. A sample of a GPU the node does not have is not stored.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The row's number | Postgres |
| `gpu_uuid` | text | The GPU: `gpus.uuid` | The agent |
| `node_id` | bigint | The node the GPU was on: `nodes.id` | The report |
| `sampled_at` | timestamptz | When the agent took the sample, by the node's clock | The agent |
| `recorded_at` | timestamptz | When the row was stored. Indexed, alone and with `gpu_uuid`. The same clock as `supply_readings.recorded_at`, so the two tables join on it: a sample happened at the `site_time` of the supply reading stored nearest to it | The inventory manager's clock |
| `power_draw_mw` | bigint, mW | What the GPU drew | As `gpus.power_draw_mw` |
| `enforced_limit_mw` | bigint, mW | The power limit the GPU was enforcing | As `gpus.enforced_limit_mw` |
| `desired_limit_mw` | bigint, mW | The limit wanted for the GPU at that moment. NULL if none had been decided | `gpus.desired_limit_mw` at that moment |
| `gpu_temp_c` | integer, °C | The GPU's temperature | As `gpus.gpu_temp_c` |
| `utilization_pct` | double precision, % | How busy the GPU was | As `gpus.utilization_pct` |
| `energy_mj` | numeric(20,0), mJ | The GPU's energy counter | As `gpus.energy_mj` |
| `workload_class` | smallint | The class of the work on the GPU: `0` unspecified, `1` firm, `2` flexible | As `gpus.workload_class` |
| `pod_namespace` | text | The namespace of the pod that was using the GPU. NULL if no pod was, and in rows stored before the column was added | As `gpus.pod_namespace` |
| `pod_name` | text | The name of that pod. NULL as above | As `gpus.pod_name` |

## `node_power_samples`

The history of node power: one row per BMC reading a report carried, where `nodes` keeps only the latest. Rows are only inserted. Read through `ListNodePower`, newest first by `recorded_at`. Every `ReportSamples` call that carries a BMC reading appends it, also when the agent has no newer reading than the one it sent before.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The row's number | Postgres |
| `node_id` | bigint | The node: `nodes.id` | The report |
| `read_at` | timestamptz | When the agent read the BMC, by the node's clock | The agent |
| `recorded_at` | timestamptz | When the row was stored. Indexed, alone and with `node_id`. The same clock as `supply_readings.recorded_at` | The inventory manager's clock |
| `base_power_mw` | bigint, mW | The power of everything on the node that is not a GPU | As `nodes.base_power_mw` |
| `total_power_mw` | bigint, mW | The power of the whole server as its BMC reported it | BMC |
| `source` | smallint | Where `base_power_mw` is from, as `nodes.base_power_source` | The agent |

## `recommendations`

For nodes in recommend mode: one row for each limit recommended for a GPU, for a person to apply and a console to list. A GPU has at most one pending row; older rows stay as history. Written by the inventory manager during `ReportSamples`, which creates a row when the wanted limit differs from the enforced one and resolves it later. `DismissRecommendation` sets `dismissed`.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The row's number | Postgres |
| `created_at` | timestamptz | When it was recommended | The inventory manager's clock |
| `gpu_uuid` | text | The GPU: `gpus.uuid` | The inventory manager |
| `cluster` | text | The cluster of the GPU's node. Copied | `nodes` |
| `node_name` | text | The GPU's node. Copied | `nodes` |
| `current_limit_mw` | bigint, mW | The limit the GPU was enforcing when the recommendation was made | `gpus.enforced_limit_mw` at that moment |
| `recommended_limit_mw` | bigint, mW | The limit to apply | `gpus.desired_limit_mw` at that moment |
| `reason` | text | Why, copied from the decision that set the limit | `decisions.reason` |
| `decision_id` | bigint | The decision that set the limit: `decisions.id`. NULL if it has been deleted | The inventory manager |
| `status` | text | `pending`: waiting for a person. `applied`: the GPU reported the recommended limit as enforced. `dismissed`: a person dismissed it. `superseded`: the wanted limit changed, the GPU was removed, or its node left recommend mode. `expired`: the site controller stopped renewing limits | The inventory manager; `dismissed` by a person |
| `resolved_at` | timestamptz | When it stopped being pending. NULL while pending | The inventory manager's clock |

## `settings`

One row per setting a person has stored, such as `agent.report_interval`. A setting with no row has its default. [Settings](settings.md) lists every key. Written by `UpdateSettings`.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `key` | text | The setting's name. The part before the dot is the program that uses it | A person |
| `value` | text | The value as written: a duration like `2s`, watts like `150`, a word like `autonomous`, or a time of day like `07:30`. The inventory manager checks it before storing it | A person |
| `updated_at` | timestamptz | When it was last changed | The inventory manager's clock |

## `running_settings`

One row per setting whose value a program reported it is running with: today the site controller's `controller.` settings. It is the value in force in that program, whether it came from `settings`, the program's config file or its built-in default. The web console shows it for a setting with no stored value ([console.md](console.md#settings)). Written by `ReportRunningSettings`, which the controller calls when it starts and when a value changes; each report replaces the rows of the one before, and a setting with no value in force, such as `controller.hold_limit` when no limit is held, has no row.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `key` | text | The setting's name, as in `settings` | The site controller |
| `value` | text | The value the program runs with, written as in `settings`. It can be one a person could not store, such as a poll interval below the lowest allowed, when the program's config file has it | The site controller |
| `reported_at` | timestamptz | When the program first reported this value: it does not move while the value stays the same | The inventory manager's clock |

## `sites`

One row per site of the console: a name, a type and its numbers, which are the settings whose key starts with `site.` ([console.md](console.md#sites)). All sites run on the same GPU servers, so at most one is open. Written by `CreateSite`, `OpenSite` and `DeleteSite`. `ListSites` makes the first row from the stored `site.` settings when the table is empty and such settings exist, so a site from before there were several is kept with its runs.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The site's number. `replay_runs.site_id` points at it | Postgres |
| `open` | boolean | Whether this is the open site. A unique index allows one row at most with `true` | `CreateSite` and `OpenSite`, which close the one that was open in the same transaction |
| `settings` | jsonb | The site's `site.` settings while it is not open, as `{"key": "value"}`. Empty for the open site: its settings are in [`settings`](#settings), where every service reads them. `OpenSite` moves the open site's settings into its row and this site's out of it | Console, from the New site and Site pages |
| `created_at` | timestamptz | When the site was made. The Sites page lists by it | The inventory manager's clock |

`DeleteSite` removes the row and, with it, every row of `replay_runs` that points at it; when the site was open its `site.` settings are removed too.

## `replay_runs`

One row per replay started from the console. Written by `CreateRun` when the console starts one and by `UpdateRun` when it ends and when the console has the fixed limits to compare it with. At most one row has the outcome `running`. Rows are kept: nothing removes them.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The run's number | Postgres |
| `site_id` | bigint | The site the run was replayed on: [`sites.id`](#sites), the site that was open when it started. Deleting the site removes the run. NULL only for a run stored before there were several sites, until `ListSites` gives it to the first site | The inventory manager, at `CreateRun` |
| `trace` | text | The trace's file name in the simulator's trace directory, or `saved:` and the id of a row of [`saved_traces`](#saved_traces). On a grid run: `no-other-load` for the day with nothing else on the connection, or the file name of [a recorded day of other load](grid-site.md#recorded-days-of-other-load) | Console, from the page |
| `title` | text | The trace's name as the page shows it, from its `# name` line | Console, from the simulator's `GET /traces` |
| `speed` | double precision | Site seconds per real second: 72, 144 or 288 | Console, from the page |
| `days` | integer | The site days the run replays | Console, from the trace's `# days` line, or 1 |
| `day_scale_pct` | double precision[] | Each day's share of the trace's sun, in percent. Empty plays every day as recorded | Console, from the trace's `# day_scale_pct` line |
| `rated_ac_w` | double precision, W | The inverters' rated AC output of the site that was replayed | Console, from the simulator's `GET /site` |
| `pv_peak_w` | double precision, W | The solar array's peak | Same |
| `battery_capacity_wh` | double precision, Wh | What the batteries hold when full | Same |
| `battery_reserve_pct` | double precision, % | The charge the batteries are not taken below | Same |
| `started_at` | timestamptz | When the run started, in real time | The inventory manager's clock, at `CreateRun` |
| `ended_at` | timestamptz | When it ended. NULL while it is going | The inventory manager's clock, at the `UpdateRun` that ends it |
| `first_site_time` | timestamptz | The site time of the run's first supply reading. NULL for a run that ended before one | Console, from the readings |
| `last_site_time` | timestamptz | The site time of its latest supply reading | Same |
| `outcome` | text | `running`, `finished` (every site hour was replayed), `stopped` (a person stopped it) or `failed` | Console |
| `failure` | text | Why a failed run failed, in words. Empty otherwise | Console |
| `settings_before` | jsonb | `controller.hold_limit`, `controller.battery_until` and `controller.ready_by` as they were stored before the run, as `{"key": "value"}`. An empty value means none was stored. They are stored again when the run ends | Console, from `ListSettings` |
| `settings_during` | jsonb | The same three as the run stored them | Console |
| `readings` | bigint | The good supply readings of the run. This and the columns below are NULL until the run has ended, and for a run that ended before its first reading | Console, worked out by `internal/report` from the run's rows |
| `dark_seconds` | double precision, s | The site time the site put out nothing because its batteries were at their reserve | Same |
| `gpu_energy_wh` | double precision, Wh | The energy the GPUs drew over the run, in site time | Same |
| `firm_energy_wh` | double precision, Wh | The part of it drawn by GPUs with firm work | Same |
| `flexible_energy_wh` | double precision, Wh | The part drawn by every other GPU | Same |
| `lowest_charge_pct` | double precision, % | The lowest charge of the batteries | Same |
| `lowest_charge_at` | timestamptz | The site time of that reading | Same |
| `budget_readings` | bigint | The readings that carry a budget | Same |
| `over_budget_readings` | bigint | Those where the site's load was above the budget | Same |
| `fleet_gpus` | integer | The number of GPUs the run was replayed on. This and the four columns below are NULL for a run stored before they existed | Console, from `ListNodes` when the run starts |
| `fleet_base_w` | double precision, W | What the servers draw without their GPUs, all together | Same |
| `gpu_min_w` | double precision, W | A GPU's lowest limit: the mean over the fleet | Same |
| `gpu_max_w` | double precision, W | A GPU's highest limit: the mean over the fleet | Same |
| `reserve_margin_pct` | double precision, points | The points of charge the controller's plan left above the reserve | Console, from the controller's `GET /status` when the run starts |
| `gpu_mode` | smallint | What the run was replayed on: 1 simulated GPUs, 2 real GPUs, 3 servers that reported real GPUs by the agent's test switch. Kept with the run: its result never takes it from the servers connected later. NULL for a run stored without a fleet | Console, from what the agents registered with, when the run starts |
| `gpu_models` | jsonb | Each GPU model of the fleet with its count, such as `[{"model": "NVIDIA L40S", "count": 8}]`. NULL for a run stored before the models were kept | Console, from `ListNodes` when the run starts |
| `full_power` | jsonb | What every GPU held at its highest limit gives for the run's days, by the simulator's model: `{"found": true, "limit_w", "hours", "dark_seconds", "gpu_energy_wh", "lowest_charge_pct"}`. NULL until the console has asked, after the run reached its end | Console, from the simulator's `POST /hold` |
| `best_fixed` | jsonb | The same for the best fixed limit: the highest one that keeps the site up. `{"found": false, "reason": "..."}` when no limit of the GPUs' range does | Same |
| `budget_from_s` | integer, s | The time of day from which the run applies a [budget from outside](console.md#an-external-cap), in seconds since midnight on the trace's clock. This and the two columns below are NULL for a run with none | Console, from the page |
| `budget_to_s` | integer, s | The time of day at which that budget ends, after `budget_from_s` in the same day | Same |
| `budget_mw` | bigint, mW | The budget the run hands in on each of its days | Same |
| `site_kind` | text | The kind of site the run was replayed on: `solar_battery` or `grid`. A run stored before the column existed is `solar_battery` | Console, from `site.kind` when the run starts |
| `connection_limit_w` | double precision, W | For a run on [a grid connection](grid-site.md): the connection limit it was replayed with. NULL for a solar run, and for a grid run started with no limit stored. A grid run has 0 in the four solar sizes above | Console, from `site.connection_limit` |
| `other_load_peak_w` | double precision, W | The other load's peak the run was replayed with. 0 for a solar run | Console, from `site.other_load_peak` |
| `limit_readings` | bigint | The meter's readings of the run taken with a connection limit. This and the five columns below are NULL for a solar run, and until a grid run has ended | Console, worked out by `internal/report` from the run's rows |
| `over_limit_readings` | bigint | Those where the other load, the servers' base power and the limits the GPUs enforced came to more than the limit | Same |
| `longest_over_seconds` | double precision, s | The site time of the longest run of such readings in a row. 0 with none | Same |
| `overshoots` | bigint | The stretches of readings in a row that were over the limit: the overshoots the Results page counts. This and the two columns below are NULL for a solar run, for a run stored before they existed, and until the run has ended | Same |
| `longest_over_wall_seconds` | double precision, s | The longest overshoot in seconds on the wall clock, not in site time: how fast the site came back under its limit is the same on a real site as in a replay. The Results page says "Limit held" when it is 10 s or less | Same |
| `over_wall_seconds` | double precision, s | All overshoots together, in seconds on the wall clock | Same |
| `spare_energy_wh` | double precision, Wh | The connection limit less the other load, over the run: what compute could have used | Same |
| `compute_energy_wh` | double precision, Wh | What the GPUs and the servers' base power drew | Same |
| `other_energy_wh` | double precision, Wh | What the other load drew | Same |
| `site_place` | text | Where the GPUs were, as the site was set up when the run started: `rack`, `room`, `venue`, `shared` or `solar_battery` ([console.md](console.md#site-types)). Empty for a run stored before the column existed: the console then shows the place that matches `site_kind`. An EV charging site is `shared`. Only the console's wording goes by it | Console, from `site.place` when the run starts |

## `saved_traces`

One row per day a person brought on the console's "Upload your own data" page ([console.md](console.md#upload-your-own-data)): a day of sun on a solar site, a day of charger load on an EV charging site. The days are not kept by site: every site of the same type lists them. Written by `SaveTrace`; rows are kept, nothing removes them. The console reads a row's content once and sends it to the simulator's `POST /replay` and `POST /hold` as `trace_content`.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The saved day's number. The pages and `replay_runs.trace` name it `saved:` and this number | Postgres |
| `name` | text | The name of the file it came from, up to 120 characters | Console, from the upload |
| `content` | text | A trace file: `# source`, `# name`, `# region: Your data`, `# kind: recorded`, `# date`, `# clock`, `# step_seconds` and `# peak_mw` lines, then `t_seconds,pv_fraction` rows, each reading divided by the site's solar peak. A day of charger load has `# use`, `# peak_w` and `# days: 1` lines and `t_seconds,load_fraction` rows, each reading divided by the site's charger peak when the file was saved (by the day's highest in a file saved before that rule). At most 3 MiB | Console, from the file's first full day |
| `saved_at` | timestamptz | When it was saved | Inventory manager's clock |

## `outside_budgets`

One row for every [budget from outside](outside-budget.md) received: what a system outside WattPlane said all of compute may use, and until when. Written by `SetBudget`. A row is changed only to note that it was cleared (`ClearBudget`) and when it was first met. The budget in force is the newest row, while it has not ended and was not cleared: an older row never comes back into force.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | bigint | The budget's number. `supply_readings.outside_budget_id` points at it | Postgres |
| `received_at` | timestamptz | When the inventory manager received it | The inventory manager's clock |
| `budget_mw` | bigint, mW | What compute may use: every server's base power plus its GPUs. Zero or more | The caller of `SetBudget` |
| `valid_until` | timestamptz | When it ends: the caller's `valid_until`, or `received_at` plus its `valid_for`. At most 24 hours after `received_at` | The caller, or worked out by the inventory manager |
| `source` | text | Who sent it, in the sender's words. Empty if it did not say | The caller |
| `cleared_at` | timestamptz | When `ClearBudget` ended it. NULL if it was not cleared | The inventory manager's clock |
| `first_met_at` | timestamptz | When the nodes' base power plus the limits the GPUs enforce was first at or under it while it was in force. NULL if that has not happened. Looked at when it is received, after every agent's report and when the status is asked for | The inventory manager's clock |

The budget token is not in the database: it is `$WATTPLANE_BUDGET_TOKEN` of the inventory manager.

## `site_tokens`

The site's token, which every node agent sends with each call; the inventory manager takes an `AgentService` call whose token's SHA-256 is here. Written by `EnsureSiteToken` when the console makes the first site, or the first time it shows the install command; nothing replaces or removes the row, and deleting a site keeps it. The console's sites all run on the same GPU servers, so there is one token and at most one row.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | smallint | Always 1 | Postgres |
| `nonce` | text | What the console made the token from, with `$WATTPLANE_CONSOLE_TOKEN_KEY`. Not secret without the key | Console, at random |
| `token_hash` | bytea | The SHA-256 of the token, 32 bytes. The token itself is not kept | Console |
| `created_at` | timestamptz | When it was stored | Inventory manager's clock |

## `control_state`

Always exactly one row: the site controller's heartbeat.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `id` | boolean | Always `true`. It only exists to keep the table at one row | Postgres |
| `controller_seen_at` | timestamptz | When the site controller last recorded a supply reading. Limits stay in force only while this keeps moving: once it is older than the `inventory.limits_valid_for` setting, agents bring their GPUs down to the safe limit. NULL until the controller's first tick | The inventory manager's clock, at every `RecordSupplyReading` |

## `schema_migrations`

The inventory manager's own bookkeeping: one row per schema file under `internal/inventorymanager/postgres/migrations/` that has been applied. It applies the missing ones at start.

| Column | Type | What it is | Where it comes from |
|---|---|---|---|
| `version` | integer | The number at the start of the file name | The file name |
| `name` | text | The file name | The file name |
| `applied_at` | timestamptz | When it was applied | Postgres clock |
