# Run a real site

This page says how a site follows a place's real power, and what each type of site reads. It is for a person who has installed WattPlane on real GPUs and is about to make their site.

A real site follows the place's power as it is now. A simulated site replays a recorded day and reads nothing real. The choice is made once, on New site, under "Simulated or real", and is stored with the site as `site.source` ([settings.md](settings.md#a-real-site)).

On a real site every number is read or typed. A person types what nothing can read: a limit, an inverter's size. WattPlane works none of them out and makes none up. When a number is missing or too old, every GPU goes to its safe limit and the Live page names what is missing.

## Many real sites

One WattPlane runs any number of real sites. WattPlane itself runs once, on a management node. Only the node agents run at a site. What each real site has of its own:

- **Its GPU servers.** A server belongs to the site whose token its agent carries. Each site's "Add GPU servers" page gives the command with that site's token ([install.md](install.md#several-real-sites)).
- **Its power source, limit and settings.** One site's settings change nothing at another.
- **Its cap.** An [external cap](external-cap.md) is sent with a site's own cap token and holds for that site alone.
- **Its loop.** The site controller runs one loop for each real site. A site that loses its reading drops to its safe limit alone, and the others run on.

The simulated sites stay as they were, beside the real ones: they share the GPU servers that belong to no real site, and one replay runs at a time. A replay changes no limit of a real site, and a real site changes none of a replay.

The inventory manager keeps these rules itself, so they hold for every caller, not only for the console ([settings.md](settings.md#a-real-site)). A real site never follows the simulator, not for one tick.

A site is deleted on its own Site page. While limits are being set on its GPUs it cannot be deleted: stop setting limits first. Its GPU servers then leave WattPlane with it, and are added to another site with that site's command.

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

1. Install WattPlane ([install.md](install.md)).
2. For a Solar + battery site, connect evcc first ([evcc.md](evcc.md)). A rack, a room and a venue need no evcc and no device.
3. Open "Sites", then "New site". Under "Simulated or real" choose "Real site".
4. Choose the site type and type its numbers. A rack asks for "Rack power". A room and a venue ask for the breaker. Solar + battery asks for "Inverter", "Battery power", "Reserve", the two times "Battery must last until" and "Battery ready by", and the "evcc address" of this site's evcc. "Check" reads that address once, and the box "Inverter and battery" says what answered. The site can be made whatever the box says: it reads nothing until evcc answers. Every real site asks for its "Time zone", the site's own clock.
5. "Create site" opens the site's "Add GPU servers". Run its command where the site's servers are. The agents start in Recommend only: they read the GPUs and set no limit.
6. Live then shows the site. Until the site's loop has answered once it says "Starting". The site starts in "Recommend only": Live and the GPUs page show what WattPlane wants, and nothing is set on a GPU.
7. When the numbers look right, press "Set limits" on the site's GPUs page. From then on WattPlane sets the limit of every GPU of this site, and of no other. "Stop setting limits" puts them back.

[console.md](console.md#new-site) has every page of a real site and its words.

## What Live says when a number is missing

On a rack, a room or a venue the only number is the typed limit. With none stored, every GPU goes to its safe limit.

On a Solar + battery site a red bar stands above the title once the last good reading is older than `controller.supply_stale_after`, 15 s as installed. "Solar" and "Battery" turn grey with "Last reading 11:41" under them, and "GPU power" says "Safe limit, 200 W per GPU".

| The bar says | What it means | What to do |
|---|---|---|
| "evcc is not connected." | The site has no evcc address stored | Type it on the site's Site page and press "Check": [evcc.md](evcc.md) |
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

`make demo-live` makes a real rack and a real Solar + battery site on the local cluster, on either simulated fleet, with evcc started by the check ([CONTRIBUTING.md](../CONTRIBUTING.md#checks)).

`make demo-sites` runs three real sites at once beside the simulated side: a Solar + battery site read through evcc, a rack, and a venue with an external cap, each with a GPU server of its own. It stops the solar site's evcc, caps the venue, deletes the rack and replays a day on the simulated side, and checks each time that no other site's limit changes. It needs four GPU servers: the h100 fleet has them, and the l40s fleet with `make kind-up FLEET=l40s SERVERS=4`.

Neither has run on real GPUs or on a real inverter.
