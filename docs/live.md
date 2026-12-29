# Run a real site

This page says how a site follows a place's real power, and what each type of site reads. It is for a person who has installed WattPlane on real GPUs and is about to make their site.

A real site follows the place's power as it is now. A simulated site replays a recorded day and reads nothing real. The choice is made once, on New site, under "Simulated or real", and is stored with the site as `site.source` ([settings.md](settings.md#a-real-site)).

On a real site every number is read or typed. A person types what nothing can read: a limit, an inverter's size. WattPlane works none of them out and makes none up. When a number is missing or too old, every GPU goes to its safe limit and the Live page names what is missing.

## One real site an install

An install has one real site, and it stays the open one. What follows from that:

- While a real site exists no other site is opened, none is made and no replay starts. The Sites page shows the real site first with the tag "Live", and every other card says "Closed while NAME is live".
- The inventory manager keeps these rules itself, so they hold for every caller, not only for the console ([settings.md](settings.md#a-real-site)).
- To replay recorded days again, delete the real site. While limits are being set on real GPUs it cannot be deleted: stop setting limits first.
- A real site never follows the simulator, not for one tick. The site controller reads nothing until it knows which site is open.

## The site types

| Site type | As a real site | The limit | What is read |
|---|---|---|---|
| Data center rack | Yes | "Rack power", typed | Nothing. The limit is fixed |
| Room or closet | Yes | Worked out from the breaker a person types | Nothing. The limit is fixed |
| Temporary venue | Yes | The same as a room | Nothing. The limit is fixed |
| Solar + battery | Yes | What the sun and the battery can give | The inverter and the battery, through evcc: [evcc.md](evcc.md) |
| EV charging site | No: a simulated site only | | |

**Why an EV charging site is a simulated site only.** WattPlane would read the chargers through evcc, and evcc cannot say when a charger stops answering: it keeps the charger's last number, with nothing to mark it. A charger that went quiet at 0 W would hide the next car that charges on it, and WattPlane would give that power to the GPUs.

With "Real site" chosen, the tile "EV charging site" cannot be chosen and carries the tag "Simulated sites only". As a simulated site it works as before ([ev-charging.md](ev-charging.md)).

An [external cap](external-cap.md) works on the four types that can be real sites, as on a simulated site: the lowest number wins.

## The steps in the console

1. Install WattPlane and add your GPU servers ([install.md](install.md)). The agents start in Recommend only: they read the GPUs and set no limit.
2. For a Solar + battery site, connect evcc first ([evcc.md](evcc.md)). A rack, a room and a venue need no evcc and no device.
3. Open "Sites", then "New site". Under "Simulated or real" choose "Real site". While limits are being set on real GPUs this choice is switched off and says "Stop setting limits first."
4. Choose the site type and type its numbers. A rack asks for "Rack power". A room and a venue ask for the breaker. Solar + battery asks for "Inverter", "Battery power", "Reserve", and the two times "Battery must last until" and "Battery ready by"; the box "Inverter and battery" beside them must say "Connected" before "Create site" works.
5. "Create site" opens Live. The site starts in "Recommend only": Live and the GPUs page show what WattPlane wants, and nothing is set on a GPU.
6. When the numbers look right, press "Set limits" on the GPUs page. From then on WattPlane sets the limit of every GPU. "Stop setting limits" puts every GPU back.

[console.md](console.md#new-site) has every page of a real site and its words.

## What Live says when a number is missing

On a rack, a room or a venue the only number is the typed limit. With none stored, every GPU goes to its safe limit.

On a Solar + battery site a red bar stands above the title once the last good reading is older than `controller.supply_stale_after`, 15 s as installed. "Solar" and "Battery" turn grey with "Last reading 11:41" under them, and "GPU power" says "Safe limit, 200 W per GPU".

| The bar says | What it means | What to do |
|---|---|---|
| "evcc is not connected." | The install has no address for evcc | Set the chart's `evcc.url` or `evcc.enabled`: [evcc.md](evcc.md) |
| "No reading from evcc for 20 s." | evcc does not answer. The time counts up | See that evcc runs and that the site controller reaches its address |
| "evcc has no reading from the inverter." | evcc answers, with no solar power and no battery power: the inverter has stopped answering evcc | Look at the inverter and its connection. "Open evcc" shows evcc's own log |
| "evcc could not start a device." | A device added in evcc does not start | "Open evcc" shows which |
| "evcc reports no solar." or "evcc reports no battery." | evcc has no inverter, or no battery, on its site | Add it in evcc |
| "evcc refreshes every 30 s. WattPlane needs 15 s or less." | evcc's interval is longer than `controller.supply_stale_after` | Set evcc's interval to 10 s: [evcc.md](evcc.md#the-interval) |
| "Battery power is not set." With the field's name | A number a person types is not stored | "Open Site" leads to the field |
| "The site controller is not responding." | The console cannot reach the site controller | See that its pod runs |

Each is followed by "Every GPU is at its safe limit." where limits are set. In Recommend only nothing is set, and the bar does not say so.

Events on Live say when it happened and when it ended: "No reading. Every GPU to its safe limit" and "Readings are back".

## The night on a solar site

With "Battery ready by" set, the plan wants the night's energy in the battery by that time. While the battery does not hold it, the plan leaves the sun to the battery, and the GPUs can sit at their lowest limit in full sun. Events on Live say so: "Saving for the night. Battery at 64%", and "Battery ready for the night" when the battery holds it. [settings.md](settings.md#ready-for-the-night) has the sum.

## Checked on kind

`make demo-live` makes a real rack and a real Solar + battery site on the local cluster, on either simulated fleet, with evcc started by the check ([CONTRIBUTING.md](../CONTRIBUTING.md#checks)). It has not run on real GPUs or on a real inverter.
