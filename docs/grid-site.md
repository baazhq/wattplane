# A site on a grid connection

The numbers of the kind cluster on this page are those of the `l40s` fleet: `make kind-up FLEET=l40s`.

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
| `site.other_load_peak` | The most the other load draws, in watts, 0 or more. 0 by default: nothing else is on the connection. A replay scales [a recorded day of other load](#recorded-days-of-other-load) to it |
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

An EV charging site is a simulated site only. On a real site ([live.md](live.md)) the site controller goes by `site.place`, not by what a device says it is: a rack, a room and a venue have a fixed limit and nothing is read, and a real site of the place `shared` fails its read with `site_type_unknown` ([settings.md](settings.md#a-real-site)).

The console calls a site on a shared grid connection an "EV charging site": New site asks for its name, "Grid connection (kW)" and "Charger peak (kW)", and stores `site.kind=grid`, `site.place=shared`, `site.connection_limit` and `site.other_load_peak` ([console.md](console.md#site-types)). Its Replay page lists the recorded days of the apartment garage and the charging station, each with its caption, its licence and a link to its source; the office building's days are not listed there. Its Results page counts overshoots, the stretches of readings over the limit, in seconds on the wall clock, and says "Limit held" when each was back under within 10 seconds ([console.md](console.md#results)). New site offers a rack, a room and a venue too. Nothing else draws on them, so such a site replays one day with no other load, under the rack's power or the breaker.

## On the simulator

`wattplane-sim` plays a grid site when a replay is started with `"kind": "grid"`. It then serves a meter, SunSpec model 203, in place of the inverter and the battery, and `GET /state` says the kind, the connection limit, the other load and what is left for compute ([mock-and-query.md](mock-and-query.md#a-grid-connection)). With no trace the day it plays has nothing else on the connection: the other load is 0 W from start to end. With a trace of other load it plays [a recorded day](#recorded-days-of-other-load).

## Recorded days of other load

A shared connection carries something else besides the GPUs. A recorded day of that other load is a second kind of trace file, which the simulator's meter plays: its header line is `t_seconds,load_fraction`, and each row is one reading of the source as a fraction of the source's peak, from 0 to 1. A grid replay multiplies it by `site.other_load_peak`, so the same day can stand for a load of any size. A solar replay refuses such a file and a grid replay refuses a solar one. [The sample charging site, number by number](charging-site-numbers.md) works one such day through by hand: the busiest day of the apartment garage on the default cluster's site.

The rules these files are made by:

- **Recorded data only.** Every row is one reading of its source, or the sum of the source's readings of that moment. Nothing is worked out between two readings: the file keeps the source's own step in `step_seconds`, and the simulator holds each value until the next row. An hourly source has 24 rows a day.
- **No filled gaps.** A day with a gap in its source is unfit and is never written.
- **The peak** the fractions are of is the 99.9th percentile of the source's whole series, in `# peak_w`. A reading above it is written as 1, and the file's `# note` says how many of its rows are.
- **Named source.** `# source` names the dataset and its licence, `# source_url` its page, `# use` what the load is.

`hack/demo/loadtrace` makes them, one converter per source ([mock-and-query.md](mock-and-query.md#recorded-days-of-other-load)). For each source it writes three runs, each chosen by a rule in the code: the typical weekday (the weekday whose energy is the median of all fit weekdays), the busiest day (the fit day with the most energy) and the typical week (seven fit days from a Monday whose energy is the median of all such weeks).

| File | Use | Step | What it is |
|---|---|---|---|
| `load-charging-station-2023-06-26-typical-weekday.csv` | fast charging | 1 min | Monday 26 June 2023 |
| `load-charging-station-2022-10-13-busiest-day.csv` | fast charging | 1 min | Thursday 13 October 2022 |
| `load-charging-station-2023-06-19-typical-week.csv` | fast charging | 1 min | 19 to 25 June 2023 |
| `load-apartment-garage-2019-06-07-typical-weekday.csv` | apartment garage | 1 hour | Friday 7 June 2019 |
| `load-apartment-garage-2019-10-08-busiest-day.csv` | apartment garage | 1 hour | Tuesday 8 October 2019 |
| `load-apartment-garage-2019-06-03-typical-week.csv` | apartment garage | 1 hour | 3 to 9 June 2019 |
| `load-office-2017-07-10-typical-weekday.csv` | office building | 1 hour | Monday 10 July 2017 |
| `load-office-2016-12-13-busiest-day.csv` | office building | 1 hour | Tuesday 13 December 2016 |
| `load-office-2016-05-30-typical-week.csv` | office building | 1 hour | 30 May to 5 June 2016 |

[third-party.md](third-party.md#recorded-days-of-other-load) has the sources and their licences.

- **The apartment garage.** The smart meter of one garage of apartment buildings in Norway, in kWh for each hour, from 2 January 2019 to 1 February 2020 (`Dataset 5_AMS data from garage Bl2.csv`, column `AMS_kWh`; the file's synthetic columns are never read). 389 of its 396 days are fit: the first and the last day are not whole, three days have readings the file writes as `NA`, which are not filled, and the two days the clocks change on are left out. The peak is 24 kW; the highest hour is 28.95 kWh. The busiest day, 8 October 2019, has 223 kWh and 17.00 kWh in its highest hour; the typical weekday has 62 kWh. `make demo-grid-days` replays its typical weekday.

What each source's file shows and does not say, found in the data:

- **The charging station.** The workbook has a row for every minute, with power only while a vehicle charges, so a minute with no power is no gap in the file. On a day with charging it is taken as a minute with no vehicle, 0 W. But 229 of the workbook's 450 days have no charging at all, in stretches of up to 69 days: the workbook cannot tell a day with no vehicle from a day that was not recorded. So a day is fit only if it has charging and so have the day before and the day after: 183 days. The dataset does not state its time zone. Its clock steps back an hour on 30 October 2022 and forward an hour on 26 March 2023, the days the clocks change in Switzerland, so the times are Swiss local time; the two days are unfit. The two plugs together reach 252.5 kW in the workbook, above the station's stated 172.5 kW; the peak is the 99.9th percentile, 165,984 W.
- **The office building.** The raw readings of one office of 7,838 m², of the 11 offices in the dataset with a reading for every hour of both years, none zero and none repeated for more than six hours: the one of median floor area. The files do not state the clock. The building's morning rise is at the same hour in January and July, the hour from 02:00 is split in two halves on the day the clocks go forward, and one hour holds two on the day they go back: the times are local time, and those four days hold values that are not readings as they stand, so they are unfit. The files do not state the unit either; the dataset's paper gives kWh, so an hour's reading is taken as that many kW on average. Only `peak_w` depends on it.

## The demo

```sh
make demo-grid    # about 15 minutes and the time of make demo; brings the cluster up first if it is not
```

[demo.md](demo.md#a-site-on-a-grid-connection) lists its checks.

```sh
make demo-grid-days    # about 15 minutes; a recorded day of other load on a shared connection
```

It replays the typical weekday of apartment charging, scaled to a peak of 4,000 W, on a connection of 6,000 W, and checks that the GPUs come back under what is left within 15 seconds of real time when the other load rises, that each spell over the limit is listed with its length, that flexible GPUs are lowered before firm ones, that limits rise when the other load falls, and that a budget from outside still wins when it is lower ([demo.md](demo.md#a-recorded-day-of-other-load)).

## Not built yet

- Limits in layers for a rack: row, hall, site. Heat as a limit.
- A real meter. The reader takes SunSpec model 203 as the simulator serves it; no meter at a site has been read.
