# A site on a grid connection

WattPlane's first site has solar panels and a battery behind an inverter. This page is about the second kind of site: one whose power comes through a grid connection with a limit, shared with whatever else is on that connection. The site has a meter in place of an inverter, and one number in place of the sun and the battery: the most the GPUs, the servers and everything else on the connection may draw together.

A solar site behaves exactly as before. With no `site.kind` stored a site is a solar and battery site, and nothing on this page applies to it.

## What WattPlane does

On every tick the site controller reads the meter, which says what the other load on the connection draws. What is left for compute is the connection limit less the other load, and never less than zero:

```
left for compute = connection limit - other load
```

That number takes the place of what an inverter could supply. From there on the plan is the one every site has: the servers' base power comes off first, firm GPUs get their highest limit before flexible ones get more than their lowest, and idle GPUs give up their power where `controller.idle_release` is on ([settings.md](settings.md#firm-and-flexible)). The rules of the battery do not apply: nothing is paced, `controller.battery_until`, `controller.ready_by` and `controller.reserve_margin` do nothing, and the reading's rule is `supply`.

A [budget from outside](outside-budget.md) works as on a solar site: the lowest number wins. With a connection limit of 3,000 W and a budget of 2,000 W, compute gets 2,000 W while the budget is in force and what the connection leaves after it.

WattPlane changes GPU power limits and nothing else. It switches nothing off and it does not control the other load.

### A meter and no connection limit

A meter's reading says what the other load draws. It does not say what the connection may carry: that is `site.connection_limit`, which a person stores. While the controller reads a meter and no limit is stored, it cannot tell what is left for compute, so every GPU goes to its safe limit. The decisions carry the reason `connection_limit_missing` and the reading the rule of the same name. The controller's log says why once, when it starts and again only after a limit was stored and removed, and its `/status` has `connection_limit_missing: true`. The console's Overview shows a line that says so and where to set the limit.

### Which kind a site is

The controller does not read `site.kind`. It goes by the device it reads: an inverter or a meter (SunSpec model 203). The setting is for the console, which asks for the figures of the kind and starts replays of it. The connection limit is sent to the controller whenever one is stored, and used only on a meter's reading: a solar site with a limit stored behaves as one with none.

## Settings

| Setting | What it is |
|---|---|
| `site.kind` | `solar_battery` or `grid`. With none stored, `solar_battery` |
| `site.connection_limit` | The connection's limit in watts, above 0. None by default |
| `site.other_load_peak` | The most the other load draws, in watts, 0 or more. 0 by default: nothing else is on the connection. A replay scales a recorded day of other load to it; the day that exists today has none |
| `site.place` and the four of a breaker | Where the GPUs are, and for a room or a venue what the limit was worked out from. For the console only: [settings.md](settings.md#the-place) |

All three are in the table of [settings.md](settings.md#the-settings) and change without a restart. From a terminal:

```sh
wattplane-ctl set site.kind=grid site.connection_limit=3000
```

## What is stored

Every reading of a meter stores two more numbers: `other_load_mw`, what the meter measured, and `connection_limit_mw`, the limit at that moment, NULL when none was stored. `available_now_mw` is the one less the other. The solar and battery columns of such a reading are zero, and it has no rows in `inverter_readings`. [database.md](database.md#supply_readings) has the columns.

A meter that reports the other load below zero, a site that feeds in, is read as 0 W: WattPlane never hands out more than the connection limit.

## The report

`wattplane-ctl report` on a run of a grid site leaves out the dark time and the lowest charge, which such a site does not have, and adds:

```
connection limit                    3,000 W
readings over the connection limit  3          of 6 with a limit
  over from 2000-03-20 10:00        120.0 min  2 readings, at most 350 W over
  over from 2000-03-20 13:00        0.0 min    1 reading, at most 400 W over
other load, kWh                     9.70
spare energy, kWh                   5.30  the connection limit less the other load
compute used, kWh                   4.15  78.3% of the spare energy
```

These are the numbers of a short run made up for the tests, in which the site goes over its limit twice.

| Number | How it is worked out |
|---|---|
| Readings over the connection limit | Of the meter's readings taken with a limit stored: those where the other load, the servers' base power and the limits the GPUs enforced came to more than the limit. Nothing is left out or smoothed: a single reading over the limit counts |
| The spells | Under that line, one row for each run of such readings in a row: when it started, how long it lasted (to the next reading that was not over), how many readings, and the most it was over by |
| Readings with no connection limit | Printed when there were any: the readings on which every GPU was at its safe limit for want of a limit |
| Other load | What the meter measured, times the site time to the next reading |
| Spare energy | The connection limit less the other load, never below zero, over the same time: what compute could have used |
| Compute used | What the GPUs drew plus the servers' base power, and its share of the spare energy |

The HTML report has the same numbers under "The connection", and its chart shows the other load and compute stacked under a line at the connection limit, in place of the sun and the battery. [report.md](report.md#a-run-on-a-grid-connection) has the rest.

## In the console

"Create your site" and Settings ask where the GPUs are: a rack, a room, a venue and a shared connection are all on a grid connection, and each is asked for what a person there knows, the power for the rack, the breaker, or the connection limit ([console.md](console.md#where-are-your-gpus)). Whatever was asked, what is stored for the controller is `site.kind=grid` and `site.connection_limit`. Changing the place keeps the past runs, and every run is labelled with the place it was replayed on. [console.md](console.md#a-site-on-a-grid-connection) has the pages.

## On the simulator

`wattplane-sim` plays a grid site when a replay is started with `"kind": "grid"`. It then serves a meter, SunSpec model 203, in place of the inverter and the battery, and `GET /state` says the kind, the connection limit, the other load and what is left for compute ([mock-and-query.md](mock-and-query.md#a-grid-connection)). The day it plays has nothing else on the connection: the other load is 0 W from start to end. Recorded days of other load come with a later step.

## The demo

```sh
make demo-grid    # about 15 minutes and the time of make demo; brings the cluster up first if it is not
```

[demo.md](demo.md#a-site-on-a-grid-connection) lists its checks.

## Not built yet

- Recorded days of other load: today a replay plays a connection with nothing else on it.
- Limits in layers for a rack: row, hall, site. Heat as a limit.
- A real meter. The reader takes SunSpec model 203 as the simulator serves it; no meter at a site has been read.
