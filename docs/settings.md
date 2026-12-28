# Settings

The numbers of the kind cluster on this page are those of the `l40s` fleet: `make kind-up FLEET=l40s`.

Every setting of a site is stored in Postgres, in the `settings` table, behind the inventory manager's `SettingsService`. A console can list them, with their descriptions, ranges and defaults, and change them. Until the console exists, `wattplane-ctl` does the same from a terminal.

A change needs no restart. The inventory manager applies its own settings at once. It sends the node agents their settings with every answer to a report, and the site controller its settings with every cluster snapshot, so both follow within one of their intervals, about 2 seconds.

## The settings

| Key | Default | What it does |
|---|---|---|
| `agent.report_interval` | the inventory manager's `report_interval` (2s) | How often each node agent reads its GPUs and reports them. A new limit reaches a GPU within this time. Keep the [DCGM exporter's own interval](node-agent.md#the-exporters-own-interval) at or below it |
| `agent.rediscover_interval` | the agent's `rediscover_interval` (30s) | How often each agent looks for a change in its node labels and GPUs |
| `agent.call_timeout` | the agent's own (5s) | How long an agent waits for one call to the inventory manager or to its GPU backend |
| `agent.base_power_poll_interval` | 10s | How often each agent that reads its server's BMC asks it for the server's power, from which the node's base power is worked out |
| `agent.limit_mode` | the agent's `limit_mode` (`recommend`) | `autonomous`: agents set limits on the GPUs. `recommend`: they only record them for a person to apply. `restore`: each agent sets every GPU to its default limit, once, and after that acts as in `recommend`; see [node-agent.md](node-agent.md#putting-limits-back). An agent with no way to set limits stays in recommend mode. On real GPUs the console stores it: "Set limits" stores `autonomous`, "Stop setting limits" stores `recommend` or `restore`, and after a restore the console stores `recommend` once every GPU is back at its default ([console.md](console.md#limits-on-real-gpus)) |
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
| `controller.ready_by` | none | A time of day on the site's clock: the time by which the batteries should hold the energy for the coming night. With a value stored the day has a rule too, see [Ready for the night](#ready-for-the-night). It does nothing without `controller.battery_until`, and must be at least an hour later on the clock than it |
| `controller.night_allowance` | the controller's `night_allowance_pct` (0) | Extra energy counted for the night, in percent from 0 to 50, for what is lost between the batteries and the servers. Used with `controller.ready_by` |
| `controller.reserve_margin` | the controller's `reserve_margin_pct` (0) | Points of charge, from 0 to 30, that the plan leaves in the batteries above their reserve when it paces them. See [the reserve margin](#the-reserve-margin) |
| `controller.idle_release` | the controller's `idle_release` (`off`) | `off` or `on`: whether idle GPUs give up their power. `off` shares the power by class only. See [Idle GPUs](#idle-gpus) |
| `controller.idle_below` | the controller's `idle_below_pct` (5) | A GPU whose use is below this, in percent from 0 to 100, is idle |
| `controller.idle_after` | the controller's `idle_after` (5m) | How long a GPU must stay idle before it gives up its power, on the controller's own clock, like `controller.raise_cooldown`. A GPU that no pod uses gives it up at once |
| `controller.outside_budget_required` | the controller's `outside_budget_required` (`off`) | `off` or `on`: whether the site runs only under a [budget from outside](outside-budget.md). `on`: while none is in force, every GPU goes to its safe limit. `off`: with none, limits follow the site's own supply |
| `controller.hold_limit` | none | One limit, in watts, held on every GPU whatever the site's supply is, fitted into the range each GPU accepts. For comparing a fixed limit with limits that follow the supply, see below. It gives way to a budget from outside it does not fit under. With none, limits follow the supply |
| `site.name` | none | The site's name, from 1 to 60 characters on one line. See [the site](#the-site) |
| `site.pv_peak` | none | The most the solar panels make in full sun, in watts, above 0 |
| `site.rated_ac` | none | The inverter's rating, in watts, above 0: the most power the site can deliver at one time |
| `site.battery_capacity` | none | What the battery holds when full, in watt-hours, above 0 |
| `site.battery_reserve` | none | The share of the battery kept back and never used, in percent from 0 to 50 |
| `site.battery_max_discharge` | none | The most power the battery gives at one time, in watts, above 0. Read on [a real solar site](#a-real-solar-site) only: a simulated site's battery says its own |
| `site.kind` | none, which reads as `solar_battery` | The site's power source: `solar_battery`, solar panels and a battery behind an inverter, or `grid`, [a grid connection](grid-site.md) with a limit that compute shares with another load. The console goes by it. The site controller does not read it: it goes by the device it reads, an inverter or a meter |
| `site.connection_limit` | none | The limit of a grid connection, in watts, above 0: the most the GPUs, the servers and everything else on the connection may draw together. On a meter's reading the controller hands out this less what the meter measures. With none stored and a meter read, every GPU goes to its safe limit. See [A grid connection](#a-grid-connection) |
| `site.other_load_peak` | 0 | The most the other load on a grid connection draws, in watts, 0 or more. A replay scales [a recorded day of other load](grid-site.md#recorded-days-of-other-load) to it. 0 means nothing else is on the connection. The console stores it from "Charger peak (kW)" of an EV charging site |
| `site.place` | none | Where the GPUs are: `rack`, `room`, `venue`, `shared` or `solar_battery`. The console's EV charging site is `shared`. The console reads it, and on a real site the site controller does too. See [The place](#the-place) |
| `site.source` | none, which reads as `simulation` | Whether the site is simulated or real: `simulation` or `live`. New site stores it with the site, and nothing changes it afterwards: `UpdateSettings` refuses the key. See [A real site](#a-real-site) |
| `site.breaker_amps` | none | For a room or a venue: the breaker's rating in amps, above 0 |
| `site.voltage` | none | For a room or a venue: the supply's voltage in volts, above 0. Between phases for a three-phase supply |
| `site.supply` | none | For a room or a venue: `single_phase` or `three_phase` |
| `site.breaker_share` | 80 | For a room or a venue: the share of the breaker's rating to use, in percent from 1 to 100 |

Durations are written like `2s`, `500ms` or `1m30s`. Amps and volts are plain numbers, like `16` or `230`. Powers are watts as a number, like `150`. A time of day is hours and minutes on a 24-hour clock, like `07:30`. A percentage, or a number of points of charge, is a number, like `10` or `2.5`. An energy is watt-hours as a number, like `32000`. A name is text with no line break and no space at either end.

The defaults named above are keys of each program's config file; see [Configuration](configuration.md).

## The site

The `site.` settings are the site as the web console shows it: its name, the kind of its power source and that source's sizes. A solar and battery site has four sizes; [a grid connection](#a-grid-connection) has `site.kind`, `site.connection_limit` and `site.other_load_peak`. They are the settings of the console's open site: the console stores them from its New site and Site pages, keeps the `site.` settings of every other site with that site, and puts them back here when the site is opened. It sends the four sizes with every replay and every calculated fixed limit it asks the simulator for ([console.md](console.md#sites)). No other program reads the name and the four solar sizes: the controller reads the sizes from the inverters, as it would at a real site. The connection limit is the one size the controller is sent, because a meter cannot report it. None has a default; with no site the console's Sites page offers to make one, and with no size stored the simulator's configured one is used.

## Pacing the battery

With no `controller.battery_until` stored, the plan counts the battery's whole discharge power as available until the reserve, then nothing. Over a night the GPUs would run flat out, empty the battery and lose power hours before the sun is back.

The time to store is the one from which the sun alone carries the fleet's full draw, not its lowest draw. With the earlier time, the battery's share would end while the sun is still weak, and the limits would drop at sunrise before they rise.

With a time stored, on every tick the controller works out a budget and hands the plan that in place of what the inverters can supply now:

1. Usable energy: for each inverter, capacity × (charge − reserve − margin) ÷ 100, not below zero; summed. The margin is [the reserve margin](#the-reserve-margin), 0 unless it is set.
2. Hours left: from the reading's `site_time` to the next time the site's clock shows `controller.battery_until`, and never less than 0.5. A reading with no `site_time` counts from real time.
3. Battery share: the usable energy ÷ the hours left, at most the inverters' total discharge power, rounded down to a multiple of 10 W.
4. Budget: the PV plus the battery share, at most the inverters' total AC rating.

That plan is for the night only. By day it hands the GPUs all the sun, and the batteries get what is left over. [Ready for the night](#ready-for-the-night) gives the day a rule.

The `controller.margin` setting still comes off the budget. The four numbers are stored with the supply reading: `usable_wh`, `battery_share_mw`, `budget_mw` and `budget_rule`, which is `battery_paced` when the share is below the discharge power and `supply` when it is all of it. Decisions made under `battery_paced` carry that word as their reason. The controller's `/status` shows the budget of its last reading.

The budget of a reading is worked out before that tick reads the settings, so a change of `controller.battery_until` paces, or stops pacing, from the tick after the one that reads it.

### The reserve margin

The plan above aims to end the night exactly at the batteries' reserve. Two things make that too fine. A battery's charge reading is an estimate. And the plan counts the energy in the battery as energy for the GPUs, while an inverter and a battery lose some of it on the way.

`controller.reserve_margin` is a number of points of charge, from 0 to 30, that the plan leaves in each battery above its reserve. The usable energy becomes capacity × (charge − reserve − margin) ÷ 100, not below zero, and nothing else in the plan changes. With a 32,000 Wh battery, a margin of 10 lowers the usable energy by 3,200 Wh, 10% of the capacity. With no value stored, the margin is `reserve_margin_pct` of the controller's config file, which is 0 unless set. Like the other numbers of the budget, a changed margin takes effect on the tick after the one that reads it.

The budget is not corrected for the losses. The controller works a new plan out on every reading, from the charge as it is, so a battery that drains faster than planned gets a smaller share on the next tick. What the plan cannot see comes out of the margin.

One thing follows from that. Near the end of the night the usable energy can reach zero a little before `controller.battery_until`. The budget then falls below the fleet's lowest draw, which no limit can follow: every GPU sits at its lowest limit, the report counts those readings as over budget, and the battery draws on the margin until the sun is up. The margin has to be large enough to carry that. With `controller.ready_by` stored the budget is never below the lowest draw, so no reading is over it ([Ready for the night](#ready-for-the-night)).

On the kind cluster the simulated site has [losses](mock-and-query.md#losses) and the controller's `reserve_margin_pct` is 10. Both are working values, until a power engineer has reviewed the model.

## Ready for the night

Pacing alone plans the battery for the night. By day the GPUs get all the sun, and the batteries get what is left over. On a very sunny day that still fills them. On an ordinary day it does not: the batteries start the night part full, and the site goes dark before morning.

`controller.ready_by` is the time of day by which the batteries should hold the energy for the coming night. The value to store is two hours before the sun stops carrying the fleet's full draw on a clear day; `hack/demo/solartrace convert` prints it for a recorded day. It needs `controller.battery_until`, and the inventory manager refuses a value that is not at least an hour later on the clock than that.

With both times stored, every tick's budget is worked out from four numbers:

- **Lowest draw**: every live node's base power plus the lowest limit of every GPU on a live node. The fleet is the one the tick before read.
- **Usable energy**: as in pacing, with [the reserve margin](#the-reserve-margin) taken off.
- **Full usable energy**: the same sum with every charge at 100%.
- **Night need**: the lowest draw × the hours the night still has to cover × (1 + `controller.night_allowance` ÷ 100), and never more than 90% of the full usable energy.

1. **By day**, while the site's clock is at or after `controller.battery_until` and before `controller.ready_by`. The night has to cover the hours from `ready_by` to the next `battery_until`. The budget is the PV + (usable energy − night need) ÷ the hours to `ready_by`, never counted as less than 0.25. That second term is at most the inverters' discharge power, and above zero it is rounded down to a multiple of 10 W. While the batteries hold less than the night needs it is below zero: that much of the sun is left for the batteries. A term below zero is phased in over the first hour after `battery_until`: it counts for nothing at `battery_until`, for half after 30 minutes and in full from an hour on. The night ends with its energy spent, so the day starts with its largest shortfall while the sun is still low, and all of it at once would send GPUs the night's last half hour had raised down to their lowest limit until the sun had risen past it. What is not saved in that hour is spread over the hours that follow, because the term is worked out again on every reading.
2. **From `ready_by` to `battery_until`.** The night has to cover the hours left to `battery_until`, as pacing counts them. If the usable energy is at or above the night need, the budget is what pacing gives. If it is below, the budget is the PV + usable energy ÷ hours left − (night need − usable energy) ÷ 0.25.
3. Either way the budget is at least the lowest draw and at most the inverters' AC rating.

With a lowest draw of 1,300 W, `battery_until` 07:30, `ready_by` 14:30, an allowance of 10, and one 32 kWh battery with a reserve of 10 and a margin of 10, the full usable energy is 25.6 kWh, and by day the night need is 1,300 × 17 × 1.1 = 24.31 kWh, held to 23.04 kWh:

| Site time | Usable energy | PV | Budget | Rule |
|---|---|---|---|---|
| 10:30 | 11.04 kWh | 5,000 W | 2,000 W | `night_saving` |
| 10:30 | 11.04 kWh | 3,000 W | 1,300 W | `night_saving` |
| 10:30 | 25.04 kWh | 2,000 W | 2,500 W | `battery_paced` |
| 15:30 | 22.00 kWh | 4,000 W | 1,855 W | `night_saving` |
| 18:00 | 18.00 kWh | 0 W | 1,300 W | `night_saving` |
| 18:00 | 20.00 kWh | 0 W | 1,480 W | `battery_paced` |

The reading's `budget_rule` is `night_saving` on every tick where the usable energy is below the night need. On the other ticks it is what it was: `battery_paced` when the battery's part of the budget is below the inverters' discharge power, `supply` otherwise. Decisions made under `night_saving` carry that word as their reason. The night need is stored with the reading as `night_need_wh` whenever `controller.ready_by` is stored, and `battery_share_mw` is 0 where the battery's part is below zero.

Because the budget is never below the lowest draw, a reading is no longer over its budget at the end of a night whose usable energy ran out early ([the reserve margin](#the-reserve-margin)).

`controller.margin` still comes off the budget, `controller.hold_limit` still wins over the site's own rules ([what wins](#holding-one-limit)), and a changed `controller.ready_by` takes effect a tick later, as `controller.battery_until` does. With no `controller.ready_by` stored, nothing of this applies: every budget is what pacing gives.

One thing to expect: at `battery_until`, after a night that drained the batteries, the day starts well short of the night need. The GPUs are held at or near their lowest limits through the morning, and come up as the batteries fill.

Not part of this rule: switching servers off when the batteries cannot carry even the lowest draw, smoothing the sun's short dips before they reach the GPUs, and any weather forecast.

On the kind cluster the controller's `night_allowance_pct` is 10, a working value. `make demo` stores `controller.ready_by=14:30` for its run that follows the supply, and `make demo-days` replays three days with it and without it ([demo.md](demo.md#three-days-in-a-row)).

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

## Idle GPUs

The plan shares the site's power by class: firm GPUs first, then flexible ones ([Firm and flexible](#firm-and-flexible)). By class alone it does not look at whether a GPU does any work, so a GPU that sits idle keeps a high limit. That limit is power the site holds for it and nobody uses, while a busy GPU next to it is held down.

With `controller.idle_release` set to `on`, idle GPUs give that power up:

1. A GPU is **idle** while its use is below `controller.idle_below`. The controller remembers, in memory, when each GPU's use was last at or above it. After a restart every GPU counts as busy from the first tick.
2. A GPU is **released** once it has been idle for `controller.idle_after`. A GPU that no pod uses and that is idle is released at once.
3. A released GPU gets its lowest limit and takes no part in the sharing. The pool that is left is shared as before, firm first, among the others. A released firm GPU does not count as a firm GPU still to be raised, so it does not hold the flexible GPUs down.
4. The moment a released GPU's use is at or above the threshold again, it is busy, and rejoins the sharing with its class on that tick.

**What this does and does not do.** An idle GPU draws its idle power whatever its limit is, so lowering its limit saves no energy on that GPU. The gain is that the power held for it goes to GPUs that are working: more work from the same site power.

**Power moves in two steps, so the site is never overdrawn.** A GPU with a high limit can draw all of it at once, the moment its work starts. So a limit is lowered first, and the power it frees is handed out only when the lower limit is in force on the GPU:

- When a GPU is released, its limit comes down on that tick. While it still enforces more than its lowest limit, no other GPU is raised unless the limits the GPUs enforce now, by their latest samples, leave room in the pool.
- When a released GPU wakes, the others' limits come down on that tick. The woken GPU stays at its lowest limit, where it cannot draw more than that, until the enforced limits leave room for its new one. With agents that report every 2 seconds that is a tick or two.
- Turning `controller.idle_release` off gives released GPUs their share back in the same two steps.

A decision that lowers a GPU because it is idle carries the reason `idle_release`, and one that raises a GPU after it wakes carries `idle_wake`, also while the battery is paced. The controller logs each release and each wake, and its `/status` lists the idle GPUs under `idle_gpus` (each with `idle_since` and `released`) and the GPUs waiting to be raised under `waking_gpus`.

Nothing else changes. A supply that cannot be seen still sends every GPU to its safe limit, released or not. A held limit (`controller.hold_limit`) is one limit on every GPU: idle GPUs keep it. `controller.battery_until`, `controller.ready_by` and the night rule work as before: the fleet's lowest draw and the night's need still count every GPU.

In recommend mode the agents set no limit, so a released GPU's lower limit is never in force and the raises that wait for it are not recommended until a person applies it.

The console's GPUs page shows each GPU's use and whether it is working, idle or released, a replay's log says when a GPU is released and when it wakes, and the Replay page has a switch that stores `controller.idle_release` for one run ([console.md](console.md#replaying-a-day)). `make demo-usage` runs the same three days with the setting off and on and sets the two side by side ([demo.md](demo.md#idle-gpus-give-up-their-power)).

`controller.idle_after` counts on the controller's clock, and a replay plays a day in minutes. So for a replay the console stores `controller.idle_after` as 30 minutes of site time at the replay's speed (12.5 s when a day takes 10 minutes), never less than two controller ticks, and puts back what was stored when the run ends or is stopped.

## A grid connection

A site whose power comes through a grid connection has a meter in place of an inverter, and `site.connection_limit` in place of the sun and the battery ([grid-site.md](grid-site.md)). On a meter's reading the controller hands out the connection limit less the other load the meter measures, never less than zero. The reading's `budget_rule` is `supply`. The battery's settings, `controller.battery_until`, `controller.ready_by`, `controller.night_allowance` and `controller.reserve_margin`, do nothing on such a reading; every other setting works as on a solar site, a [budget from outside](#a-budget-from-outside) and a [held limit](#holding-one-limit) among them.

While the controller reads a meter and no `site.connection_limit` is stored, every GPU goes to its safe limit: the reading's rule and the decisions' reason are `connection_limit_missing`. The controller logs it once.

The controller is sent the connection limit whenever one is stored and uses it only on a meter's reading. `site.kind` tells the console which figures to ask for and which replay to start; a solar site with a connection limit stored behaves as one with none.

## A real site

A site with `site.source` `live` is a real site ([console.md](console.md#a-real-site)): the site controller follows the site's power as it is now, in place of the simulator. A site with none stored, or `simulation`, is a simulated site, as every site was before the setting existed.

An install has one real site, and the inventory manager keeps it the open one:

| Call | While a real site exists |
|---|---|
| `SiteService.CreateSite` | Refused |
| `SiteService.OpenSite` of another site | Refused |
| `RunService.CreateRun` | Refused: a real site has no replays |
| `SiteService.CreateSite` with the source `live`, and `SiteService.DeleteSite` of the real site | Refused while limits are being set on real GPUs: `agent.limit_mode` is stored as `autonomous` and a server reports real power |

Each refusal is `FAILED_PRECONDITION`.

On a real site the controller goes by `site.place`, which is sent to it only then. A change of the source takes effect one tick later, as every stored setting does. The tick that learns of it has already read the old source: it stores no reading and plans nothing, and the last good reading of the old source is dropped, so the site is stale until its own source gives a reading. A real site so never goes on with a reading of the simulator, and a simulated one never with a real site's.

A controller that has just started knows none of this yet, so its first tick only asks the inventory manager for the stored settings: it reads no supply, stores no reading and plans nothing, and `source` in `GET /status` is `none`. The first reading is taken one tick later, from the source the stored settings name. So a real site never follows the simulator, not for one tick after a restart, and a simulated site starts one tick later than the controller does. While the inventory manager does not answer, the controller stays in that state and tries again on each tick.

| `site.place` | What the controller reads | `source` in `GET /status` |
|---|---|---|
| `rack`, `room`, `venue` | Nothing: the limit is fixed. Every reading is one of a meter with no other load, so the GPUs get `site.connection_limit` | `fixed` |
| `solar_battery` | evcc's `GET /api/state`. See [A real solar site](#a-real-solar-site) | `evcc` |
| `shared` | Nothing: an EV charging site is a simulated site only ([live.md](live.md#the-site-types)). The read fails with `site_type_unknown`, with or without `evcc.url`, and every GPU goes to its safe limit. The console never stores such a site | `none` |
| Anything else | The read fails with `site_type_unknown` | `none` |

On a simulated site `source` is `simulator`.

### A real solar site

On a real site of the place `solar_battery` the controller reads the inverter and the battery through [evcc](https://evcc.io) ([evcc.md](evcc.md)): one `GET <evcc.url>/api/state` a tick ([configuration.md](configuration.md#site-controller)). It reads nothing else of evcc and sets nothing there. The checks run against evcc 0.321.1.

| From evcc's state | The reading's |
|---|---|
| `pvPower`, in watts | Solar power |
| `battery.power`, in watts, above 0 when the battery gives power | Battery power |
| `battery.soc`, in percent | Charge |
| `battery.devices[].capacity`, in kWh, added up | The battery's size, when every battery has one. `battery.capacity` is never read: with a battery of no size it counts the batteries |
| `interval`, in seconds | How often evcc refreshes |

The load is the solar power plus the battery power, and never below 0. evcc's `homePower` and `minSoc` are not read. The rest a person types, on New site or the Site page: `site.rated_ac`, `site.battery_max_discharge`, `site.battery_reserve`, and `site.battery_capacity` when evcc gives no size. A size from evcc wins over a stored one.

A read fails, and `last_read_error` in `GET /status` begins, with one of these words. After `controller.supply_stale_after` without a good reading every GPU goes to its safe limit.

| Word | When |
|---|---|
| `evcc_not_set` | The controller has no `evcc.url` |
| `evcc_unreachable` | evcc does not answer in `evcc.timeout`, answers with something other than its state, or its state has no `interval`, no battery power or no charge |
| `evcc_device_failed` | evcc's state has a `fatal` list: it could not start a device |
| `evcc_no_solar` | The state has no `pvPower` |
| `evcc_no_battery` | The state's `battery` is null |
| `evcc_interval` | evcc refreshes less often than `controller.supply_stale_after`: every reading would be too old |
| `evcc_stale` | Solar power is 0 or below and battery power is 0 or below. A site with no grid that is running has one of them above 0, and an inverter that stopped answering evcc reads like this: evcc keeps answering, with both at 0 |
| `number_missing` | A number a person types is not stored. The word is followed by the setting's key, such as `number_missing: site.battery_max_discharge` |

`GET /status` has `last_read_at`, when the last good reading was taken, and `evcc`: `url_set`, `ok`, `read_at`, `word`, `error`, and what evcc last said, `interval_seconds`, `device_failed`, `has_solar`, `has_battery`, `pv_w`, `battery_w`, `soc_pct` and `capacity_wh`. The controller asks evcc on every tick with an `evcc.url`, whatever the open site is, so that the console's New site can show what a real solar site would read.

## The place

`site.place` goes with the console's site type ([console.md](console.md#site-types)). New site offers five types: a data center rack (`rack`), a room or closet (`room`), a temporary venue (`venue`), an EV charging site (`shared`) and Solar + battery (`solar_battery`). The console stores the place with the site kind that goes with it: `rack`, `room`, `venue` and `shared` are on a grid connection (`site.kind=grid`), and `solar_battery` is a solar and battery site. With none stored a solar site is shown as `solar_battery` and a grid site as `shared`.

For a room or a venue the console also stores what the person typed, `site.breaker_amps`, `site.voltage`, `site.supply` and `site.breaker_share`, and the limit that comes out of them as `site.connection_limit`: amps times volts times the share on one phase, and 1.732 times the volts between phases times the amps times the share on three. The four are kept so that the form opens with them again. Nothing works the limit out a second time: a value changed with `wattplane-ctl set site.breaker_amps=...` does not change `site.connection_limit`; save the form on the Site page for that.

None of the five is sent to the site controller or read by it. The controller goes by the device it reads and by `site.connection_limit`, as before.

## A budget from outside

A system outside WattPlane can hand it a power budget with an end time, through the inventory manager's `BudgetService`. The controller then plans with the lower of that budget and the site's own, whichever rule set the site's own. [outside-budget.md](outside-budget.md) has the calls, the token and what is recorded.

The budget itself is not a setting: it comes and ends by itself. The one setting is `controller.outside_budget_required`. With it `on` and no budget in force, the controller decides the safe limit for every GPU of a live node, with the reason `outside_budget_missing`, and the reading's `budget_rule` is `outside_missing`. A budget that arrives lifts that on the next tick. A change of the setting takes effect on the tick after the one that reads it, like the others.

## Holding one limit

While `controller.hold_limit` is stored, the controller decides that limit for every GPU of a live node, fitted into the GPU's range, with the reason `held`. It does not look at the supply to do so, and it wins over the site's own rules: `controller.battery_until`, `controller.ready_by` and the supply itself. The supply is still read and stored on every tick; the reading's `budget_rule` is `held`, and `usable_wh`, `battery_share_mw` and `budget_mw` are NULL, because nothing was handed out.

This is for running the same day with every GPU at one fixed limit. The demo's comparison runs use it, and so does the console: "Fixed cap" under the Replay page's Options stores it for one replay and removes it when the replay ends ([console.md](console.md#a-fixed-cap)). A site held at a limit its supply cannot carry runs its battery down to the reserve and goes dark. On a grid connection nothing is lowered when the chargers rise, so a held limit that does not fit at charger peak takes the site over its limit.

A held limit gives way to a [budget from outside](outside-budget.md) that it does not fit under. While a limit is held and a budget is in force, the controller adds up the base power of every live node and the held limit of every GPU, each fitted into the GPU's range. If that total is at or under the budget less `controller.margin`, the limit is held as always. If it is over, the hold is set aside for that tick: the normal plan runs under the budget, the reading's `budget_rule` is `outside` and the decisions' reason is `outside_budget`. The normal plan takes the lower of the budget and the site's own figure, so the limits then follow the supply too where that is lower. The hold comes back on the tick the budget has ended or the held total fits again. The controller logs each change once.

What wins, highest first:

1. a supply that cannot be seen: every GPU goes to its safe limit;
2. a budget from outside that is required and missing (`controller.outside_budget_required`): the same;
3. a budget from outside;
4. a held limit;
5. the site's own rules.

A supply that cannot be seen for `controller.supply_stale_after` sends every GPU to its safe limit, with the reason `supply_stale`. And, as with the site's own budget, a change of `controller.hold_limit` takes effect on the tick after the one that reads it.

## The config file and stored values

A program's config file is what it starts with. A stored value takes its place for as long as it is stored, on every agent and on the controller. Removing the stored value brings the file's value back.

`ListSettings` says for each setting whether the default is applied by the inventory manager itself or is each program's own config file (`default_from_flag`). For the second kind the listed default is the key's default; a program whose config file has another value uses that value until a value is stored.

The site controller reports the values it is running with (`ControlService.ReportRunningSettings`, when it starts and when one changes), and `ListSettings` gives them back as `running_value`, with `running_reported_at`. For the settings the inventory manager applies itself, `running_value` is the stored value or the default, and `default_from_config` says that the default is one from its own config file and not the one built in. The agents' own settings have no `running_value` yet. The web console shows all of it on Settings, read-only ([console.md](console.md#settings)).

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

`wattplane-ctl budget set`, `budget clear` and `budget status` hand in, end and show a [budget from outside](outside-budget.md#setting-a-budget).

`-inventory` or `$WATTPLANE_INVENTORY` names the inventory manager; the default is `localhost:9090`. On the kind cluster:

```sh
kubectl -n wattplane exec deploy/wattplane-inventory-manager -- wattplane-ctl settings
```

## Not settings yet

- The agent's registration retry times are keys of its config file, `register_retry` and `register_retry_max`, not stored settings. An agent retries when it cannot reach the inventory manager, which is where stored settings come from.
- The power limits each GPU model accepts, and each model's own safe limit, are the table in the repository. `gpu.safe_limit` is one value for the whole site.
- Things that say where a program runs or what it connects to are not settings: addresses, the cluster and node name, the NVML library, the BMC's address and credentials. They are in each program's [config file](configuration.md), and passwords in Secrets.
- A node's base power is not a setting: it is read from the server's BMC.
