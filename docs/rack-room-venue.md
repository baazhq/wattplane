# A site with a fixed limit

This page is for a site whose limit is one number that does not move: a data center rack, a room or closet behind a breaker, or a temporary venue. It says where the number comes from, what WattPlane does under it, and what a replay and a real site show.

## The limit

| Site type | The limit | You type |
|---|---|---|
| Data center rack | The power the rack is given | Rack power (kW) |
| Room or closet | What the breaker gives, times the share of it you allow | Breaker (amps), Voltage, Supply, Breaker share (%) |
| Temporary venue | The same as a room | The same as a room |

The limit covers the GPUs and their servers together. If something else draws on the same rack or breaker, take it off the number you type.

## The breaker's sum

The console shows the sum as you type it.

```
one phase      amps × volts × share
               16 A × 230 V × 80%           = 2.9 kW

three phases   1.732 × volts × amps × share
               1.732 × 400 V × 32 A × 80%   = 17.7 kW
```

On three phases the voltage is the one between phases. The share is 80% until you change it. The console stores what you typed and the limit that comes out of it. To change the limit, save the form on the Site page.

## What WattPlane does under it

```
available to GPUs = the limit − the servers' base power
```

WattPlane shares that number among the GPUs as a power limit for each ([concepts.md](concepts.md#firm-and-flexible-work)):

1. Every GPU gets its lowest limit.
2. GPUs with firm work are raised to their highest limit.
3. GPUs with flexible work share what is left.

The total of the limits, with the servers, is never above the limit of the place.

The local cluster's simulated fleet, on a rack of 28 kW, with 16 firm and 16 flexible GPUs that accept 200 to 700 W and four servers of 2 kW:

```
available to GPUs    28 − 8.0                = 20.0 kW
every GPU at lowest  32 × 200 W              =  6.4 kW
firm GPUs to 700 W   16 × (700 − 200) W      =  8.0 kW
left for flexible    20.0 − 6.4 − 8.0        =  5.6 kW
each flexible GPU    200 W + 5,600 W ÷ 16    =  550 W
```

**The safe limit.** If limits stop arriving at a server for 15 seconds, its agent drops every GPU to its safe limit by itself ([concepts.md](concepts.md#the-safe-limit)).

**The form checks the number against your GPUs.** A limit below what the GPUs and servers draw at their lowest is refused: no power limit can keep such a site under it. A limit at or above what they draw at full power gets a warning: it never holds the GPUs back.

## What a replay shows

On a simulated site of these types, Replay plays one day on which nothing else draws on the connection: the limit is the same from the first hour to the last. Results says whether the site stayed under the rack's power or the breaker, how much energy the GPUs got, and what firm and flexible work each got as a share of full power ([console.md](console.md#results)).

**Compared with a fixed cap.** The plain alternative is one cap on every GPU, set by hand. Replay works out the cap that fits and offers it under "Fixed cap". For the rack above:

```
(28,000 − 8,000) W ÷ 32 = 625 W for each GPU
```

Run the day once following the site and once with the fixed cap, and Compare sets the two side by side. With every GPU busy all day, both give the GPUs the same energy in total. The difference is who gets it: under the fixed cap all work runs at 625 W, and with WattPlane firm work runs at 700 W and flexible work at 550 W. With `controller.idle_release` on, working GPUs also get the power idle ones held.

## As a real site

A real rack, room or venue needs no device and no evcc. The typed limit is the only number, and nothing is read. The steps:

1. Install WattPlane ([install.md](install.md)).
2. On New site choose "Real site" and the site type, and type the limit.
3. "Create site" opens the site's "Add GPU servers": run its command where the site's servers are.
4. Live shows the site in Recommend only. "Set limits" on its GPUs page turns limits on, for this site alone.

With no limit stored, every GPU goes to its safe limit. [live.md](live.md) has the rules of a real site and what Live says. An [external cap](external-cap.md) works on these sites as on every site: the lowest number wins.

## The settings

The console stores these from New site and the Site page.

| Setting | What it holds |
|---|---|
| `site.kind` | `grid` |
| `site.place` | `rack`, `room` or `venue` |
| `site.connection_limit` | The limit, in watts |
| `site.breaker_amps`, `site.voltage`, `site.supply`, `site.breaker_share` | For a room or a venue: what you typed. `site.supply` is `single_phase` or `three_phase` |
| `site.source` | `simulation` or `live`. Stored once, with the site |

[settings.md](settings.md#the-place) has each of them.
