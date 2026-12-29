# EV charging site

This page is for a site whose GPUs share a grid connection with other load, such as an EV charging site. It is the second kind of energy site WattPlane is built for. WattPlane replays recorded days of such a site.

An EV charging site is a simulated site only: see [What it does not do](#what-it-does-not-do). The first kind of energy site is the [Solar + battery site](solar-battery.md).

## What WattPlane does

The site has a meter in place of an inverter, and one number in place of the sun and the battery: the grid connection, the most the GPUs, the servers and the chargers may draw together.

On every tick, 2 seconds apart as installed, the site controller reads the meter, which says what the chargers draw. What the chargers leave of the grid connection is what compute may use, and never less than zero:

```
for compute        = grid connection − charger load
available to GPUs  = for compute − the servers' base power
```

From there the plan is the one every site has. Every GPU gets its lowest limit, firm GPUs are raised to their highest limit first, flexible GPUs share the rest, and idle GPUs give up their power where `controller.idle_release` is on ([concepts.md](concepts.md#firm-and-flexible-work)). When the chargers rise, limits come down on the next reading. When they fall, limits go up in steps.

Nothing of the battery applies: nothing is paced, and `controller.battery_until`, `controller.ready_by`, `controller.night_allowance` and `controller.reserve_margin` do nothing on such a site.

An [external cap](external-cap.md) works as on every site: the lowest number wins. With a grid connection of 40 kW and a cap of 20 kW, compute gets at most 20 kW while the cap is in force.

[The sample charging site, number by number](charging-site-numbers.md) works one recorded day through by hand, with every sum.

## The meter

The meter says what the charger load draws. It does not say what the grid connection may carry: a person stores that, as `site.connection_limit`.

- **A meter and no grid connection stored.** WattPlane cannot tell what is available, so every GPU goes to its safe limit. The decisions carry the reason `connection_limit_missing`, the site controller's `GET /status` has `connection_limit_missing: true`, and the console says so with a link to the field.
- **A meter that reads below zero**, a site that feeds in, is read as 0 W. WattPlane never hands out more than the grid connection.

On a simulated site the meter is the simulator's: it plays a recorded day of charger load, resized to the site's charger peak ([simulator.md](simulator.md#an-ev-charging-site)).

## The settings

The console's New site and Site pages store these from "Grid connection (kW)" and "Charger peak (kW)". They change without a restart.

| Setting | What it is |
|---|---|
| `site.kind` | `grid` for this kind of site. With none stored a site is `solar_battery` |
| `site.place` | `shared` for an EV charging site |
| `site.connection_limit` | The grid connection in watts, above 0. None by default |
| `site.other_load_peak` | The most the chargers draw, in watts, 0 or more. A replay resizes a recorded day to it. 0 means nothing else is on the connection |

From a terminal:

```sh
wattplane-ctl set site.kind=grid site.connection_limit=40000 site.other_load_peak=24000
```

[settings.md](settings.md#a-grid-connection) has the rest.

## The recorded days

The Replay page of an EV charging site lists the recorded days of an apartment garage and of a fast charging station: for each a typical weekday, the busiest day and a typical week. Every row is a reading of its source, and nothing is filled in between two readings. A day file keeps each reading as a share of the source's peak, so the same day can stand for a charger load of any size. The page says by how much a day was resized for the site.

[datasets.md](datasets.md#charger-days) has each day with its source and its licence, and [console.md](console.md#upload-your-own-data) says how to bring a day of your own.

## What a result shows

The console's Results page, after a replay:

| On the page | What it is |
|---|---|
| GPU energy | What the GPUs drew over the replay, in kWh, and as a share of full power for the whole replay |
| Spare capacity used | What the servers and GPUs drew, as a share of what the chargers left of the grid connection |
| Overshoots | The moments when the chargers, the servers and the limits the GPUs enforce were together above the grid connection |
| Limit held | The headline when no overshoot lasted longer than 10 seconds |

A limit is lowered after the reading that shows the rise. So when the chargers step up while the GPUs are held back, the limits are above what is available for a few seconds, and the page counts an overshoot. An overshoot is counted on the limits the GPUs enforce, not on what they draw.

The exported report of such a replay has the same in more detail ([report.md](report.md#a-replay-of-an-ev-charging-site)):

| Number | How it is worked out |
|---|---|
| Readings over the grid connection | The readings on which the charger load, the servers' base power and the limits the GPUs enforced came to more than the grid connection. Nothing is left out or smoothed |
| The spells | One row for each run of such readings: when it started, how long it lasted, how many readings, and the most it was over by |
| Charger load | What the meter measured, as energy |
| Spare energy | The grid connection less the charger load, as energy: what compute could have used |
| Compute used | What the GPUs and the servers drew, and its share of the spare energy |

The report prints these under its own labels: "connection limit", "other load" and "compute used".

## Compare with a fixed cap

Without something that follows the chargers, a site picks one limit for every GPU and keeps it. To be safe at any hour, that cap has to fit at charger peak. The Replay page works it out for the site and offers it under "Fixed cap". Replay the same day once following the site and once with the fixed cap, and Compare sets the two side by side ([console.md](console.md#compare)).

A fixed cap that does not fit at charger peak takes the site over its grid connection, because nothing is lowered when the chargers rise.

## What it does not do

- **An EV charging site is a simulated site only.** WattPlane would read the chargers through evcc, and evcc cannot say when a charger stops answering: it keeps the charger's last number. A charger that went quiet at 0 W would hide the next car that charges on it. [live.md](live.md#the-site-types) has the site types that can be real.
- **WattPlane changes GPU power limits and nothing else.** It switches nothing off and does not control the chargers. In an hour in which the chargers leave less than the servers and GPUs draw at their lowest limits, the site is over its grid connection.
