# Solar + battery site

This page is for a site with solar panels and a battery behind an inverter, one of the two kinds of energy site WattPlane is built for. As a real site it is read through evcc.

It says what WattPlane reads, how it runs the GPUs through the day and the night, what happens when the battery does not last, and how large the panels must be. The other kind of energy site is the [EV charging site](ev-charging.md).

## What WattPlane reads

| | A simulated site | A real site |
|---|---|---|
| Where the numbers come from | The simulator's inverter, which replays a recorded day of sun on the site's sizes | Your inverter and battery, through [evcc](evcc.md) |
| Solar power | Read | Read |
| The battery's power and its charge | Read | Read |
| The inverter's size, the most the battery gives at once, the reserve | From the site's numbers | Typed on New site |
| The battery's size | From the site's numbers | From evcc, or typed when evcc gives none |

WattPlane reads these every 2 seconds as installed, and writes nothing to the inverter or the battery. When a number is missing or too old, every GPU goes to its safe limit ([live.md](live.md#what-live-says-when-a-number-is-missing)).

## The day

By day the sun carries the GPUs and their servers, and what the GPUs do not take fills the battery. WattPlane shares what is available among the GPUs: firm work first, flexible work with what is left ([concepts.md](concepts.md#firm-and-flexible-work)). When a cloud passes, limits come down on the next reading. When the sun is back, they go up in steps.

## The night

Left alone, GPUs at full power empty the battery hours before the sun is back. So WattPlane paces the battery. You give it one time of day, "Battery must last until" (`controller.battery_until`): the time from which the sun alone carries the GPUs and servers at full power. On every reading it then works out:

```
usable energy   = battery size × (charge − reserve − reserve margin) ÷ 100
battery's share = usable energy ÷ hours left until that time
for compute     = solar power + battery's share
```

The share is never more than the battery can give at one time, and the total never more than the inverter's size. The sum is made again on every reading, from the charge as it is, so a battery that drains faster than planned gets a smaller share on the next reading.

As the sun goes, flexible GPUs come down first. Through the night firm GPUs get what the battery's share carries, and near its end every GPU can be at its lowest limit. The battery ends the night above its reserve, by the reserve margin.

Store the time from which the sun carries full power, not the time of first light. With the earlier time the battery's share would end while the sun is still weak. A replay works the time out from the chosen day.

## Ready for the night

Pacing plans the night. A second time gives the day a rule too: "Battery ready by" (`controller.ready_by`), the time by which the battery should hold the energy for the coming night.

```
night need = what the GPUs and servers draw at their lowest
             × the hours of the night
             × (1 + night allowance ÷ 100)
```

While the battery holds less than the night needs, WattPlane leaves part of the sun to the battery. That is why **the GPUs can sit at their lowest limit in full sun**: the battery is being readied for the night, and the sun that the GPUs do not get goes into it. Live and the running page say so in Events: "Saving for the night. Battery at 64%", and "Battery ready for the night" when the battery holds it. The GPUs never get less than their lowest limits, and after a night that drained the battery they are held low through the morning and come up as the battery fills.

[settings.md](settings.md#ready-for-the-night) has the whole sum, with a table of examples.

## When the battery does not last

WattPlane changes GPU power limits and nothing else. When the battery reaches its reserve and the sun gives less than the GPUs and servers draw at their lowest, the site is without power. That time is the downtime of a result.

- On a simulated site the simulator's inverter stops serving the load at the reserve, and serves it again once the sun has brought the charge 5 points above it. Events say "Site down. Battery at its reserve" and "Site back up".
- On a real site your inverter and battery decide when they cut off and when they come back. While evcc reports no solar power and no battery power, every GPU goes to its safe limit.

After downtime the plan goes on from the charge as it is.

## How large the panels must be

The battery moves energy from the day to the night. It does not make any. So over a day, the panels have to give more than the GPUs and servers draw at their lowest in that day, on the dullest day you plan for.

The sample site "Rooftop" of the local cluster, whose sizes are chosen:

```
lowest draw       4 servers × 2,000 W + 32 GPUs × 200 W   = 14.4 kW
a day at lowest   14.4 kW × 24 h                           = 345.6 kWh

panels            120 kW
the sunny day     7.75 kWh for each kW of panels           = 930 kWh
the same at 45%   930 kWh × 0.45                           = 418.5 kWh
```

So the site still has more than its lowest draw on a day with 45% of the sun of its sunny day. The 7.75 kWh is the recorded day "Sunny day" of [datasets.md](datasets.md#solar-days).

The console makes the same check. Replay warns "Too little sun for this site" when the chosen day gives less than the GPUs need in 24 hours at their lowest, with both numbers.

Losses come on top. An inverter and a battery lose part of the energy on the way, and the plan does not count that: the reserve margin and the night allowance carry it.

## The settings

| Setting | On the pages | What it does |
|---|---|---|
| `controller.battery_until` | Battery must last until | Paces the battery through the night. With none stored the battery's whole power counts as available until the reserve |
| `controller.ready_by` | Battery ready by | Readies the battery for the night. At least an hour after the first on the clock |
| `controller.night_allowance` | | Extra energy counted for the night, in percent. 10 as installed, a chosen value |
| `controller.reserve_margin` | | Points of charge the plan leaves above the reserve. 10 as installed, a chosen value |
| `site.battery_reserve` | Reserve | The share of the battery never used |
| `site.pv_peak`, `site.rated_ac`, `site.battery_capacity` | Solar, Inverter, Battery | The site's sizes |
| `site.battery_max_discharge` | Battery power | The most the battery gives at one time. A real site only |

The two times are read on the site's clock, the time zone of the site controller's `site.time_zone` ([configuration.md](configuration.md#site-controller)). [settings.md](settings.md#pacing-the-battery) has each setting with its range.

## What a result shows

A replay of a Solar + battery site ends in "No downtime" or "Down for 2 h", with the GPU energy, the downtime and the lowest battery charge. The table "Same day, three ways" sets WattPlane beside two fixed caps on the same day: full power, and the best fixed cap, the highest single cap that keeps the site up. The two are calculated by the simulator, not run ([console.md](console.md#results)).

What WattPlane gains over a fixed cap is GPU energy over the whole day. A cap low enough to last the night holds the GPUs down at noon as well.

## What it does not do

- **The plan looks one night ahead and reads no weather forecast.** A site whose panels give less than the GPUs and servers draw at their lowest on a dull day can run out after dull days in a row.
- **A real Solar + battery site that can also draw from the grid or from a generator is not supported.** At night its solar power is 0 and its battery may give nothing, which reads like an inverter that stopped answering ([evcc.md](evcc.md#not-supported)).
- **WattPlane never commands the battery or the inverter.** It does not switch servers off when the battery cannot carry even the lowest draw.
