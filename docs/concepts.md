# Concepts

This page explains the few ideas the rest of the docs and the console use: a site and its limit, energy sites and distributed compute, what is available to the GPUs, firm and flexible work, the safe limit, and simulated and real sites. Read it once before the page for your kind of site.

## A site and its limit

A site is one place with its own power source and its own GPUs. Every site has a limit: the most power the GPUs and their servers may draw right now. Where that limit comes from depends on the place.

| Place | Where the limit comes from | Does it move? |
|---|---|---|
| Data center rack | The power the rack is given | No |
| Room or closet | The breaker: amps times volts, times the share of it you allow | No |
| Temporary venue | The same as a room | No |
| EV charging site | The grid connection, less what the chargers draw | All day |
| Solar + battery site | What the sun gives now, and what the battery can give and still last the night | All day |

The first three give one number that does not change. The last two give a number that moves through the day. A cap set once by hand is too low for most of such a day, or too high for part of it.

Pages for each: [a site with a fixed limit](rack-room-venue.md), [EV charging site](ev-charging.md), [solar + battery site](solar-battery.md).

## Energy sites and distributed compute

An energy site is a place whose own power supply sets the limit: solar panels and a battery behind an inverter, or a grid connection shared with other load such as EV chargers. Distributed compute at energy sites means GPUs at many such sites, each with its own limit, in place of one large data center.

One WattPlane looks after all of them. It runs once, on a management node: the cluster you install its server on. At a site there are only the GPU servers, each with a node agent, and the site's own power equipment. Every site has its own limit, its own settings and its own external cap, and a fault at one site changes nothing at another.

## Available to GPUs

A server draws power for more than its GPUs: processors, memory, fans. WattPlane calls that the server's base power. It reads it from the server's BMC, or you give it as a fixed number.

```
available to GPUs = the limit − the servers' base power
```

That is the number WattPlane shares among the GPUs, as a power limit for each one. On a site whose limit moves, it works the number out again every 2 seconds.

A GPU accepts limits only within a range, such as 200 to 700 W. WattPlane never asks for less than the lowest. When less than that is available, the GPUs stay at their lowest limit.

## Firm and flexible work

When there is not enough for every GPU to run at full power, something has to slow down. You say what, with one label on a pod:

```yaml
metadata:
  labels:
    wattplane.baaz.dev/class: firm      # or: flexible
```

WattPlane hands out what is available in three steps:

1. Every GPU gets its lowest limit.
2. Firm GPUs are raised to their highest limit.
3. Flexible GPUs share what is left.

So flexible work slows first, and firm work keeps full power for as long as the site can carry it. A GPU whose pod has no label counts as flexible.

AI inference that serves users is usually firm. Fine-tuning, batch jobs and notebooks are usually flexible.

## Idle GPUs

A GPU that does no work still holds its limit, and that is power another GPU could use. With the setting `controller.idle_release` on, a GPU that stays idle gives its power up: it drops to its lowest limit, and the others share what it held. When work starts on it again, it gets its share back. The setting is off unless you turn it on.

## Lowered at once, raised more slowly

When less power is available, limits come down on the next reading. When more is available, each GPU's limit goes up in steps, a few seconds apart. A site that swings up and down does not drag every GPU with it.

## The safe limit

Each node agent keeps its GPUs' limits only while they are renewed. If limits stop arriving for 15 seconds, every GPU on that server drops to its safe limit by itself, with no network needed. So a site that loses its link to the management node goes to its safe limit and stays there until the link is back, and no other site is touched. The same happens when a number of a site goes missing or is too old: WattPlane sends every GPU of that site to its safe limit, and the console names the number. The safe limit is the lowest each GPU accepts, unless you set another.

## Recommend only, and Set limits

On real GPUs the agents start in Recommend only: they read the GPUs and store the limit WattPlane wants for each, and change nothing. You turn on Set limits in the console, for one site at a time, on a page that names the site, says how many GPUs it touches and how to undo it. When you stop, you choose to leave the limits or put every GPU back to its default. Removing the agents puts them back too.

## Simulated sites and real sites

A site is simulated or real. You choose which when you make it, and it never changes.

| | What it follows | Which kinds of site |
|---|---|---|
| Simulated site | A recorded day, replayed | All five |
| Real site | The place's power as it is now | A rack, a room or a venue, on the limit you type. A solar + battery site, read through evcc. Not an EV charging site |

A recorded day is a day of real readings from a public dataset, or from a file of your own. [Datasets](datasets.md) lists each one with its source.

The GPUs are a second question: yours, or simulated ones on a laptop. That comes from the servers, not from a switch. The tag at the top of the side menu says both: "Simulation", "Simulated site, real GPUs", "Live" or "Live site, simulated GPUs".

An install has as many real sites as you make, and they all run at once. A GPU server belongs to one site: the one whose token its agent was installed with. Simulated sites share GPU servers of their own, beside the real sites, and replay one recorded day at a time. [Run a real site](live.md) has the rules, and [Connect evcc](evcc.md) the program a solar + battery site is read through.

## An external cap

If your site already has an energy management system, or other software that decides how much power compute may use, it can hand WattPlane that number, with an end time. WattPlane then shares the lower of the two: the cap, or what it works out itself. Each real site has a cap token of its own, so a cap is for one site. See [external cap](external-cap.md).

## The words on a result

| Word | What it means |
|---|---|
| GPU energy | What the GPUs drew over the run, in kWh, and as a share of full power for the whole run |
| Overshoot | A moment when the limits the GPUs enforce, with the servers and everything else on the connection, were above the site's limit |
| Limit held | No overshoot lasted longer than 10 seconds |
| Downtime | Time a solar + battery site had no power |
| Reserve | Battery charge WattPlane will not use |
| Fixed cap | One limit held on every GPU for the whole run. A result is compared with it |
| Best fixed cap | The best single cap a person could have set for that day |
| Spare capacity used | On an EV charging site: what the servers and GPUs drew, as a share of what the chargers left of the grid connection |
