# Settings

Every setting of a site is stored in Postgres, in the `settings` table, behind the inventory manager's `SettingsService`. A console can list them, with their descriptions, ranges and defaults, and change them. Until the console exists, `wattplane-ctl` does the same from a terminal.

A change needs no restart. The inventory manager applies its own settings at once. It sends the node agents their settings with every answer to a report, and the site controller its settings with every cluster snapshot, so both follow within one of their intervals, about 2 seconds.

## The settings

| Key | Default | What it does |
|---|---|---|
| `agent.report_interval` | the inventory manager's `report_interval` (2s) | How often each node agent reads its GPUs and reports them. A new limit reaches a GPU within this time. Keep the [DCGM exporter's own interval](node-agent.md#the-exporters-own-interval) at or below it |
| `agent.rediscover_interval` | the agent's `rediscover_interval` (30s) | How often each agent looks for a change in its node labels and GPUs |
| `agent.call_timeout` | the agent's own (5s) | How long an agent waits for one call to the inventory manager or to its GPU backend |
| `agent.base_power_poll_interval` | 10s | How often each agent that reads its server's BMC asks it for the server's power, from which the node's base power is worked out |
| `agent.limit_mode` | the agent's `limit_mode` (`recommend`) | `autonomous`: agents set limits on the GPUs. `recommend`: they only record them for a person to apply. An agent with no way to set limits stays in recommend mode |
| `gpu.safe_limit` | 0 | The limit, in watts, every GPU falls to when the supply cannot be seen or the site controller stops. It is fitted into the range each GPU accepts. 0 means each GPU model's own safe limit, from the table in `internal/gpu/dcgm/profiles.yaml` |
| `inventory.node_stale_after` | the inventory manager's `node_stale_after` (5s) | How long after its last report a node counts as stale |
| `inventory.limits_valid_for` | the inventory manager's `limits_valid_for` (15s) | How long limits stay in force after the site controller's last tick. After that every GPU falls to its safe limit |
| `controller.poll_interval` | the controller's `poll_interval` (2s) | How often the site controller reads the inverters and decides limits |
| `controller.supply_stale_after` | the controller's `supply_stale_after` (15s) | How long after the last good inverter reading the supply counts as stale. The controller then moves every GPU to its safe limit |
| `controller.inverter_timeout` | the controller's `inverters.timeout` (3s) | How long the controller waits for one inverter request |
| `controller.raise_cooldown` | the controller's `raise_cooldown` (2s) | The least time between two raises of one GPU's limit. Limits are lowered at once |
| `controller.margin` | the controller's `margin_watts` (0) | Watts held back from what the site can supply before it is shared among the GPUs |
| `controller.min_raise` | the controller's `min_raise_watts` (5) | The smallest raise of a GPU's limit worth making, in watts |
| `controller.battery_until` | none | A time of day on the site's clock, in the time zone of the controller's `site.time_zone`: the time from which the sun alone carries the fleet's full draw, with every GPU at its maximum. With a value stored the controller paces the battery, see below. With none, the battery's whole discharge power counts as available until the reserve |
| `controller.reserve_margin` | the controller's `reserve_margin_pct` (0) | Points of charge, from 0 to 30, that the plan leaves in the batteries above their reserve when it paces them. See [the reserve margin](#the-reserve-margin) |
| `controller.hold_limit` | none | One limit, in watts, held on every GPU whatever the supply is, fitted into the range each GPU accepts. For comparing a fixed limit with limits that follow the supply, see below. With none, limits follow the supply |

Durations are written like `2s`, `500ms` or `1m30s`. Powers are watts as a number, like `150`. A time of day is hours and minutes on a 24-hour clock, like `07:30`. A percentage, or a number of points of charge, is a number, like `10` or `2.5`.

The defaults named above are keys of each program's config file; see [Configuration](configuration.md).

## Pacing the battery

With no `controller.battery_until` stored, the plan counts the battery's whole discharge power as available until the reserve, then nothing. Over a night the GPUs would run flat out, empty the battery and lose power hours before the sun is back.

The time to store is the one from which the sun alone carries the fleet's full draw, not its lowest draw. With the earlier time, the battery's share would end while the sun is still weak, and the limits would drop at sunrise before they rise.

With a time stored, on every tick the controller works out a budget and hands the plan that in place of what the inverters can supply now:

1. Usable energy: for each inverter, capacity × (charge − reserve − margin) ÷ 100, not below zero; summed. The margin is [the reserve margin](#the-reserve-margin), 0 unless it is set.
2. Hours left: from the reading's `site_time` to the next time the site's clock shows `controller.battery_until`, and never less than 0.5. A reading with no `site_time` counts from real time.
3. Battery share: the usable energy ÷ the hours left, at most the inverters' total discharge power, rounded down to a multiple of 10 W.
4. Budget: the PV plus the battery share, at most the inverters' total AC rating.

The `controller.margin` setting still comes off the budget. The four numbers are stored with the supply reading: `usable_wh`, `battery_share_mw`, `budget_mw` and `budget_rule`, which is `battery_paced` when the share is below the discharge power and `supply` when it is all of it. Decisions made under `battery_paced` carry that word as their reason. The controller's `/status` shows the budget of its last reading.

The budget of a reading is worked out before that tick reads the settings, so a change of `controller.battery_until` paces, or stops pacing, from the tick after the one that reads it.

### The reserve margin

The plan above aims to end the night exactly at the batteries' reserve. Two things make that too fine. A battery's charge reading is an estimate. And the plan counts the energy in the battery as energy for the GPUs, while an inverter and a battery lose some of it on the way.

`controller.reserve_margin` is a number of points of charge, from 0 to 30, that the plan leaves in each battery above its reserve. The usable energy becomes capacity × (charge − reserve − margin) ÷ 100, not below zero, and nothing else in the plan changes. With a 32,000 Wh battery, a margin of 10 lowers the usable energy by 3,200 Wh, 10% of the capacity. With no value stored, the margin is `reserve_margin_pct` of the controller's config file, which is 0 unless set. Like the other numbers of the budget, a changed margin takes effect on the tick after the one that reads it.

The budget is not corrected for the losses. The controller works a new plan out on every reading, from the charge as it is, so a battery that drains faster than planned gets a smaller share on the next tick. What the plan cannot see comes out of the margin.

One thing follows from that. Near the end of the night the usable energy can reach zero a little before `controller.battery_until`. The budget then falls below the fleet's lowest draw, which no limit can follow: every GPU sits at its lowest limit, the report counts those readings as over budget, and the battery draws on the margin until the sun is up. The margin has to be large enough to carry that.

On the kind cluster the simulated site has [losses](mock-and-query.md#losses) and the controller's `reserve_margin_pct` is 10. Both are working values, until a power engineer has reviewed the model.

## Firm and flexible

There is no setting for this: it is how the plan hands out whatever it has, the supply or the paced budget. Each GPU has the class of the work on it, `firm` or `flexible`, from a label on its pod ([node-agent.md](node-agent.md#workload-class)). What is left of the supply after the nodes' base power is handed out in four steps:

1. Every GPU gets its lowest limit.
2. What is left goes to the firm GPUs, up to their highest limit, each in proportion to the room between its lowest and highest limit.
3. What is still left goes to the flexible GPUs, by the same rule.
4. Every limit is rounded down to a whole watt, so the limits together never pass what was handed out.

On the kind cluster, with 500 W of base power and four firm and four flexible GPUs of 100 W to 350 W:

| Handed out | Firm GPUs | Flexible GPUs |
|---|---|---|
| 3,300 W or more | 350 W | 350 W |
| 2,900 W | 350 W | 250 W |
| 2,300 W | 350 W | 100 W |
| 2,010 W | 277 W | 100 W |
| 1,300 W or less | 100 W | 100 W |

So a flexible GPU is above its lowest limit only while every firm GPU is at its highest. That also holds on the way up: a limit is raised no more often than `controller.raise_cooldown` allows, and while a firm GPU is still waiting below its highest limit, no flexible GPU is raised.

Each decision carries the class its GPU had (`decisions.workload_class`). The controller's `/status` adds each class up under `classes`: the number of GPUs, the limits last decided and the draw.

```json
"classes": {
  "firm":     {"gpus": 4, "limit_mw": 1400000, "draw_mw": 1400000},
  "flexible": {"gpus": 4, "limit_mw": 1000000, "draw_mw": 1000000}
}
```

A held limit and the safe limit of a supply that cannot be seen are one value for every GPU, whatever its class.

## Holding one limit

While `controller.hold_limit` is stored, the controller decides that limit for every GPU of a live node, fitted into the GPU's range, with the reason `held`. It does not look at the supply to do so, and it wins over `controller.battery_until`. The supply is still read and stored on every tick; the reading's `budget_rule` is `held`, and `usable_wh`, `battery_share_mw` and `budget_mw` are NULL, because nothing was handed out.

This is for the comparison runs of the demo: the same day with every GPU at one fixed limit. A site held at a limit its supply cannot carry runs its battery down to the reserve and goes dark.

Two things stay as they are. A supply that cannot be seen for `controller.supply_stale_after` still sends every GPU to its safe limit, with the reason `supply_stale`. And, as with the budget, a change of `controller.hold_limit` takes effect on the tick after the one that reads it.

## The config file and stored values

A program's config file is what it starts with. A stored value takes its place for as long as it is stored, on every agent and on the controller. Removing the stored value brings the file's value back.

`ListSettings` says for each setting whether the default is applied by the inventory manager itself or is each program's own config file (`default_from_flag`). For the second kind the listed default is the key's default; a program whose config file has another value uses that value until a value is stored.

## Values that must fit together

`UpdateSettings` stores all the changes of one call or none. It turns down a value outside its range, and a set of values that do not fit together:

- `inventory.node_stale_after` must be longer than `agent.report_interval`, or every node would count as stale between two reports.
- `inventory.limits_valid_for` must be longer than `agent.report_interval` and than `controller.poll_interval`, or limits would run out between two renewals and GPUs would drop to their safe limit again and again.

To change two such settings, send both in one call.

## From a terminal

```sh
wattplane-ctl settings                        # list every setting
wattplane-ctl set gpu.safe_limit=150          # store a value
wattplane-ctl set agent.report_interval=1s inventory.node_stale_after=3s
wattplane-ctl set gpu.safe_limit=             # remove the stored value
```

`-inventory` or `$WATTPLANE_INVENTORY` names the inventory manager; the default is `localhost:9090`. On the kind cluster:

```sh
kubectl -n wattplane exec deploy/wattplane-inventory-manager -- wattplane-ctl settings
```

## Not settings yet

- The agent's registration retry times are keys of its config file, `register_retry` and `register_retry_max`, not stored settings. An agent retries when it cannot reach the inventory manager, which is where stored settings come from.
- The power limits each GPU model accepts, and each model's own safe limit, are the table in the repository. `gpu.safe_limit` is one value for the whole site.
- Things that say where a program runs or what it connects to are not settings: addresses, the cluster and node name, the NVML library, the BMC's address and credentials. They are in each program's [config file](configuration.md), and passwords in Secrets.
- A node's base power is not a setting: it is read from the server's BMC.
