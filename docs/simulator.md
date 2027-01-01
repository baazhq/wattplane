# Simulator

This page is a reference for `wattplane-sim` and `wattplane-query`, for a person who runs replays from a terminal or wants to know what a simulated site is made of.

The simulator is the power side of every simulated site: it plays the inverter and the battery of a Solar + battery site, or the meter of an EV charging site, from a recorded day. The site controller reads it as it would read a device, over Modbus TCP in the SunSpec layout. No real site reads it: a real site follows its own power ([live.md](live.md)).

The GPUs are never the simulator's business. On a replay, what the servers and GPUs draw is read from the inventory manager, simulated GPUs or real ones.

## What it serves

`wattplane-sim -config sim.yaml` ([configuration.md](configuration.md#simulator)) serves one of two things:

- **A scenario**: a frozen moment of a small Solar + battery site, with every register worked out ahead of time. It is what the site controller reads between replays.
- **A replay**: a recorded day played forward, with a battery that fills and drains and a load that is what the fleet draws at that moment.

The simulator is read-only for the site controller: it refuses every write.

## Scenarios

| Scenario | What it is |
|---|---|
| `night_discharge` | No sun. The battery carries the load |
| `morning_charging` | The sun covers the load, and the rest charges the battery |
| `midday_surplus` | Strong sun, with power to spare |
| `battery_full_curtailed` | The battery is full, and the inverter holds the panels back to the load |
| `cloud_dip` | A cloud. The battery covers the gap |
| `evening` | The sun is almost gone |
| `near_reserve` | Night, 3 points above the reserve |
| `at_reserve` | The battery is at its reserve and the inverter has stopped its output |

```sh
curl -s localhost:8020/scenarios                # every scenario, with the current one marked
curl -X POST localhost:8020/scenario/cloud_dip  # switch
wattplane-ctl scenario cloud_dip                # the same
```

## Replaying a day over its API

The console starts every replay through these routes, on port 8020. Answers are JSON. A request that cannot be done answers `{"error": "..."}` and changes nothing.

| Route | Does |
|---|---|
| `GET /state` | With a replay running: the site's time, the hours done, the sun, the charge, the battery's power, the load, whether the site is down (`dark`), the speed, and the day file's name and source. With none: the scenario served |
| `GET /traces` | Every day file by name, with its `#` lines and the facts of its days: the hours at full output, the first and last output, the highest reading |
| `GET /traces/{name}/series?points=288` | The day's readings averaged into that many equal parts |
| `GET /site` | The site the simulator was configured with |
| `POST /replay` | Starts a replay, or starts it again |
| `POST /replay/stop` | Ends the replay and serves the scenario `midday_surplus` again |
| `POST /hold` | Works out what one fixed cap would have done. It starts no replay |

`POST /replay` takes a JSON body:

```json
{
  "trace": "aemo-solar-2019-09-07.csv",
  "speed": 144,
  "start": "14:00",
  "site": {"rated_ac_w": 50000, "pv_peak_w": 120000, "battery": {"capacity_wh": 320000, "reserve_pct": 10}}
}
```

| Key | What it is |
|---|---|
| `trace` | The name of a day file in the simulator's directory. A name, never a path |
| `trace_content`, `trace_name` | In place of `trace`: the content of a day file, and the name `GET /state` gives it |
| `speed` | Seconds of site time for each second of real time. 144 plays a day in 10 minutes |
| `start` | The time of day the replay starts at, on the day file's clock |
| `day_scale_pct` | For a run of several days: the sun of each day, in percent of the day file |
| `site` | The site's sizes, in place of the configured ones. With another inverter size, the battery's charge and discharge power and the inverter's own use are resized with it |
| `kind` | `solar_battery`, also when left out, or `grid` |

### The model of a Solar + battery site

The simulator steps every 250 ms of real time. In each step:

1. The sun is the day file's reading times the site's solar size.
2. The load is what the servers and GPUs draw, read from the inventory manager once a second.
3. If the sun gives more than the load, the rest charges the battery, up to its charge power and up to full. Sun the battery cannot take is not produced, the way an inverter holds its panels back.
4. If the sun gives less, the battery makes up the difference, up to its discharge power and down to the reserve.
5. If the load still cannot be met, the site is down: the output is zero and the sun charges the battery. It stays down until the charge is `restart_margin_pct` above the reserve.

**The losses are chosen values.** Three keys of `replay.site` put losses into the model: `inverter_efficiency_pct`, 95 as installed, `own_use_w`, 60 W, and `battery.round_trip_efficiency_pct`, 96. They are chosen, not measured on any equipment. With an efficiency of 95% and an own use of 60 W, a load of 1,000 W takes 1,000 ÷ 0.95 + 60 = 1,112.6 W into the inverter. The battery's loss is split evenly between charging and discharging. The site controller does not correct its plan for these losses: the reserve margin carries them ([settings.md](settings.md#the-reserve-margin)).

### An EV charging site

`POST /replay` with `"kind": "grid"` plays a site on a grid connection:

```json
{"kind": "grid", "trace": "load-apartment-garage-2019-10-08-busiest-day.csv", "speed": 144,
 "site": {"connection_limit_w": 40000, "other_load_peak_w": 24000}}
```

The simulator then serves a meter, SunSpec model 203, whose power is the charger load: each reading of the day file times `site.other_load_peak_w`. It holds each reading until the next one and works nothing out between two. With no `trace` it plays a day on which nothing else draws on the connection, which is what a rack, a room or a venue replays. `GET /state` has `kind: "grid"`, the charger load as `other_load_w` and what is left as `left_for_compute_w`. A day of solar output is refused here, and a day of charger load by a Solar + battery replay.

### The best fixed cap

`POST /hold` takes the keys of `POST /replay`, with the number of GPUs (`gpus`), what the servers draw without them (`base_w`), and either `limit_w`, the cap to hold, or `min_w`, `max_w` and `margin_pct` to find the best one. It plays the same model with every GPU drawing the cap for the whole run, and answers with the downtime (`dark_hours`), the GPU energy and the lowest charge.

The best fixed cap is the highest cap, 1 W apart, at which the site is never down and the charge stays at or above the reserve plus the margin. That is the level WattPlane's own plan keeps, so the comparison is a fair one. From a terminal:

```sh
wattplane-sim -config sim.yaml -best-hold -gpus 32 -base-w 8000 -min-w 200 -max-w 700 -margin-pct 10
```

It prints one number, in watts. It uses no clock and no network, so the same files give the same answer. `-days N` makes the cap hold through N days. An EV charging site has no such sum: a fixed cap there is run, not calculated ([report.md](report.md#comparing-with-a-fixed-cap)).

## The format of a day file

A day file is CSV. Lines that start with `#` come first, then one header line, then one row a reading.

| | A day of solar output | A day of charger load |
|---|---|---|
| Header | `t_seconds,pv_fraction` | `t_seconds,load_fraction` |
| A row | Seconds from midnight of `date`, and the output as a share of the source's peak, from 0 to 1 | The same, with the load as a share of the source's peak |
| The peak | `# peak_mw` | `# peak_w` |
| Several days | `# days: N` with N + 1 days of rows: a run starts at 14:00 and ends at 14:00 | `# days: N` with N days of rows: a run starts at midnight |

The `#` lines the simulator and the console read:

| Line | What it holds |
|---|---|
| `source`, `source_url`, `licence`, `caption` | Where the day comes from. The console shows them, and links the address |
| `date`, `clock`, `step_seconds` | The day, its offset from UTC such as `+10:00`, and the seconds between two readings |
| `name`, `place`, `region` | What the pages call the day, where it is from, and the group it is listed under. A solar file with no `region` is not listed |
| `use` | For charger load: what the load is, such as `apartment garage`. A file with no `use` is not listed |
| `kind` | `recorded`, `weather` for a day worked out from weather records, `scaled` or `calculated` |
| `note` | Something the rows do not say, such as `snow on the modules on every day` |
| `days`, `day_scale_pct` | For a run of several days |

Rows that are not a whole number of days are an error. To bring a day of your own, the console's upload is the short way: it writes this file for you ([console.md](console.md#upload-your-own-data)). [datasets.md](datasets.md) lists the day files that come with WattPlane.

## wattplane-query

`wattplane-query` scans a SunSpec device over Modbus TCP and prints every point it implements. It only reads. It is for looking at what the simulator serves.

```sh
wattplane-query -addr localhost:5020                    # every point
wattplane-query -model 124,160 -point ChaState,DCW      # some of them
wattplane-query -site -watch 2s                         # the site as the controller sees it, every 2 s
```

`-json` prints JSON, `-unit` names the unit ID, and `-all` also shows the points that are not implemented.
