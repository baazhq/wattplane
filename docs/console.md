# Web console

`wattplane-console` serves WattPlane's pages: sign-in, the sites, a day replayed on the open site, the result of its last replay, and the GPUs. It is one program in the same image as the others. It keeps nothing on its own disk: it reads the fleet from the inventory manager, keeps each site and each replay there, and asks the site controller and the simulator how they are.

The console is made for two kinds of site: an **EV charging site**, where the GPUs share a grid connection with vehicle chargers, and a **Solar + battery** site.

## On the kind cluster

`make kind-up` starts the console with the rest of the site, the node agents and the sample workloads. Then:

```sh
make console
```

forwards local port 8090 to it, prints `http://localhost:8090` and runs until Ctrl-C. `WATTPLANE_CONSOLE_PORT` picks another local port.

The development cluster has one account, in the Secret `wattplane-console` of `deploy/kind/wattplane.yaml`:

| | |
|---|---|
| Email | `admin@example.com` |
| Password | `wattplane-dev` |

That account is for the kind cluster only. On the kind cluster the console makes two sites when there is none (`seed_demo_sites`, [configuration.md](configuration.md#console)): "Apartment garage", an EV charging site with a 5 kW grid connection and a 3.5 kW charger peak, and "Rooftop", solar and battery with the simulator's numbers. The garage is the one open. Deleting both brings them back. `make kind-up SEED=0` turns that off: the console then makes no site, and with the servers reporting it opens on Sites, with no site yet.

[The checks](#the-checks) sign in with that account.

## The pages

| Path | Page |
|---|---|
| `/sign-in` | Sign in |
| `/sites` | Sites: one card a site, "Open" and "New site". Where sign-in and `/` lead. With no site and no GPU server it is [Get started](#get-started) |
| `/sites/new` | New site: the site type, the name and the type's numbers |
| `/live` | Live: the open site when it is [a real site](#a-real-site). Its numbers reload every 2 seconds |
| `/replay` | Replay a day on the open site: the data, the chosen day, and "Start replay". While a replay runs it opens `/replay/run` |
| `/replay/run` | The replay that is running. Its numbers reload every 2 seconds. When the run reaches its end the page opens Results |
| `/replay/upload` | Upload your own data: a file of readings, what the console found in it, and "Save and use this data" |
| `/results` | Results: the last replay of the open site that ran to its end. Until one has, "No replay yet" and the button "Replay a day" |
| `/results/compare` | Compare: two finished replays of the open site beside each other. "Compare" on Results opens it once the site has two |
| `/gpus` | Every server and GPU the inventory manager lists. The numbers reload every 5 seconds |
| `/gpus/add` | Add your GPU servers: the install command and the servers found. The table reloads every 5 seconds |
| `/gpus/set-limits` | [Set limits](#set-limits): the page before any limit reaches a real GPU. On real GPUs only |
| `/gpus/stop-limits` | [Stop setting limits](#stop-setting-limits), with its two choices. On real GPUs only |
| `/site` | Site: the open site's name and numbers, its type as a tag, "Save" and "Delete site" |
| `/site/delete` | [Delete site](#deleting-a-site): what goes and what stays, and the button that deletes it |
| `/settings` | [Every setting](#settings), read-only, and the GPU power limits. No form |

`/create-site` leads to `/sites/new` and `/settings/delete` to `/site/delete`, for links from before.

**The side menu.** Inside a site: Replay, Results, GPUs, Site. The box at its top names the open site and its type. Pressing it opens a list in place: the other sites, each a button that opens that site and its Replay page, and "All sites", which leads back to Sites. It is a `<details>` element and needs no script. While a replay runs another site is not opened, as on the Sites page. At its foot: "Controller connected" while the site controller answers its `/healthz` and "Controller not responding" when it does not, then Settings, Docs and Sign out. On the Sites page and New site, which belong to no site, the menu has only its foot.

**The pages say little.** A label is one to four words. A field has one line under it at most. No page opens with a paragraph, and the longest text on a page is one sentence: the verdict, a warning or the source line. What needs explaining is here, and every page links to Docs. One thing has one name on every page:

| The page says | It is |
|---|---|
| Grid connection | The most the site may draw from the grid: `site.connection_limit` |
| Chargers, Charger load | What the meter reads beside the servers: the other load on the connection |
| Charger peak | The most all chargers draw together: `site.other_load_peak`. A recorded day is resized to it |
| Available to GPUs | The grid connection less the charger load |
| Spare capacity used | Of the energy the connection had left after the chargers, the share the servers and GPUs used |
| Overshoot | A stretch in which chargers, servers and the limits the GPUs enforce were together above the grid connection |
| Downtime | The time a solar site was without power |
| GPU energy, Firm work, Flexible work | The energy the GPUs drew, and each class's as a share of what its GPUs take at full power for the whole run |
| Lowest battery | The lowest charge of the run |
| Best fixed cap | The highest single limit for every GPU that keeps a solar site up: `wattplane-sim -best-hold` |
| External cap | A [power budget from outside](outside-budget.md) |
| Reclaim power from idle GPUs | `controller.idle_release` ([settings.md](settings.md#idle-gpus)) |

The command line, the settings' keys, the API and the logs keep their own names.

**Numbers.** A number, a space and its unit: "5 kW", "32 kWh", "155 W", "4 s"; percent has no space. kW for the site, W for one GPU, kWh for energy, one decimal at most. The site's time is written 17:40. How long WattPlane took to react is in seconds of the wall clock.

## Simulation or real GPUs

Simulation or real GPUs is a fact about the installation, not a choice made for each site: all sites share the same GPU servers, so the servers say which it is. Every node agent reports whether it works its GPU power out or reads it (`simulated_power`, [node-agent.md](node-agent.md)). The console has no setting for it. While a server reports real GPUs by the agent's test-only switch (`test_switch`), the console says "Real GPUs (test switch)" wherever it says "Real GPUs" for the servers, and a run made then keeps "Real GPUs (test switch), recorded day" as its tag.

| The servers report | The console is in | Its tag |
|---|---|---|
| Simulated power, all of them, or no server yet on the kind cluster | Simulation | "Simulation", grey |
| Real power, all of them | Real GPUs | "Real GPUs", blue |
| Some of each | Neither | The line "Simulated and real GPU servers are connected. Remove one kind.", and no replay starts |

**The tag in the side menu's box** also says what the open site is ([A real site](#a-real-site)). The strip on Sites and the heading of Add your GPU servers keep the words of the table above.

| The open site | The servers report | The tag in the box |
|---|---|---|
| Simulated | Simulated power | "Simulation", grey |
| Simulated | Real power | "Simulated site, real GPUs", blue |
| Real | Real power | "Live", green with a dot |
| Real | Simulated power | "Live site, simulated GPUs", grey |

With the agent's test-only switch on, the two tags of real power end " (test switch)".

**The tag is on every page**: under the site's name in the box at the top of the side menu, and in the strip under the title of the Sites page ([Sites](#sites)). Add your GPU servers shows it beside its heading.

**The run line** says what a replay ran on, and is kept with the run, so it stays true after the servers change: the tag "Simulation", "Real GPUs, recorded day" or "Real GPUs (test switch), recorded day", then the GPUs by model and how long the day took, such as "8 × L40S. One day replayed in 10 min." A replay at the speed of the clock reads "One day replayed in real time." It is on Results (`data-run-line`), on each card of Compare, in the exported report and in what `wattplane-ctl report` prints ([report.md](report.md)). A run kept before the line existed has no tag and names no models.

### Get started

An installation with no site and no GPU server opens on "Get started" in place of Sites. It has two cards. "Simulation" says "Simulated GPUs on a laptop. Nothing real is touched.", shows `make kind-up` and `make console` and links to the quick start. "Real GPUs" says "Your own GPU servers. Starts in Recommend only." and its button "Add your GPU servers" opens `/gpus/add`. Under them: "No GPU server is connected yet." Once a server reports or a site exists the Sites page is back. The kind cluster never shows it, because its console makes two sites.

## Sites

A site is a name, a type and its numbers, with its own replays. All sites run on the same GPU servers and the same simulator, so one replay runs at a time. A card has the site's name and type, three numbers, its last replay with its result as a tag, and "Open".

**One strip** under the title says what the GPUs are. It has a tag, a sentence and one action:

| Installation | Tag | Sentence | Action |
|---|---|---|---|
| Simulation | "Simulation" | "The 32 GPUs here are simulated. Nothing real is touched. Sites share them, and one replay runs at a time." | The link "Install on real GPUs", to the docs |
| Real GPUs | "Real GPUs" | What the bar on the GPUs page says, such as "Nothing is set on these GPUs.", then "Sites share these GPUs, and one replay runs at a time." | The bar's own button, "Set limits" or "Stop setting limits", when it has one |
| Simulated and real servers at once | None | "Simulated and real GPU servers are connected. Remove one kind." | None |

**With a GPU server known and no site** the page has the strip and one card: "No site yet.", "A site is one place where your GPUs get their power: a rack, a room, a venue, a charging site or a solar site." and the button "New site". New site always has its "Cancel" link back to Sites.

**One site is open.** Replay, Results and the Site page are the open site's, and a replay is kept against the site it ran on. The site controller and the simulator read one set of site settings, the `site.` keys of the settings store ([settings.md](settings.md#the-site)): they are the open site's. The numbers of every other site are kept with it in the table `sites` ([database.md](database.md#sites)) and come back into the settings when it is opened, so a number changed on one site never changes another. A site made before there were several is the first in the list, with its runs.

**While a replay runs** another site is not opened, none is added and none is deleted. The reason is the paragraph above: the replay sets the limits of the shared GPUs from the open site's numbers, so opening another site would change those numbers under it. Sites says so in a box above the cards: "A replay is running on Rooftop. Every site shares the same GPUs, and the replay sets their limits from Rooftop's numbers, so the other sites stay closed until it ends. See the replay to watch it or stop it.", where "See the replay" leads to the running replay. Every other site's card has "Closed while a replay runs" in place of "Open". Choosing another site in the list at the top left leads to this page with the same box. New site says "A replay is running. Stop it first."

### Site types

New site lists five types under "Site type", in two groups. Each can be chosen.

| Group | Type | The line under it | It asks for |
|---|---|---|---|
| The limit is fixed | Data center rack | A set amount of power per rack. | Name, Rack power (kW) |
| | Room or closet | One wall circuit behind a breaker. | Name, Breaker (amps), Voltage, Supply, Breaker share (%) |
| | Temporary venue | The power you are given. | The same as a room |
| The limit moves | EV charging site | What the chargers leave unused. | Name, Grid connection (kW), Charger peak (kW) |
| | Solar + battery | What the sun and battery can give. | Name, Solar (kW), Inverter (kW), Battery (kWh), Reserve (%) |

A room and a venue work their limit out from the breaker, and the form shows the sum as it is typed: "16 A × 230 V × 80% = 2.9 kW for your GPUs and servers", or "1.732 × 400 V × 32 A × 80% = 17.7 kW for your GPUs and servers" on three phases. [grid-site.md](grid-site.md) has what each of the three fixed types stores and the words its pages use: "Rack power", "Breaker", "Stayed under the rack's power". Nothing else draws on a rack or a breaker, so such a site replays one day with no other load, and a fixed cap works on it as on the others. `/sites/new?type=` opens the form with a type chosen: `rack`, `room`, `venue`, `shared` or `solar_battery`.

A type is chosen once: the Site page shows it as a tag and does not change it. An EV charging site is stored as a site on a grid connection whose other load is chargers: `site.kind=grid` and `site.place=shared`. A rack, a room and a venue are `site.kind=grid` with `site.place` `rack`, `room` or `venue`. A solar site is `site.kind=solar_battery`. On a new solar site the four sizes open as the simulator's `GET /site` gives them.

The pages take kW, kWh and percent and store watts, watt-hours and percent. Each number must be above 0, the reserve from 0 to 50, and the name from 1 to 60 characters on one line. A form with a value that is not right stores nothing and says under each such field what is wanted. "Create site" opens the new site's Replay page.

**One check line** under the fields is worked out from the fleet as the fields change. It has three looks: plain with a tick, a warning in amber with a warning mark, and an error in a field error's colours with an error mark. A form is stored with a warning and refused for an error. The numbers below are the default fleet's, 32 GPUs that draw 14.4 to 30.4 kW with their servers.

- EV charging site: "32 GPUs and their servers draw 14.4 to 30.4 kW. At charger peak, 16 kW is left for them." The last figure is the grid connection less the charger peak.
- A warning, when that figure is below the fleet's lowest draw: "At charger peak only 10 kW is left. The GPUs need 14.4 kW at their lowest, so the site goes over in those hours."
- A warning, when it is at or above the fleet's full draw: "Your GPUs draw at most 30.4 kW, so this connection never holds them back."
- Solar + battery: "32 GPUs and their servers draw 14.4 to 30.4 kW. A full battery runs them at full power for about 9 hours."
- Rack, room or venue: "32 GPUs and their servers draw 14.4 to 30.4 kW. The rack gives them 28 kW." A room and a venue say "The breaker".
- A warning, when the limit is at or above the fleet's full draw: "Your GPUs draw at most 30.4 kW, so the rack never holds them back."
- A warning, when a kW field holds 1,000 or more: "That is 5 MW. These fields are in kW."
- An error, when the place's limit is below the fleet's lowest draw: "The grid connection gives only 12 kW. The GPUs need 14.4 kW at their lowest." The limit is the grid connection, the rack's power, what the breaker gives, or the inverter: "The rack", "The breaker" and "The inverter" say so.

One more rule compares two fields: a charger peak above its grid connection is refused with "Charger peak cannot be above the grid connection." under "Charger peak". The console decides. A refused form is drawn again with its fields as they were sent and status 400, with or without the script, which only shows the same line sooner. With no GPU server known only the charger peak's rule can be checked. The Site page follows the same rules when its numbers are saved, and a site stored before them is left alone until someone saves it.

The fleet's lowest draw is every server's base power plus every GPU's lowest limit, and its full draw the same with every GPU's highest limit. On the Site page the line shows only when it warns or refuses. On New site a solar site's fields have a line under them ("Panel output in full sun.", "The most it can deliver at once.", "Kept in the battery, never used."); the Site page leaves those out.

### A real site

New site asks first "Simulated or real". "Simulated site" ("Replays a recorded day. Nothing real is read.") is chosen at the start. "Real site" ("Follows the site's power as it is now.") stores `site.source` as `live` ([settings.md](settings.md#the-site)). A real site is a data center rack, a room or closet, or a temporary venue, whose limit is fixed, or [Solar + battery](#a-real-solar-site), which is read through evcc. An EV charging site is a simulated site only: with "Real site" chosen its tile cannot be chosen and carries the tag "Simulated sites only" ([live.md](live.md#the-site-types) says why). [live.md](live.md) has the steps of a real site from the install on. While limits are being set on real GPUs the choice "Real site" is switched off and says "Stop setting limits first."

**An install has one real site, and it stays the open one.** While a real site exists no other site is opened, none is made and no replay starts. The inventory manager keeps these rules itself (`FAILED_PRECONDITION`), so they hold for every caller.

| Page | With a real site |
|---|---|
| `/` and sign-in | Lead to `/live` |
| `/live` | Live: the bar of the GPUs page in Recommend only; the source ("Fixed limit"); three figures, the limit, "GPU power" and "Overshoots" today, or in Recommend only "WattPlane wants"; the chart "Power today" from the site's midnight; up to eight GPUs with their limits; and the day's newest ten events. It reloads every 2 seconds. On a simulated site it leads to `/replay` |
| `/replay`, `/replay/run`, `/replay/upload`, `/results`, `/results/compare` | Lead to `/live`. The side menu has "Live" in their place |
| `/sites` | The real site's card first, with the tag "Live". Every other card is grey and says "Closed while NAME is live" in place of "Open". There is no "New site" |
| `/sites/new` | Leads to `/sites` |
| `/site` | The tag "Real site", the switch "Reclaim power from idle GPUs" (`controller.idle_release`), and "Used from the next reading." beside "Save" |
| `/site/delete` | While limits are being set on real GPUs: "Stop setting limits, then delete the site.", and no button |

A try to open or make another site answers "NAME is a real site and runs these GPUs. The other sites stay closed until it is deleted." When the site controller does not answer, Live says "The site controller is not responding.", and with limits set "Every GPU is at its safe limit." as well.

An overshoot on Live is counted the way a replay counts one: the servers' base power and the limits the GPUs enforce are together above the limit. In Recommend only nothing is set, so the count is not shown; the chart fills what was drawn above the limit in red.

A [power budget from outside](outside-budget.md) that lowers the limit has its lines in Events on Live, in the running page's words: "External cap of 1,200 W arrived" at the first reading whose limit it decides, and "External cap ended" at the first reading without it. A budget above what the site allows lowers nothing and has no line.

### A real solar site

A real site of the type Solar + battery follows the inverter and the battery that [evcc](https://evcc.io) reads ([evcc.md](evcc.md) connects one). WattPlane only asks evcc's `GET /api/state`, through the site controller ([settings.md](settings.md#a-real-solar-site)); nothing of evcc is part of WattPlane.

New site has these fields for it, and the Site page the same:

| Field | Stores | |
|---|---|---|
| "Inverter", in kW | `site.rated_ac` | Refused below what the GPUs draw at their lowest |
| "Battery power", in kW | `site.battery_max_discharge` | The most the battery gives at one time. Refused below what the GPUs draw at their lowest: "The battery gives only 0.5 kW. The GPUs need 0.9 kW at their lowest." |
| "Reserve", in percent | `site.battery_reserve` | Opens empty and is typed: empty is refused. evcc's own `minSoc` is not read |
| "Battery must last until" | `controller.battery_until` | A time such as 07:30. May be left empty |
| "Battery ready by" | `controller.ready_by` | At least an hour after the first. May be left empty. With both empty the page warns that the battery is not saved for the night |
| "Battery", in kWh | `site.battery_capacity` | Shown only when evcc gives no size for the battery. evcc's size wins when it gives one |

Beside them the box "Inverter and battery" says what the site controller last read of evcc, from the console's `GET /sites/new/evcc`, every 5 seconds:

| The box | When | It says |
|---|---|---|
| "Connected" | evcc answers with solar and a battery | "Solar now", "Battery" in percent, and "Battery size" when evcc gives one |
| "Not found yet" | evcc answers with no solar or no battery | "Add your inverter and battery in evcc. WattPlane reads them from there.", or with one of the two there "Add your battery in evcc. WattPlane reads it from there." and the same of the solar |
| "Not working" | evcc could not start a device | "evcc could not start a device. Open evcc to see which." |
| "Not answering" | evcc does not answer, or the site controller does not | "evcc is not answering.", or "The site controller is not responding." |
| "Not connected" | The controller has no `evcc.url` | "evcc is not connected to this install.", and the link "Connect evcc" to the docs |

"Create site" is switched off until the box says "Connected", and the console refuses the form itself (409) while it does not. "Open evcc" in the box and on Live leads to the console's `evcc_link` ([configuration.md](configuration.md#console)), the chart's `evcc.link`, and is left out with none. "Connect evcc" leads to `evcc.md` under the console's `docs_url`.

**Live of a solar site.** At the right of the title "Updated 2 s ago" with a green dot: the age of the controller's last good read. Four figures: "Solar" with "Peak today 84 kW at 11:55"; "Battery" with where the charge is going over the last 30 minutes, in the running page's words; "GPU power"; and "Lowest battery" with "Today, at 07:32". A real site has no "Downtime". The chart "Power today" draws the solar power and the GPUs' power, shades each stretch of 30 minutes or more without sun, named "Night" from an hour, and has the dashed line "GPUs at full power". Events gain "Sun up", "Sun covers the GPUs. Back to full power", "No reading. Every GPU to its safe limit" and "Readings are back".

Events also have the night's two lines, by [the running page](#the-running-page)'s own conditions. "Saving for the night. Battery at 64%" stands at the first reading of the day whose rule is `night_saving` while the sun gives more than the GPUs draw at their lowest: the battery does not hold the night's energy that "Battery ready by" asks for, so the plan leaves the sun to it, and the GPUs can sit at their lowest limit in full sun ([settings.md](settings.md#ready-for-the-night)). "Battery ready for the night" stands at the first reading after it without that rule.

Once the controller's reading is too old (`stale` in its `/status`), a red bar stands above the title, the dot is red with "No reading", "Solar" and "Battery" are grey with "Last reading 11:41" under them, "GPU power" says "Safe limit, 200 W per GPU", and the chart keeps drawing what the GPUs draw. The bar goes by the word the failed read begins with:

| The read's word | The bar says |
|---|---|
| `evcc_unreachable` | "No reading from evcc for 20 s." The time counts up |
| `evcc_not_set` | "evcc is not connected." |
| `evcc_stale` | "evcc has no reading from the inverter." |
| `evcc_device_failed` | "evcc could not start a device." |
| `evcc_interval` | "evcc refreshes every 30 s. WattPlane needs 15 s or less." With the two numbers in force |
| `evcc_no_solar`, `evcc_no_battery` | "evcc reports no solar." or "evcc reports no battery." |
| `number_missing` | "Battery power is not set." With the field's name, and the button "Open Site" in place of "Open evcc" |
| Any other | "No reading." |

Each is followed by "Every GPU is at its safe limit." where limits are set: in Recommend only nothing is set, and the bar does not say so.

### The Site page

The Site page has the form New site has, with the open site's values, "Save" and beside it "Used from the next replay." A change takes effect at the next replay: from then on the console sends the stored numbers with every `POST /replay` and `POST /hold`, in place of the simulator's own. The battery's charge and discharge power and the inverter's own use follow the inverter: the simulator multiplies the three by the site's inverter size over its own configured one ([mock-and-query.md](mock-and-query.md)), so a site ten times the size has ten times the rates, and a site with the simulator's inverter size has the simulator's. The other values of the simulator's `replay.site`, such as the losses, stay as configured, and so do the controller's reserve margin and night allowance.

### Deleting a site

"Delete site" on the Site page opens `/site/delete`. That page says what is deleted and what is kept, and its own "Delete site" button does it; "Cancel" goes back. Nothing is removed before that second button. The console then opens Sites, which says "No site yet." when that was the last site.

The console calls `SiteService.DeleteSite` with the site's id, which in one transaction removes the site, its numbers and every replay kept against it with its result. It keeps the other sites and their runs, the GPU servers and what they reported, the site token (so the servers keep reporting with the install command they have), the data a person uploaded, and every setting outside `site.`. While a replay is running the inventory manager refuses the call (`FAILED_PRECONDITION`) and the page says "A replay is running. Stop it, then delete the site." It cannot be undone: the page says so.

## GPUs

On the GPUs page:

- Each GPU has the pod on it as `namespace/name`, the pod's class, how much of the GPU is in use, whether it is working or idle, and the limit it enforces now.
- A GPU with no pod reads "No work" and counts as flexible. A pod without the label `wattplane.baaz.dev/class: firm` is flexible too. Firm work keeps its power first; flexible work slows down first.
- The line above the table reads "No replay running. Every GPU is at full power." only when both are true. Otherwise it says how many GPUs enforce a limit below their highest. A replay is running when the simulator's `GET /state` says so, whoever started it.
- A server whose agent has stopped reporting stays in the table, marked "not reporting".
- "Use now" is the use of the GPU's latest sample, in percent.
- "State" is "Working", or "Idle" with how long: "Idle for 35 min". Which GPUs are idle and since when comes from the site controller's `GET /status` (`idle_gpus`), so it follows `controller.idle_below`. While a replay runs the time is site time: the real time at the replay's speed. A time under a minute is left out. If the controller does not answer, a GPU whose use is below 5% reads "Idle" with no time.
- A GPU whose power was reclaimed ([settings.md](settings.md#idle-gpus)) has the tag "Released" beside its limit.
- A GPU whose driver refused the last limit the agent tried to set has the tag "Limit refused" beside its limit in "Limit now". The driver's own words are the tag's tooltip. The tag goes when a set goes through ([node-agent.md](node-agent.md#a-gpu-that-refuses-a-limit)).
- "Lowest in the last replay" is the lowest limit the GPU enforced in the open site's last replay that ran to its end, from the GPU samples stored during it. It shows a dash until one has, and for a GPU that was not part of it.

"Add servers" in the page's top bar opens `/gpus/add`. **Add your GPU servers** shows [the install command](#the-install-command) and lists the servers `ListNodes` gives: the GPUs of each by model, the range of limits per GPU, and "Reporting" or "Not reporting". With no server the table reads "Waiting for the first server". "Continue" opens the Replay page once one server reports; until then the page says "Continue once the first server reports." The table's "Mode" column says of each server "Recommend only", "Setting limits" or "Cannot set limits", the last for an agent that runs without NVML. On real GPUs the page says under the command "Starts in Recommend only. It reads your GPUs and sets nothing.", and it shows the command that removes the agents, with "Every GPU goes back to its default limit." "Copy" puts the command on the clipboard, and is hidden where the browser has no clipboard. While no server reports, the Replay page has the line "No GPU server is connected yet." and the button "Add servers" in place of "Start replay".

### Limits on real GPUs

On real GPUs nothing sets a limit until a person says so. The agent chart starts its agents in recommend mode ([node-agent-chart.md](node-agent-chart.md)), and the GPUs page has a bar above its table (`data-limits`):

| The bar | It says | Its button |
|---|---|---|
| Recommend only | "Nothing is set on these GPUs." and what the site controller wants (`data-wants`): "WattPlane wants a lower limit on 8 GPUs.", "a higher limit", or "WattPlane wants no change." | "Set limits" |
| Setting limits | "WattPlane sets the limit of 8 GPUs." | "Stop setting limits" |
| Back to default limits | "Putting 3 GPUs back to their default limit.", then "Every GPU is back at its default limit." | None |

While limits are recommended only the table has the column "Wants" beside "Limit now": the limit the controller decided for the GPU, in bold when it differs from the one enforced. In Simulation the page has no bar: the kind cluster's agents set limits from the start, on nvml-mock.

Which bar shows follows the stored setting `agent.limit_mode` ([settings.md](settings.md)) and, while none is stored, what the servers report.

#### Set limits

"Set limits" opens `/gpus/set-limits`, the page before any limit reaches a real GPU. Its heading counts the GPUs on servers that can set limits: "Set limits on 8 GPUs". It says "WattPlane will change the power limit of these GPUs. It never stops or moves your work." and lists:

| Row | It holds |
|---|---|
| Servers | The servers by name |
| GPUs | "8 × L40S" |
| Limit range | "100 to 350 W each". With several models, each model's own |
| If WattPlane stops | "Every GPU falls to 162 W", the safe limit ([settings.md](settings.md)) |
| To undo | "Stop setting limits, then Back to default limits" |

Its button "Set limits" stores `agent.limit_mode=autonomous`, and the agents take it within a report or two. "Keep Recommend only" goes back and changes nothing. Opening the page changes nothing either. With no server that can set limits the page says "No server can set limits. The agents run without NVML."

#### Stop setting limits

"Stop setting limits" opens `/gpus/stop-limits`, with two choices:

| Choice | The line under it | It stores |
|---|---|---|
| Leave limits as they are | "Each GPU keeps the limit it has now." | `agent.limit_mode=recommend` |
| Back to default limits | "Each GPU returns to 350 W.", the default the driver reports. "Each GPU returns to its default limit." when the defaults differ | `agent.limit_mode=restore` |

The choices are links (`?choice=leave`, `?choice=default`), so the page works without scripts, and the button "Stop setting limits" does what is picked. With "Back to default limits" picked the page warns in amber when the GPUs at their defaults can draw more than the open site gives at its tightest: "At default limits the GPUs and servers can draw 3.3 kW. The rack gives them 3 kW." It warns and does not refuse. While a replay runs the page stores nothing and says so.

After "Back to default limits" the console watches the servers, and once every GPU on a server that can set limits is back at its default it stores `agent.limit_mode=recommend`. So the installation ends in "Recommend only" with every GPU at its default, and no restart of an agent will restore anything later ([node-agent.md](node-agent.md)). The console does this on real GPUs only: in Simulation it never changes the mode.

**A replay sets limits.** On real GPUs the Replay page starts nothing while limits are recommended only: in place of "Start replay" it says "Limits are recommended only." with the link "Set limits" (`data-gate`), and `POST /replay/start` is refused with the same words. So no limit reaches a real GPU from the console except through "Set limits".

## Replaying a day

The Replay page has three blocks.

**The data**, on the left. A toggle chooses the source, a caption says what the source is, and the days of that source follow, each with its name, its date and its length. "Upload your own data" is under the list.

- On a solar site the sources are the regions of the simulator's traces that have a `# region` line ([mock-and-query.md](mock-and-query.md#replaying-a-day)): Australia, Nordics and Central Asia in that order, then any other region, then "Your data" once a day has been [uploaded](#upload-your-own-data). The toggle shows only when there is more than one. In a region recorded data comes first (`# kind: recorded`), then data worked out from weather records (`# kind: weather`), then scaled days. Of one kind the place nearest the equator comes first, then the sunniest day, then a day before a run of several days made from it; recordings of several days follow a place's days, the shorter run first and the sunnier of two as long. A day worked out for a city is listed with the city before its dates.
- On an EV charging site the sources are the uses of [the recorded days of charger load](grid-site.md#recorded-days-of-other-load): "Apartment garage" and "Fast charging", then "Your data". The single days come before the week. The office building's days stay in `testdata/traces` and are not listed. An EV charging site whose simulator has no day of charger load, and a rack, a room or a venue, replay the day on which nothing else draws on the connection: one line says so in place of the list.

A file without a `# region` or `# use` line, such as `sample-day.csv`, is a test file and is not listed.

**The caption** is made from the chosen source's first file: its `# caption` line (what was measured and where), how often from its `# step_seconds` ("Every 4 s", "Every minute", "Hourly"), its `# licence`, and "Source", a link to its `# source_url` that opens in a new tab. Only a plain `https` address is linked. A source worked out from weather records says so first: "Worked out from weather records, not recorded." An uploaded day is captioned "Uploaded." A test fails when a listed trace file has no `# source_url`, no `# caption`, no `# licence`, or a link that is not https. [third-party.md](third-party.md#data) lists every trace file with its source and licence.

An EV charging site's Replay page, and Results of a run on a grid connection, have the link "How these numbers are worked out": it opens [charging-site-numbers.md](charging-site-numbers.md) under `docs_url`.

**The chosen day**, on the right: its name and date, three figures, one chart, and one line that says where the day comes from, how much it is resized, and that nothing else about it is changed. On the default cluster the garage's busiest day reads "The recorded site peaks at 24 kW, the same as this site. Shown at its real size." With a 3.5 kW charger peak it reads "The recorded site peaks at 24 kW. This site's chargers peak at 3.5 kW, so the day is shown 6.9 times smaller. Only the size is changed." A solar site's second sentence starts "This site has 120 kW of solar". A day whose `# kind:` is not `recorded` starts "The source's peak is 0.9 kW.", and a day saved from your own file "Your file was saved at a 24 kW charger peak." or "Your file. Shown at its real size." The figure is the larger size over the smaller, with one decimal below 10 and whole from 10. From 100 times the sentence ends "so the day is shown at that size." Sizes within 5% of each other are the same size. Choosing a day shows it. A trace's `# note` line, such as "Snow on the modules on every day." for Helsinki's week of 6 March 2018, is shown above the figures. The figures come from the simulator's `GET /traces`, `GET /traces/{name}/series` and `GET /site` with the site's numbers in place of its own, and the fleet from `ListNodes`:

| Site | Figure | What it is |
|---|---|---|
| EV | Highest charger load | The day's highest reading, at the site's charger peak |
| EV | Charger energy | The chargers' energy over the day |
| EV | Over the limit at full power | The hours of the day in which the chargers plus the servers and GPUs at full power are above the grid connection. It is worked out from the day and the fleet; no run is needed |
| Solar | Solar peak | The day's highest output, on the site's solar size |
| Solar | Solar energy | The day's output |
| Solar | Sun covers the GPUs | The first and last time the sun gives at least the fleet's full draw, "Every day" or "2 of 7 days" for a run of several days, or "Never" |

The EV chart draws the chargers, the servers and GPUs at full power on top of them as one line, the grid connection as a dashed line, and what is above it in red. The solar chart draws the solar power with the fleet's full draw as a dashed line. A run of several days is drawn whole, with its days named along the foot.

**Too little sun.** When the day's solar energy is less than the fleet's lowest draw over 24 hours, a warning says both numbers: "Too little sun for this site" and "The panels make about 16 kWh a day. The GPUs need 31 kWh a day at their lowest." A run of several days is compared by the mean of its days. On the kind cluster the two shortest of the dullest Australian runs, Helsinki's measured March and December runs, both of Tashkent's December runs and Astana's have it.

**Without a charger peak** an EV charging site cannot scale a recorded day: the page says "The site has no charger peak to scale a recorded day to." and the day does not start. **Without a grid connection** stored it says "No grid connection is stored, so every GPU is held at its safe limit."; such a site can still be replayed, and the run shows every GPU at its safe limit.

**The bar at the foot** has "One day replays in" with "5 min", "10 min", "20 min" and "Real time" (the speeds 288, 144, 72 and 1), "Options" and "Start replay". At "Real time" a day takes 24 hours: it is there for real GPUs, where work has to keep up with the limits as it would on the day. The running page then says "About 21 hours left", and the comparison with a fixed cap that a solar run ends with is made at the 10-minute speed. Options is closed when the page opens. It holds:

- **Reclaim power from idle GPUs.** The switch decides `controller.idle_release` for the run: on stores `on`, off stores `off`, whatever is stored. It opens as the setting is stored. The console does not choose the workloads: what runs on the GPUs is what the cluster runs. On kind, `hack/demo/usage.sh mixed` applies the mixed workloads and `hack/demo/usage.sh` changes their use through the site's day ([demo.md](demo.md#idle-gpus-give-up-their-power)).
- **External cap**, with From, To and Watts. See [An external cap](#an-external-cap).
- **Fixed cap**, with Watts. It holds every GPU at one limit for the whole replay. See [A fixed cap](#a-fixed-cap).

After a replay was stopped or failed, the Replay page says so in one line: "The last replay was stopped before its end." or "The last replay did not run to its end." with the reason. A run that reached its end shows on Results.

### What Start replay does

On a solar site, in order:

1. Refuses if a run is going: one replay at a time. A replay that something else left running on the simulator is stopped first. It also refuses, and says so on the Replay page, while no GPU is working: no GPU with a pod reports use at or above `controller.idle_below`, as the site controller's `GET /status` gives it, or 5% when the controller does not answer. Such a run would only show GPUs at their idle power. A fleet where only some GPUs are idle starts as always.
2. Keeps a run against the open site: the trace, the speed, the site's numbers, and the settings it changes as they are stored now and as the run stores them: `controller.battery_until`, `controller.ready_by`, `controller.hold_limit`, `controller.idle_release` and `controller.idle_after`.
3. Stores `controller.hold_limit` as empty, `controller.battery_until` as the quarter hour at or after the trace first reaches the fleet's full draw, and `controller.ready_by` by the rule of [settings.md](settings.md#ready-for-the-night). Both times come from the trace at 100%, also when later days are scaled: a site's settings are made for a clear day. For the recorded day on the kind cluster they are 07:30 and 14:30. A day that never reaches the fleet's full draw stores `battery_until` as the quarter hour at or after its highest sun and no `ready_by`; so does a day whose rule gives a `ready_by` less than an hour after `battery_until`. Then the day rule stays off.
4. Stores `controller.idle_release` as the switch says, and `controller.idle_after` as 30 minutes of site time at the run's speed, never less than two controller ticks ([settings.md](settings.md#idle-gpus)).
5. With "Fixed cap" on, stores `controller.hold_limit` as the watts typed and `controller.idle_release` as `off` instead ([A fixed cap](#a-fixed-cap)).
6. Starts the simulator's replay at 14:00 with full batteries, as the demo does.

A trace with a `# days` line runs for that many days, each at its level of the `# day_scale_pct` line. A trace whose rows cover several days is a recording of its run: N + 1 days of rows for `# days: N`. The run's `controller.battery_until` and `controller.ready_by` are worked out from day 1 alone, and do not change by day.

**The times are stored on the controller's clock.** The two times are worked out on the trace's own clock, its `# clock` line, and the controller reads them on its `site.time_zone`, which its `GET /status` gives. The console stores the time of day the same moment has on the controller's clock: 08:00 of a Tashkent day (`+05:00`) is stored as 13:00 for a controller on `Australia/Brisbane`. If the controller does not answer, the run does not start.

On an EV charging site:

1. The same refusals.
2. A run of a recorded day starts at 00:00, the day's first reading, and runs to midnight, or to the midnight after the week's last day. The day with nothing else on the connection starts at 14:00 and covers 24 site hours, on a UTC clock and today's date: it is not a recording.
3. During the run `controller.battery_until` and `controller.ready_by` are stored empty, since a grid connection has no battery to pace, and come back when it ends.
4. **Before the run starts the console brings the GPUs under the limit.** Between replays the simulator plays a solar site, on which the GPUs can sit at limits the connection cannot carry: a run started from there would open over the limit in a way that says nothing about the day replayed. When the servers and the limits the GPUs enforce are together above the grid connection, "Start replay" stores `controller.hold_limit` at the GPUs' lowest limit and waits, at most 15 seconds, until they are at or under it or as low as they go. It then starts the simulator's replay and only after that stores the run's settings, which remove the hold. With the fleet under the limit already, or no limit stored, nothing is held and the run starts at once.
5. With "Fixed cap" on, the run's settings hold `controller.hold_limit` at the watts typed and `controller.idle_release` as `off`, so the hold of step 4, if there was one, is replaced by the run's own when the replay has started ([A fixed cap](#a-fixed-cap)).

**The console watches the run itself**, every 2 seconds, so a closed browser changes nothing. A run finishes when the site time of its readings has moved 24 hours for each of its days since its first reading. Then, and on "Stop", and when the simulator has not answered for 30 seconds or says it is no longer replaying, the console ends the simulator's replay, stores the run's settings as they were stored before the run, and keeps how the run ended: finished, stopped or failed, with its numbers. If one of those calls fails it tries again at the next look. A console that restarts picks its running run up again, and reads the run's rows again from the inventory manager.

The run's numbers are worked out by the code that writes the demo's report (`internal/report`), from the same rows: the supply readings, the decisions and the GPU samples stored between the run's start and its end.

### The running page

The title is "Replaying" and the day's name, with the date and the place under it. To the right are the site's time, the progress and "Stop". Then four figures in one card, one chart, the GPUs and the events.

| Site | Figure | What it is |
|---|---|---|
| EV | Charger load | The meter's newest reading, and when it last rose or fell |
| EV | Available to GPUs | The grid connection less the charger load |
| EV | GPU power | What the servers and GPUs draw, with its share of full power |
| EV | Overshoots | How many so far, and the longest in seconds of the wall clock |
| Solar | Solar | The trace's sun on the site's solar size, and when it is back at night. What the inverters report is what the site took, which is less when the batteries are full |
| Solar | Battery | The charge, with "Rising" or "Falling about 4% an hour" over the last 30 site minutes. It holds steady when it moved less than half a point an hour and is not full |
| Solar | GPU power | As above |
| Solar | Downtime | The time without power so far |

The chart, "Power", stacks chargers and GPUs under the grid connection on an EV charging site, with the charger load still to come as a dotted line, "Chargers, later today". On a solar site it draws the GPUs' power with the nights shaded. "GPUs" has one row a GPU: the work on it, its class, a bar of its share of full power and its limit now.

"Events" lists the run's moments, newest first, each with the site's time and one short line:

- EV: "Charger load rose to 2.5 kW", "Flexible GPUs lowered to 155 W", "Under the limit again after 4 s", "Charger load fell. GPUs back to full power".
- Solar: "Replay started. Battery at 100%", "Sun below the GPUs' draw. On battery", "Saving for the night. Battery at 40%", "GPUs lowered to 170 W for the night", or "Flexible GPUs lowered to 170 W for the night" when the GPUs with firm work stayed higher, "Sun up", "Sun covers the GPUs. Back to full power", "Battery ready for the night", "Site down. Battery at its reserve", "Site back up".
- A GPU whose power is reclaimed and one that wakes, from the controller's decisions with the reasons `idle_release` and `idle_wake`: "reserved idle. Lowered to 100 W" and "reserved working again. Back to 225 W". A GPU with no pod is named by its number and server. A GPU that was already at its lowest limit when it was released gets no line, because no decision was made for it.
- An external cap: "External cap of 2,000 W arrived", "Cap met after 4 s", "External cap ended".
- A fixed cap: "Every GPU held at 200 W", once, at the run's first reading. Such a run has no line for a limit lowered or raised, since none was.

## Upload your own data

"Upload your own data" on the Replay page opens `/replay/upload`. The file is CSV with a header and then a reading a line: a time such as `2025-03-01 12:00:00` in the site's local time, and the power at that time. An empty power is a missing reading. A file may be up to 5 MB.

| Site | Header | The power is |
|---|---|---|
| Solar + battery | `time,solar_kw` or `time,solar_w` | The solar output |
| EV charging site | `time,charger_kw` or `time,charger_w` | The charger load |

The console checks the file and shows each check passed or failed on its own line. A check that cannot be made until one before it passes shows as not checked.

1. **Evenly spaced**: the readings are in time order, and every gap is a multiple of the gap they have most often, which divides a day evenly and is from 4 seconds to 5 minutes for solar output, or to 1 hour for charger load. A larger gap is a missing reading, which check 3 counts.
2. **A full day**: the readings fall on midnight and cover at least one day from midnight to midnight. The first full day is used.
3. **No gap**: that day has every reading.
4. **Within the site**: no reading in the file is below zero. A solar reading above the site's solar size fails, and the line says to change Solar on the Site page or to check the file. A day of charger load is held to the same rule: a reading above the site's charger peak fails ("Highest reading 26 kW, above your 24 kW charger peak. Change Charger peak on the Site page, or check the file."), and a file within it passes ("Highest reading 12 kW, within your 24 kW charger peak"). It needs a charger peak.

When all four pass the page previews the day the way the Replay page shows one. "Save and use this data" turns the day into a trace file. For a solar day: each reading divided by the solar size; `# source:` naming the file; `# name:` the file's name; `# region: Your data`; `# kind: recorded`; `# clock:` the offset at noon that day of the site controller's `site.time_zone`, from its `GET /status`, so that the times the run stores are on the controller's clock. For a day of charger load: the header `t_seconds,load_fraction`, each reading divided by the site's charger peak, with the `# note` "each reading is divided by the site's charger peak when the file was saved"; `# use: your data`; `# peak_w:` that charger peak; `# days: 1`. So the preview and the Replay page show the file's own numbers, and the line under the chart is "Your file. Shown at its real size." When the charger peak is changed later the day follows it as any day does, and the line says so. A file saved before this rule keeps what it has: its `# peak_w:` is its highest reading. The inventory manager keeps it (`SaveTrace`, table [`saved_traces`](database.md#saved_traces)) and the Replay page opens with it chosen under "Your data". A file that passed waits to be saved in the console's memory for an hour; a console that restarted in between asks for it again.

A run of a saved day is kept with the trace `saved:` and its id, and the console sends the day's content in `POST /replay` and `POST /hold` as `trace_content`, with `trace_name` set to that name so that the simulator's `GET /state` names it. A day on a clock that changes for daylight saving keeps the offset of its noon all day. Saved days are not kept by site: every site of the type they fit lists them.

## Results

Results shows the last run of the open site that reached its end. A stopped or failed run does not replace it.

**The verdict and four figures are one card.** The verdict is a headline, one sentence, the day and "New replay", on a band that is green when the site held and red when it did not.

| Site | When | Headline | Sentence |
|---|---|---|---|
| EV | Never over | Limit held | The site stayed under its 40 kW grid connection all day. |
| EV | Over, and back under within 10 s every time | Limit held | The limits let the site draw more than its 40 kW grid connection twice. WattPlane lowered them within 2 s. |
| EV | Otherwise | Over the limit | The limits let the site draw more than its 40 kW grid connection for 3 min in all. |
| Solar | Never down | No downtime | The site ran through the night on its battery. Lowest charge 11% at 07:10. |
| Solar | Down | Down for 2 h | The battery reached its reserve at 03:40. |

A run of several days says "through all three nights". When the site stayed over the limit with every GPU at its lowest, the sentence adds "The GPUs were already at their lowest." A replay that held a fixed cap has the tag "Fixed cap 200 W" beside its day, and its EV sentences open "The fixed cap let the site draw more than its 40 kW grid connection": "twice, for 4 s at the longest." when the limit held and "for 3 min in all." when it did not, since WattPlane changed no limit ([A fixed cap](#a-fixed-cap)).

| EV charging site | Solar + battery |
|---|---|
| "GPU energy", with its share of full power | "GPU energy", with "29% more than the best fixed cap" |
| "Spare capacity used", with the kWh used of the kWh spare, servers included | "Downtime", with "At full power: 6 h down" |
| "Overshoots", with the longest in seconds | "Lowest battery", with its time and the reserve |
| "Firm work", with flexible work under it | The same |

"Firm work" and "Flexible work" are each the energy that class got, as a share of what its GPUs take at full power for the whole run. The figure is left out when no work has a class.

**An overshoot** starts at the first reading at which the chargers, the servers and the limits the GPUs enforce are together above the grid connection, and ends at the first reading back under it. A limit is lowered after the reading that shows the charger load rise, so a day with rising charger load has overshoots; what matters is how fast each ends. Its length is counted on the wall clock, from the time the first reading was stored to the time the first reading back under was, because how fast WattPlane reacts is the same on a real site as in a replay: at ten minutes a day, two seconds of the controller's poll are five minutes of the site's day. The run keeps the number of overshoots, the longest and their sum in seconds ([database.md](database.md#replay_runs)). When it started is the site's time.

**One chart.** EV: "Power through the day", chargers and GPUs stacked under the grid connection, with a red dot on the limit where each overshoot began. Solar: "Through the day", with GPU power, Battery and Solar as three tabs; the hours on battery are a band behind the plot, the best fixed cap is a dashed line on GPU power, and the reserve one on Battery. Moving the pointer over a chart, or the arrow keys once it has the focus, shows the readout of the nearest reading.

**One table.** EV: "Overshoots", with the site's time, the charger load before and after, the most it was over by, and how long until it was back under. "Charger load" is one value, "1.5 kW", when the two print the same. "Over the limit by" is in whole watts below 100 W, "43 W", and in kW from there. Under the table: "Counted on the limits the GPUs enforce, not on what they drew. The chart shows what they drew." Solar: "Same day, three ways", with WattPlane, "Best fixed cap, 195 W per GPU" and "Full power", each with its GPU energy and its downtime.

**One line at the foot**: the source's caption, the real size ("Recorded peak 24 kW, shown at 3.5 kW.", or "Recorded peak 24 kW, shown at its real size." when the two are within 5% of each other), "Fixed caps are calculated, not run." on a solar run, and the link "Source". Above it is [the run line](#simulation-or-real-gpus) (`data-run-line`), with the tag "Simulation" or "Real GPUs, recorded day".

**One way of working the numbers out.** The console reads the run's rows from the inventory manager with `report.Fetch` and works every number out with `report.Summarize`, the code behind `wattplane-ctl report`. The run's window is from the time its first supply reading was read (`read_at`) to the time its last was: a reading with no site time is of the scenario the simulator served just before or after the replay and is left out, and so are the samples and decisions stored before that first time or after the last. An export of that window, which ends 1 µs after the last reading so that it holds it, gives the same numbers:

```sh
wattplane-ctl export -from <first read_at> -to <last read_at + 1 µs> -label run -out run
wattplane-ctl report run
```

Each figure carries the number as `wattplane-ctl report` prints it in a `data-exact` attribute, which is what `hack/demo/check-console-replay.sh` compares.

**The solar comparison is calculated, not run.** When a solar run reaches its end the console asks the simulator's `POST /hold` twice, for the run's trace, days, day scales, site numbers, fleet and reserve margin: once with every GPU at its highest limit ("Full power"), once with no limit, which gives the best fixed cap: the highest one that keeps the site up with the charge at least the margin above the reserve. Both answers are kept with the run. If the simulator does not answer then, Results asks again when it is opened, at most every 30 seconds. `POST /hold` takes every GPU alike, so a fleet of mixed GPUs is compared at the mean of their lowest and of their highest limits. An EV run has no such comparison: a fixed cap is compared against a battery running out, which a grid connection does not have. A replay with [a fixed cap](#a-fixed-cap) and Compare give one for an EV charging site: the same day run twice, once held at one limit and once following the site. That comparison is run, not calculated.

**Workloads** is shown under the table when the run reclaimed power from idle GPUs or had idle GPU-hours: the workloads of [the report](report.md#energy-by-workload), largest energy first, each with its class, its energy, its share, the hours it held a GPU and the hours it was idle. "No workload" is the GPUs with no pod. Above the list is one figure, "Idle GPU-hours". There are no prices. An idle GPU draws its idle power whatever its limit, so a lower limit saves no energy on it: the gain of reclaiming it is the power it frees for working GPUs.

**A run with idle GPUs is not compared with a fixed cap.** `POST /hold` takes every GPU to work all the time, at its limit. So when a run had idle GPU-hours, from 0.05, the least the figure shows as more than none, Results leaves out the table "Same day, three ways", the percentage on "GPU energy" and the dashed line. A run that followed an external cap is not compared either: the fixed caps are worked out from the site's own supply and know nothing of the cap. Nor is a run that held a fixed cap itself: the console asks the simulator nothing for it, and Results says "This run held a fixed cap itself. Use Compare to set it beside another replay."

### Comparing two replays

Once the open site has two replays that ran to their end, Results has "Compare" beside "New replay". It opens `/results/compare` with two replays beside each other, Replay A and Replay B.

**The two lists.** Each has the site's last 20 finished replays. An entry is sentences: "Busiest day, 8 Oct 2019. Started 21 Dec 15:04. Idle reclaimed." It names the replay's day, when it was started (in the browser's own time; `static/compare.js` writes it from the UTC time the page carries) and the options it ran with: "Idle reclaimed" or "Idle kept", and "External cap 2 kW" for a replay under an external cap. A replay that held a fixed cap says "Fixed cap 200 W" in place of the idle words. "Compare" loads the page with the two chosen, as `?a=` and `?b=` with the replays' ids. The same replay on both sides is not compared with itself: the page says "Replay A and Replay B are the same replay. Choose another replay for one of them."

**Like for like.** Two replays are like for like when three things hold, all read from what each run keeps:

- the same day: the runs' `trace`, `days` and `day_scale_pct` are equal;
- the same site: every field of the runs' `site` is equal;
- the same GPUs: `fleet.gpus`, `fleet.gpu_min_w` and `fleet.gpu_max_w` are equal.

How fast a replay was played is not part of it: each card's tags show that.

The page opens with the latest finished replay as Replay A, and as Replay B the first other replay of the list that is like for like with it. With none, Replay B is the first other replay. A side named in the address keeps its replay, and the same rule fills the side that is not named.

Under the two lists one line (`data-compare-differs`) says how the two stand:

| The two replays | The line |
|---|---|
| Like for like, same options | "Same day, same site, same options." |
| Like for like, one reclaimed idle power | "Same day, same site. Replay A reclaimed power from idle GPUs. Replay B did not." |
| Like for like, one had an external cap | "Same day, same site. Replay A had an external cap of 2 kW. Replay B had none." |
| Like for like, two external caps | "Same day, same site. Replay A had an external cap of 2 kW. Replay B had one of 3 kW." |
| Like for like, one held a fixed cap | "Same day, same site. Replay A held every GPU at 200 W. Replay B followed the site." |
| Like for like, two fixed caps | "Same day, same site. Replay A held every GPU at 350 W. Replay B held every GPU at 125 W." |
| Different day | "Different days." |
| Different site numbers | "Different site: grid connection 5 kW in A, 8 kW in B." |
| Different GPUs | "Different GPUs: 8 in A, 4 in B." |

An option sentence names first the replay that had the option, and several follow each other in one line: the fixed cap, then idle power, then the external cap. Two replays that held the same fixed cap have no sentence for it. Two caps of one size at different hours read "Replay A had an external cap of 2 kW from 09:00 to 12:00. Replay B had one from 13:00 to 15:00." When more than one thing differs the sentences come in the order day, site, GPUs. A site number is named as its page names it: the place's limit ("rack power", "breaker", "grid connection"), "charger peak", "solar", "inverter", "battery", "reserve"; two numbers that differ are joined by "and". GPUs that differ in their range and not their number read "Different GPUs: 100 to 350 W in A, 100 to 300 W in B."

**The figures**, Replay A's value and then Replay B's: GPU energy; on an EV charging site the spare capacity used and the overshoots with the longest of each; on a solar site the downtime and the lowest battery charge; and the idle GPU-hours. The note under "GPU energy" says which replay got more and by how much, such as "Replay B: 0.9 kWh more than Replay A (3%)". It is worked out from the two values the figure shows: each replay's energy is rounded to a tenth of a kilowatt-hour first, the difference and the percentage are taken from the two rounded values, and "The same in both" is said only when those are equal. When the two replays are not like for like the note does not say which got more. It reads "Not compared: different days", "Not compared: different site" or "Not compared: different GPUs", the first that applies, and the other figures still show both values.

**The cards.** One for each replay with its day, its verdict, its options and replay length, and its graph: the power on the connection for an EV charging site, the GPUs' power and the battery for a solar site. The two cards' graphs are drawn on one scale, the larger of the two, so a line that is higher in one card is higher power.

**The last line** (`data-compare-foot`) is the one Results ends with, built by the same functions: the data's caption and its real size, with the link "Source" when the day has one. "Fixed caps are calculated, not run." is left out, since Compare shows no calculated cap: a solar card's "GPU power" graph has no dashed line for the best fixed cap, which Results draws. When the two replays' lines are equal the line is printed once, under both cards. When they differ each card has its own.

**When something cannot be read.** If the inventory manager does not answer, the page says so and asks for a reload. If the rows of one of the two replays cannot be read, the two lists and the button stay, so another replay can be chosen, and the page names the side: "Could not load Replay B's readings. Choose another replay, or reload the page."

The console keeps the rows of the last 6 finished replays it has shown, on Results or here, in memory: a finished replay's rows do not change, so changing one side reads only the replay that is new, and the two of a first visit are read at the same time.

## An external cap

A replay can follow a [power budget from outside](outside-budget.md), with the console in the place of the other system. The pages call it an external cap. There is no page for it: it is one switch under Options and a few lines on the pages a replay already has.

**On the Replay page**, "External cap" has "From" and "To", two times of day on the trace's clock, and "Watts". It opens off, with 09:00, 12:00 and 2000. "To" must be after "From" in the same day, and the watts zero or more. The cap's hours must be over an hour before the run's end, so that the result shows the limits rising again. A solar replay ends at 14:00, the time of day it starts at, so a cap that is in force at any time from 13:00 to 14:00 is refused; one that starts at 14:00 or later is fine, and its hours are at the start of each day of the run. A recorded day of charger load ends at midnight, so its cap must end by 23:00. "Start replay" says what is wrong and starts nothing otherwise.

**During the run** the console hands the cap in itself, through `BudgetService.SetBudget` with the source `replay`:

- when the replayed day reaches "From", on every day of the run;
- with an end that is what is left until "To" on the site's clock, at the run's speed: three site hours are 75 seconds when a day takes ten minutes. This is the same turning of site time into real time as for `controller.idle_after`. The cap then ends by itself;
- once for each day. A console that restarts inside the hours finds its cap and hands in no second one;
- and it ends the cap with `ClearBudget` if the run is stopped, or fails, inside the hours.

The console watches a run every 2 seconds, so the cap arrives up to a tick after "From" on the site's clock: about five site minutes late when a day takes ten minutes. It ends at "To". A cap is the last one received. One that something else set before the hours is replaced by the run's, and one set during them replaces the run's.

**The console needs the budget token** for this: `$WATTPLANE_BUDGET_TOKEN`, the inventory manager's ([outside-budget.md](outside-budget.md#the-budget-token)). The kind cluster gives it the token. Without it the switch is shown off with a line that says why, and a start with the switch on is refused.

**On Results**, under the table:

- every chart shades the hours each cap was in force, from the reading nearest its receipt to the one nearest its end;
- the chart of GPU power has a dotted line over those hours at what the cap left for the GPUs: the cap less what the servers draw without their GPUs;
- the card "External cap" has the watts, the site times in force, the time to meet it in real seconds, the readings over it of those taken under it, and what firm and flexible work kept: the energy their GPUs drew while it was in force, as a share of what they would have drawn at their highest limits. The tag is "Met" when every cap was met and no reading was over one. With several caps, one for each day of a run, the card counts them together.

The numbers are the report's ([report.md](report.md#budgets-from-outside)). Above a result, Results has one line while a cap is in force outside a run: its watts, its source and when it ends on the controller's clock. It reads the caps with `ListOutsideBudgets`, which needs no token.

## A fixed cap

A replay can hold every GPU at one limit from its first reading to its last, in place of following the site. It is the plain alternative to WattPlane, run on the same day so that Compare can set the two beside each other. It is one switch under Options.

**On the Replay page**, "Fixed cap" has the line "Holds every GPU at one limit for the whole replay." and the field "Watts". The field opens with the highest limit every GPU accepts. Under it one line (`data-fixed-range`) gives the range and, on a site with a limit, what fits: "These GPUs accept 100 to 350 W. 125 W fits under the grid connection at charger peak." What fits is one sum from the site's numbers, not a search: the limit, less the charger peak on an EV charging site, less what the servers draw without their GPUs, shared among the GPUs and rounded down. When even the lowest limit does not fit the line ends "No fixed cap fits under the grid connection at charger peak." On a solar site, and on a site with no limit stored, the line gives the range alone. With "Fixed cap" on, the page switches "Reclaim power from idle GPUs" and "External cap" off and greys them.

"Start replay" says what is wrong and starts nothing when:

- the watts are not a whole number inside the range every GPU accepts: "The fixed cap must be a number of watts from 100 to 350, the range every GPU here accepts.";
- "External cap" is on too: "A replay holds a fixed cap or follows an external cap, not both. Switch one off.";
- the site has a limit to keep and none is stored: "No grid connection is stored, so there is nothing to measure a fixed cap against.";
- the GPUs accept no limit in common: "These GPUs accept no limit in common, so one fixed cap cannot be held on all of them."

**What it stores.** For the length of the replay the run's settings hold `controller.hold_limit` at the watts and `controller.idle_release` as `off`, beside the settings every replay stores. The site controller then decides that limit for every GPU, with the reason `held` ([settings.md](settings.md#holding-one-limit)). Nothing new is kept with the run: that it held a fixed cap, and at how many watts, is read from the settings the run stored. When the replay reaches its end, is stopped or fails, the console stores the settings as they were before, as for every replay, so no limit is held afterwards. A start that fails stores them back too.

**While it runs** the running page says "Fixed cap: every GPU held at 200 W." (`data-fixed`) under its title, and Events has "Every GPU held at 200 W". A solar run keeps the lines of its supply, "Sun down. On battery" and "Sun up", and leaves out the ones that tell of a limit: "GPUs lowered to 170 W for the night" and "Sun covers the GPUs. Back to full power".

**On Results** the tag "Fixed cap 200 W" (`data-run-fixed`) stands beside the day. An EV run is judged as every EV run is, by its overshoots: a cap that fits at charger peak ends "Limit held", one that does not ends "Over the limit". A solar run has no table "Same day, three ways", no percentage on "GPU energy", which reads "Fixed cap, 200 W per GPU" instead, and no dashed line: the run did not follow the site, so there is nothing of WattPlane's to set a calculated cap against.

**On Compare** the replay's card has the tag "Fixed cap 200 W" and no idle tag, and the line under the lists says which replay held what ([Comparing two replays](#comparing-two-replays)).

## Settings

Settings lists every setting, read-only: there is no field, no button and nothing to send. They are changed with `wattplane-ctl settings` or in a program's config file ([settings.md](settings.md)).

The list is built from what `ListSettings` answers, not from a list of keys in the console, so a setting added to the inventory manager shows with no change to the console. The settings are grouped by the first part of their key: **Site** (`site.`), **Controller** (`controller.`), **GPU agents** (`agent.` and `gpu.`) and **Inventory** (`inventory.`). A first part the console does not know gets a group of its own, named after it. Each row has:

- **The setting**: its description, with the key under it in small type.
- **The value in force**, written by its kind: a duration as `2 s`, `500 ms` or `1 min 30 s`, a power as `350 W` (`12.5 kW` from 10,000 W), an energy as `32 kWh`, a percentage or points of charge as `10%`, a time of day as `07:30`, a choice as its word. "None" where a setting has no value, such as `controller.hold_limit` with no limit held.
- **Where it comes from**, in words:

| The page says | When |
|---|---|
| Stored, changed 18 Dec 2026, 15:04 UTC | A value is stored (`value`, `updated_at`) |
| Set by the replay that is running | A replay is running and the setting is one it stores for the run: `controller.battery_until`, `controller.ready_by`, `controller.hold_limit`, `controller.idle_release` and `controller.idle_after`. Also where the run took a stored value away |
| Default | Nothing is stored and the value is the key's default |
| From the site controller's config file | Nothing is stored and the controller reported a value that is not the key's default |
| From the inventory manager's config file | Nothing is stored and the inventory manager's own config gives another value than its built-in default (`default_from_config`) |
| Set in each agent's config file | Nothing is stored and no agent reports what it runs with. The value reads "Not known here", with the key's default under the words, marked as the default |
| Nothing stored | The setting has no default, and none is stored |

- **Allowed**: the range, such as `100 ms to 1 min` or `0 W or more`, or the choices, such as `off or on`. "Any" with no bound.

**What the site controller runs with.** For a setting whose default is the controller's own config file (`default_from_flag`), the inventory manager does not know the value in force. So the controller tells it: on its first tick, and on any tick where a value has changed, it calls `ControlService.ReportRunningSettings` with the value of every `controller.` setting it is running with, whether that came from a stored value, its config file or its built-in default. The inventory manager keeps them in the table `running_settings` ([database.md](database.md#running_settings)) and hands them out with `ListSettings` as `running_value` and `running_reported_at`. A report that fails is made again on the next tick and does not fail the tick. The page says "Default" when the reported value is the key's default and "From the site controller's config file" when it is not; a config file that names the default value reads "Default" too. Before the controller's first report, for example with a controller of an earlier version, its settings read "Set in the site controller's config file", like the agents'.

The node agents do not report yet. When they do, through `running_value` of the `agent.` settings, the page shows their values with no change to the console.

**GPU power limits** is a small table under the list: one row for each GPU model in the fleet, with how many GPUs have it and its lowest, highest and safe limit. The safe limit is `gpu.safe_limit` fitted into the model's range when one is stored, and otherwise the model's own, or its lowest limit when it has none. GPUs of one model that take different limits get a row each.

Neither part shows a token, a key or the database address: `ListSettings` holds none, and the install command on "Add your GPU servers" is the only place the site token is shown.

## Sign-in

There is one account and no sign-up. The email and a bcrypt hash of the password come from a Secret, never from the ConfigMap.

- A sign-in lasts 12 hours. The session is a signed cookie, `HttpOnly` and `SameSite=Lax`, and `Secure` when the browser came over HTTPS (directly, or through a proxy that sets `X-Forwarded-Proto: https`).
- Every page and every call needs a session, except sign-in, `/healthz` and the files under `/static/`. A browser without one is sent to sign-in.
- Every form carries a token tied to its session. The sign-in form carries one tied to the browser it was sent to.
- After five failed sign-ins inside a minute from one address, that address is refused for the rest of the minute, with the right password too.
- "Sign out" ends the session: its cookie is refused from then on, until the console restarts or the cookie expires, whichever is first.

To make the hash of a new password:

```sh
echo 'the new password' | wattplane-console -hash-password
```

The password must be at least 8 characters; bcrypt takes no more than 72 bytes.

The cookies are signed with `$WATTPLANE_CONSOLE_SESSION_KEY`, at least 32 characters. Changing it signs everybody out. Without it the console makes a key when it starts, so a restart signs everybody out.

## The install command

"Add your GPU servers" shows the command that puts the node agent on a cluster's GPU servers:

```
helm install wattplane-agent \
  <agent_chart> \
  --namespace wattplane --create-namespace \
  --set inventory.address=<agent_inventory> \
  --set site.token=<the site token>
```

`agent_chart` and `agent_inventory` are keys of the console's config file ([configuration.md](configuration.md#console)); the chart is `deploy/charts/wattplane-node-agent` ([node-agent-chart.md](node-agent-chart.md)). The `wattplane` chart sets both for its cluster ([install.md](install.md)). On kind the chart is the one in the repository, `./deploy/charts/wattplane-node-agent`, so the command runs from the repository's root, with `-f deploy/kind/node-agent-values.yaml` for what only kind needs.

**The site token** ties the servers to the installation: the inventory manager refuses every `AgentService` call without it. There is one for all the console's sites, since they share the GPU servers. The console makes it when the first site is created, or on the first visit to "Add your GPU servers". It is `wp_` and 20 letters or digits, made from `$WATTPLANE_CONSOLE_TOKEN_KEY` and a random nonce with HMAC-SHA256. The inventory manager keeps the nonce and the token's SHA-256 (`SiteService.EnsureSiteToken`, table `site_tokens`), never the token. So the console can show the token again after a restart, as long as its token key stays the same; with another key the page says that the token cannot be shown, and the agents keep working with the token they have. Nothing replaces the token yet.

The token travels as the gRPC metadata `authorization: Bearer <token>` over the same unencrypted connection as everything else: TLS between the agents and the inventory manager is still to come.

On kind the manifest's agents start before anybody signs in, so they carry a fixed token, `kind-only-agent-token` in the Secret `wattplane-kind-agent-token`, which the inventory manager also takes (`$WATTPLANE_AGENT_TOKEN`).

## The look

A dark side menu beside a light workspace. The colours are CSS variables in `static/console.css`: `:root` holds the workspace's, and `.menu`, which the side menu and the picture panel of the sign-in page carry, overrides them. A template names a variable and never a colour.

| What it is | Variable | Workspace | Menu |
|---|---|---|---|
| Page background | `--bg` | `#F6F7F9` | `#0F172A` |
| Card | `--card` | `#FFFFFF` | `#1A2338` |
| Raised surface: readout card, chosen tab | `--raised` | `#FFFFFF` | `#26324D` |
| Text | `--text` | `#101828` | `#F1F4F9` |
| Text, secondary | `--text-2` | `#475467` | `#B3BCCB` |
| Text, muted | `--muted` | `#667085` | `#93A0B4` |
| Text, field labels and tags | `--label` | `#344054` | `#D5DBE5` |
| Faint marks | `--faint` | `#98A2B3` | `#4A5568` |
| Line | `--line` | `rgba(16,24,40,0.10)` | `rgba(255,255,255,0.09)` |
| Line, strong: fields, outlined buttons | `--line-strong` | `rgba(16,24,40,0.18)` | `rgba(255,255,255,0.16)` |
| Line, soft: table rows, graph grid | `--line-soft` | `rgba(16,24,40,0.07)` | `rgba(255,255,255,0.06)` |
| Soft fill: tracks, tags, chosen menu item | `--soft` | `rgba(16,24,40,0.06)` | `rgba(255,255,255,0.07)` |
| Main button and its text | `--button`, `--button-text` | `#2F5FEA`, `#FFFFFF` | |
| Accent: selection, focus ring, progress | `--accent` | `#3366FF` | `#5B8CFF` |
| Accent text: links | `--link` | `#2B56D6` | `#A9C1FF` |
| Accent tint | `--accent-tint` | `rgba(51,102,255,0.08)` | `rgba(91,140,255,0.12)` |
| Good, its tint and its border | `--good`, `--good-tint`, `--good-line` | `#0B7A4B`, `rgba(11,122,75,0.08)`, `rgba(11,122,75,0.25)` | `#3DD68C` |
| Bad, its tint and its border | `--bad`, `--bad-tint`, `--bad-line` | `#D13F37`, `rgba(209,63,55,0.08)`, `rgba(209,63,55,0.40)` | |
| Warning, its tint and its border | `--warn`, `--warn-tint`, `--warn-line` | `#B25E09`, `rgba(178,94,9,0.08)`, `rgba(178,94,9,0.30)` | |
| Command block and its text | `--command`, `--command-text` | `#0F172A`, `#F1F4F9` | |
| Graph: GPUs | `--gpus` | `#3366FF` | |
| Graph: chargers; sun and battery | `--chargers`, `--sun` | `#C8841E` | |
| Graph: power over a limit, downtime | `--over` | `#D13F37` | |

Every text colour has at least 4.5 to 1 against the surface it sits on. A test (`TestNoColourOfTheOldLookIsLeft`) fails when a colour of the earlier all-dark look is back in a template, the stylesheet, a script or the Go that draws a graph.

**Surfaces and controls.** A card is white with the line, corners of 12 px and the shadow `0 1px 2px rgba(16,24,40,0.05)`. The main button is 36 px high with corners of 8 px; other buttons have no fill and the strong line, and the delete button a red line and red text. Fields are white with the strong line, 36 px high. Tags have the soft fill; "Limit held" and "No downtime" take the good colours. A chosen option of a toggle is white on the soft fill; a chosen day or site type has the accent as its line and the accent tint as its fill. The chosen item of the side menu has the soft fill and white text, and its icon takes the menu's accent. On every page with a side menu the content sits in a centred column of 1,440 px at most, and a card has 14 to 16 px of space inside its line.

**The mark** is a W whose last stroke levels out into a flat line: one path on a 32 by 32 grid, `M3 8L8 24L13 12L18 24L21.5 14H29`, with a stroke of 3.2, round caps and joins, and no fill. It is drawn in the text colour of where it sits, with "WattPlane" beside it, on the sign-in page and at the top of the side menu. `static/logo/` has it as files for light and for dark surfaces, and `favicon.svg`, the white mark on a `#2F5FEA` square, which every page links.

**Sign in** is two panels: the form on white, 540 px wide, and beside it, in the menu's colours, the line "The power and efficiency layer for GPU fleets." over `static/art/signin-picture.svg`, which is drawn from the Sunny day trace. Under 1,000 px wide the panels stack, the form first; under 600 px the picture is left out.

**Source code.** The sign-in page, beside "Docs", and the foot of the side menu, under "Docs", have the link "Source code". It leads to `source_url` of the console's config file ([configuration.md](configuration.md#console)). WattPlane is under AGPL-3.0, which has a program used over a network offer its source to its users, so a changed version sets `source_url` to its own source.

### Graphs

Every graph of the console is drawn by one piece of code: `plot.go` works the paths out, `templates/plot.html` writes the SVG and `static/plot.js` gives the readout. Its rules:

1. **Colours.** GPUs `#3366FF`. Chargers `#C8841E`. Sun and battery `#C8841E`. Power over a limit, and downtime, `#D13F37`. Nothing else in a graph is red.
2. **A series** is a line 2 px wide with round joins, and a fill under it in the same colour at about 12% strength. No solid blocks of colour.
3. **A series that holds for an hour**, such as hourly charger load, is drawn as steps, with round joins at the corners.
4. **Grid.** Horizontal hairlines at round values, solid, in the soft line colour. No vertical lines. Axis text in the muted colour at 11.5 px.
5. **A limit or a target** is a dashed line, 1.5 px, 6 on and 4 off, in the secondary text colour, across the whole plot. It is named at its end, with its number: "Grid connection 5 kW", "GPUs at full power 3.3 kW", "Best fixed cap, 195 W per GPU".
6. **Markers** are dots 9 px across with a 2 px ring in the card's colour: a red dot on the limit where each overshoot began, a dot with its value at the day's solar peak, and dots where the sun crosses the GPUs' full draw.
7. **Hover and keyboard focus give a readout:** a vertical hairline that snaps to the nearest reading, a dot on each series, and one small card with the time and then every series, its value first and its name second, keyed by a short stroke of its colour.
8. **A replay in progress** has a hairline at the site's time, labelled with it, a dot on each series, and the charger load still to come as a dotted line, 1.5 px, 2 on and 5 off, with no fill. The legend calls it "Chargers, later today".
9. **The EV day preview** draws chargers plus GPUs at full power as one whole line. What is above the limit is filled red.
10. **Text in a graph** takes a text colour, never a series colour. A graph has one vertical scale.
11. **The legend** sits at the top right: a small square for each filled series, a dotted stroke for the dotted line.
12. **"On battery"** on the solar result is a band in the soft fill behind the plot, named at its top left.

## The checks

Go tests in `internal/console` cover the pages with a console built on stand-ins for the inventory manager, the simulator and the controller; `go test ./internal/console` runs them in seconds. Among them: `TestPagesKeepToTheirWords` (none of the words the console no longer says is on any page, and each page keeps to its number of words outside the side menu, the charts and the tables: Sites 80, New site 132, Replay 181, Running 190, Results 136, Site 70) and `TestNoColourOfTheOldLookIsLeft`. `TestGarageBusiestDayIsBackUnderItsLimitWithinTenSeconds` in `internal/controller` plays the apartment garage's busiest day through the site controller on a 5 kW grid connection with a 3.5 kW charger peak, with the kind cluster's fleet and clocks, and fails if a stretch over the limit lasts more than 10 seconds.

The scripts under `hack/demo/` check the console on the kind cluster, over HTTP the way a browser would. They need the cluster; the `kind` workflow, which runs only when started by hand, has the first two.

Each script names at its top the fleet it was written for. `check-console.sh`, `check-console-sites.sh` and `check-console-replay.sh` run on the fleet that is up, the default with none, and take every number from the fleet's file in `deploy/kind/fleets`. Every other script is written for the `l40s` fleet, `make kind-up FLEET=l40s`: with another fleet up it changes nothing and says so.

| Script | make | What it checks | About |
|---|---|---|---|
| `check-console.sh` | | Sign-in, the GPUs page with each pod and class, the Settings list with the controller's reported values, a changed class label, sign-out | 2 min |
| `check-console-words.sh` | `console-words` | Every page with each of the two sites open, the stylesheet and the scripts: none of the old words and none of the old colours; the mark and the favicon; and it runs the two Go tests above | 2 min |
| `check-console-sites.sh` | `console-sites` | Sites and New site, the five types, a site of each, a charger peak above its grid connection refused, 5000 kW with its warning, two sites at once and their numbers apart, the Site page, Settings with no form, the days of the EV charging site and their source lines, the garage's busiest day ending "Limit held" with every overshoot under 10 seconds, the refusals while it runs, the same day with a fixed cap of 700 W ending "Over the limit" and of 250 W ending "Limit held", Compare of each pair with the replay that followed the site getting more GPU energy than the 250 W one, no limit held after either, the sunny day ending "No downtime", a rack, a room and a venue each replaying a day to a result with its run line, and deleting a site | 55 min |
| `check-console-modes.sh` | `console-modes` | [Limits on real GPUs](#limits-on-real-gpus), with the agent chart in recommend mode and the test-only key `test_report_real_power`: no limit changes for 30 seconds and recommendations are stored, Replay starts nothing, "Set limits" makes every GPU enforce its wanted limit, a restarted agent leaves every limit as it was, "Back to default limits" and `helm uninstall` bring every GPU to its default. Every limit is read from the driver with `nvidia-smi` | 5 min |
| `check-console-replay.sh` | `console-replay` | On Rooftop: stopped replays, the recorded day at each of the three speeds and the three-day run, each result against `wattplane-ctl report` and the simulator's `POST /hold` | 1 hour |
| `check-console-upload.sh` | `console-upload` | On Rooftop: a file made from the recorded day passes, previews the built-in day's three facts, saves, and replays within 1% of the built-in day's GPU energy with no downtime; a file breaking each rule fails with that rule's line; a file over 5 MB is refused | 15 min |
| `check-console-regions.sh` | `console-regions` | On Rooftop: the regions and their days in order, which days warn of too little sun, the week under snow, and a run of three days on each clock other than Australia's replayed to its end | 55 min |
| `check-grid.sh` | `demo-grid` | A grid connection through the controller ([demo.md](demo.md#a-site-on-a-grid-connection)), then from the console: the Site page stores a grid connection and a charger peak, and a typical weekday with an external cap runs to "Limit held" | 15 min and `make demo` |
| `check-agent-chart.sh` | | [The install command](#the-install-command) in place of the manifest's node agents, and once more with a token that is not the site's | 3 min |
| `check-install.sh` | `make demo-install` | [The install for a real cluster](install.md): the `wattplane-server` chart in a namespace of its own, its Secrets, its install command run as shown, an upgrade and an uninstall | 6 min |
| `check-live.sh` | `make demo-live` | [A real site](#a-real-site), with the `wattplane-server` chart in a namespace of its own, on either fleet with the rack's power from the fleet's file (`CHECK_LIVE_RACK_KW`), and agents on the test-only key `test_report_real_power`: a simulated site opens on Replay; a rack made as a real site opens on Live with "Fixed limit"; the controller's `/status` has the source `fixed` and the rack's power; another site is not opened or made and no replay starts, in the console and in the inventory manager; "Set limits" gives every GPU the plan's limit and holds the site against deleting; after "Stop setting limits" the site is deleted and the first one opens again. Then [a real solar site](#a-real-solar-site) on an evcc that the check starts from `EVCC_IMAGE` (`evcc/evcc:0.321.1`) on evcc's demo devices: the chart gets its address as `evcc.url` and a link as `evcc.link`, New site's box says "Connected" and "Open evcc" leads to the link, the site's `/status` has the source `evcc` and evcc's numbers, and Live shows them. The site's clock is put in the hour from 13:00, so that "Battery ready by" 16:00 is under three hours away with the battery short of the night's energy: the newest reading's rule is `night_saving`, the check prints the reading, and Events says "Saving for the night. Battery at 64%". Last the stopped inverter, with evcc reading the chart's simulator through its SunSpec hybrid inverter entry: "Battery is not set." until the Site page stores a size; the simulator is stopped, Live says "evcc has no reading from the inverter." within `supply_stale_after` plus 30 s, and every GPU goes to its safe limit; the check prints how long it took, and how long evcc went on with its last numbers; the simulator is started, and Events has "Readings are back" | 8 min |

`check-console-setup.sh` and `check-console-places.sh` went with what they checked: the steps of the first visit and the five places of "Where are your GPUs?".

## Nothing from outside

The pages load nothing from another origin, and say so to the browser with a `Content-Security-Policy`. The Geist and Geist Mono fonts are served by the console from `/static/fonts/`, with their license beside them.

## Configuration

[configuration.md](configuration.md#console) lists the config file's keys.
