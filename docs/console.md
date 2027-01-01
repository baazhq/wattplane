# Console

This page is for a person who uses WattPlane's web console. It has one section for each page: what the page is for, what its numbers mean and what its buttons do. The numbers in its examples are those of the local cluster's 32 simulated GPUs.

[Quick start](quick-start.md) brings the console up on a laptop, and [install.md](install.md) on your own GPUs. The words the pages use are in [concepts.md](concepts.md).

## Sign in

There is one account and no sign-up. Its email and password are set when WattPlane is installed ([install.md](install.md#install-the-server)). A sign-in lasts 12 hours. After five failed sign-ins inside a minute from one address, that address is refused for the rest of the minute.

To change the password, make the hash of a new one and store it in the console's Secret ([configuration.md](configuration.md#console)):

```sh
echo 'the new password' | wattplane-console -hash-password
```

The password must be at least 8 characters.

## The side menu and the tag

Inside a simulated site the menu has Replay, Results, GPUs and Site. Inside a real site it has Live in place of Replay and Results. At its foot are Settings, Docs, Source code and Sign out, and one line that says whether the site controller answers: "Controller connected" or "Controller not responding".

The box at the top names the site in use. Pressing it lists the other sites, real sites first, and "All sites". A real site is in use while its pages are open: the address of each of its pages carries the site, such as `/sites/3/live`, so two tabs can show two sites, a reload keeps the site, and choosing a site stores nothing. Under the name is a tag that says what the site and the GPUs are:

| The site in use | Its GPU servers report | The tag |
|---|---|---|
| Simulated | Simulated power | "Simulation" |
| Simulated | Real power | "Simulated site, real GPUs" |
| Real | Real power | "Live" |
| Real | Simulated power | "Live site, simulated GPUs" |

Whether the GPUs are real is not a switch. Every node agent reports whether it reads its GPUs' power or works it out, and the console goes by that. With simulated and real servers connected at once the console says "Simulated and real GPU servers are connected. Remove one kind." and no replay starts.

## Get started

An install with no site and no GPU server opens here. "Simulation" shows the two commands of the [quick start](quick-start.md). "Real GPUs" has the button "Add your GPU servers". Once a server reports or a site exists, Sites takes its place.

## Sites

A site is a name, a type and its numbers, with its own replays. A card has the site's name and type, three numbers, its last replay with its result, and "Open". "New site" makes another.

"Real sites" come first, then "Simulated sites". A real site's card shows "Limit now", "GPU power" and "GPUs", whether limits are set or only recommended, and "Live". It says "Waiting for servers", with the button "Add GPU servers", until a server reports, "Starting" until the site's loop has answered once, and what is missing when a reading is. Any number of real sites run at once, each on its own GPU servers ([live.md](live.md#many-real-sites)).

The simulated sites share the GPU servers that belong to no real site, so one of them is open at a time and one replay runs at a time. While a replay runs the other simulated sites stay closed, and a box above the cards names the site it runs on, with a link to the running replay. A strip under the title says what the GPUs are, such as "The 32 GPUs here are simulated. Nothing real is touched."

A replay and the real sites do not touch each other: a replay starts while real sites are live, and changes no limit of theirs.

## New site

**Simulated or real** is the first choice, and it never changes afterwards. "Simulated site" replays a recorded day and reads nothing real. "Real site" follows the site's power as it is now. A real site is made beside the sites that exist, and asks for its "Time zone", the site's own clock.

**Site type**, in two groups:

| Group | Type | It asks for |
|---|---|---|
| The limit is fixed | Data center rack | Name, Rack power (kW) |
| | Room or closet | Name, Breaker (amps), Voltage, Supply, Breaker share (%) |
| | Temporary venue | The same as a room |
| The limit moves | EV charging site | Name, Grid connection (kW), Charger peak (kW) |
| | Solar + battery | Name, Solar (kW), Inverter (kW), Battery (kWh), Reserve (%) |

A room and a venue show the breaker's sum as it is typed, such as "16 A × 230 V × 80% = 2.9 kW for your GPUs and servers" ([rack-room-venue.md](rack-room-venue.md#the-breakers-sum)). With "Real site" chosen, "EV charging site" cannot be chosen and carries the tag "Simulated sites only".

Each number must be above 0, the reserve from 0 to 50, and the name from 1 to 60 characters. A charger peak above its grid connection is refused.

**One check line** under the fields of a simulated site compares the numbers with your GPUs as you type, such as "32 GPUs and their servers draw 14.4 to 30.4 kW. At charger peak, 16 kW is left for them." It turns into a warning when the site goes over at charger peak, when the limit never holds the GPUs back, or when a kW field holds 1,000 or more. It turns into an error, and the form is refused, when the place's limit is below what the GPUs and servers draw at their lowest. A new real site has no servers yet, so New site has no such line for it: its Site page has it once servers report.

**A real Solar + battery site** has other fields, because evcc reads the moving numbers ([evcc.md](evcc.md)):

| Field | What it is |
|---|---|
| Inverter (kW) | The most the site can deliver at one time |
| Battery power (kW) | The most the battery gives at one time |
| Reserve (%) | The share of the battery never used. It must be typed |
| Battery must last until | The time from which the sun alone carries the GPUs at full power, as HH:MM, such as 07:30. It can be left empty |
| Battery ready by | The time by which the battery should hold the night's energy, as HH:MM. At least an hour after the first. It can be left empty |
| Battery (kWh) | The total the battery can store. Asked only when evcc gives no size for the battery |
| evcc address | Where this site's evcc answers, such as `http://192.168.1.20:7070`. It must be typed. "Check" reads it once |

Beside them the box "Inverter and battery" says what WattPlane reads from evcc: "Connected" with "Solar now", "Battery now" and "Battery size"; "Not found yet" when evcc has no inverter or no battery; "Not working" when evcc could not start a device; "Not answering"; or "Not checked yet" before an address is checked. "Create site" makes the site whatever the box says: the site reads nothing until its evcc answers.

"Create site" opens Replay on a simulated site, and on a real one the site's "Add GPU servers".

## Replay

Replay is where a recorded day is chosen and started on a simulated site.

**The data**, on the left: a toggle for the source, a caption that says what was measured, where, how often and under which licence, with a link to the source, and the days of that source. A Solar + battery site lists regions: Australia, Nordics, Central Asia, then "Your data". An EV charging site lists "Apartment garage" and "Fast charging", then "Your data". A rack, a room or a venue replays one day on which nothing else draws on the connection. [datasets.md](datasets.md) has every day.

**The chosen day**, on the right: three figures, one chart, and one line that says how much the day is resized for this site, such as "The recorded site peaks at 24 kW, the same as this site. Shown at its real size."

| Site | Figure | What it is |
|---|---|---|
| EV charging | Highest charger load | The day's highest reading, at the site's charger peak |
| EV charging | Charger energy | The chargers' energy over the day |
| EV charging | Over the limit at full power | The hours in which the chargers plus the servers and GPUs at full power are above the grid connection |
| Solar + battery | Solar peak | The day's highest output, on the site's solar size |
| Solar + battery | Solar energy | The day's output |
| Solar + battery | Sun covers the GPUs | The first and last time the sun gives at least what the GPUs and servers draw at full power |

A warning, "Too little sun for this site", shows when the day's solar energy is less than the GPUs and servers need in 24 hours at their lowest ([solar-battery.md](solar-battery.md#how-large-the-panels-must-be)).

**The bar at the foot** has "One day replays in" with 5 min, 10 min, 20 min and Real time, "Options" and "Start replay". Options holds three switches:

- **Reclaim power from idle GPUs.** Idle GPUs give up their power for this replay ([concepts.md](concepts.md#idle-gpus)).
- **External cap**, with From, To and Watts: a cap between two times of the replayed day, handed in the way other software would ([external-cap.md](external-cap.md)). Its hours must end over an hour before the replay does, so that the result shows the limits rising again.
- **Fixed cap**, with Watts: every GPU is held at one limit for the whole replay, in place of following the site. One line gives the range the GPUs accept and, on a site with a limit, the cap that fits: "These GPUs accept 200 to 700 W. 250 W fits under the grid connection at charger peak." A replay holds a fixed cap or follows an external cap, not both.

**Start replay** starts nothing while another replay runs, while no GPU is working, or, on real GPUs, while limits are recommended only: the page then says "Limits are recommended only." with the link "Set limits". A Solar + battery replay starts at 14:00 with a full battery and stores the two times of the battery plan from the chosen day. An EV charging replay starts at 00:00 of the recorded day. When a replay ends or is stopped, every setting it changed is put back.

## Upload your own data

"Upload your own data" on Replay takes a file of your own readings. The file is CSV with a header and then one reading a line: a time such as `2025-03-01 12:00:00` in the site's local time, and the power at that time. An empty power is a missing reading. A file may be up to 5 MB.

| Site | Header | The power is |
|---|---|---|
| Solar + battery | `time,solar_kw` or `time,solar_w` | The solar output |
| EV charging site | `time,charger_kw` or `time,charger_w` | The charger load |

The page checks the file and shows each check passed or failed on its own line:

1. **Evenly spaced.** The readings are in time order, and every gap is a multiple of the gap they have most often. That gap divides a day evenly and is from 4 seconds to 5 minutes for solar output, or to 1 hour for charger load.
2. **A full day.** The readings fall on midnight and cover at least one day from midnight to midnight. The first full day is used.
3. **No gap.** That day has every reading.
4. **Within the site.** No reading is below zero. A solar reading above the site's solar size fails, and so does a charger reading above the site's charger peak. The line says to change the number on the Site page or to check the file.

When all four pass, the page previews the day as Replay shows one. "Save and use this data" keeps it, and Replay opens with it chosen under "Your data". Every site of the type it fits lists it. A file that passed waits an hour to be saved.

## Running

The page of the replay that is running. To the right of the title are the site's time, the progress and "Stop". Its numbers reload every 2 seconds, and a closed browser changes nothing: the replay runs on.

| Site | Figure | What it is |
|---|---|---|
| EV charging | Charger load | The meter's newest reading |
| EV charging | Available to GPUs | The grid connection less the charger load |
| EV charging | GPU power | What the servers and GPUs draw, with its share of full power |
| EV charging | Overshoots | How many so far, and the longest in seconds |
| Solar + battery | Solar | The day's sun on the site's solar size |
| Solar + battery | Battery | The charge, with "Rising" or "Falling about 4% an hour" |
| Solar + battery | GPU power | As above |
| Solar + battery | Downtime | The time without power so far |

The chart "Power" stacks chargers and GPUs under the grid connection, with the charger load of the hours ahead as a dotted line. On a Solar + battery site it draws the GPUs' power with the nights shaded. "GPUs" has one row a GPU: the work on it, firm or flexible, a bar of its share of full power, and its limit now. "Events" lists the moments of the day, newest first, such as "Charger load rose to 17 kW", "Flexible GPUs lowered to 237 W", "Under the limit again after 4 s", "Saving for the night. Battery at 40%" or "Site down. Battery at its reserve".

## Results

Results shows the last replay of the open site that ran to its end. A stopped replay does not replace it.

**The verdict** is a headline and one sentence, on a band that is green when the site held and red when it did not.

| Site | Headline | When |
|---|---|---|
| EV charging | Limit held | The site was never over its grid connection, or every overshoot ended within 10 seconds |
| EV charging | Over the limit | Otherwise |
| Solar + battery | No downtime | The site had power through the whole replay |
| Solar + battery | Down for 2 h | The battery reached its reserve |

**Four figures.** On an EV charging site: GPU energy with its share of full power, Spare capacity used, Overshoots with the longest, and Firm work with flexible work under it. On a Solar + battery site: GPU energy with "29% more than the best fixed cap", Downtime with what full power would have had, Lowest battery with its time, and Firm work. Firm work and flexible work are each the energy that kind of work got, as a share of what its GPUs take at full power for the whole replay.

An overshoot starts at the first reading at which the chargers, the servers and the limits the GPUs enforce are together above the grid connection, and ends at the first reading back under it. Its length is counted in real seconds, because WattPlane reacts as fast on a real site as in a replay. Under the table: "Counted on the limits the GPUs enforce, not on what they drew. The chart shows what they drew."

**The chart and the table.** EV charging: "Power through the day" with a red dot where each overshoot began, and the table "Overshoots". Solar + battery: "Through the day" with GPU power, Battery and Solar as tabs, and the table "Same day, three ways": WattPlane, the best fixed cap and full power, each with its GPU energy and its downtime. The two fixed caps of that table are calculated by the simulator, not run, and the page says so. A replay that had idle GPUs, an external cap or a fixed cap of its own is not set against them.

**Workloads** lists each workload with its energy, the hours it held a GPU and the hours it was idle, when the replay had idle GPUs ([report.md](report.md#energy-by-workload)).

The line above the foot says what the replay ran on, such as "Simulation. 32 × H100. One day replayed in 10 min." It is kept with the replay. "How these numbers are worked out" leads to [charging-site-numbers.md](charging-site-numbers.md).

## Compare

Once the open site has two finished replays, "Compare" on Results sets two of them side by side, as Replay A and Replay B. Each list has the site's last 20 finished replays with their day, when they started and their options.

One line under the lists says how the two stand: "Same day, same site. Replay A held every GPU at 250 W. Replay B followed the site.", or what differs: "Different days.", "Different site: grid connection 40 kW in A, 50 kW in B." Two replays are like for like when the day, the site's numbers and the GPUs are the same. Only then does the note under "GPU energy" say which replay got more, and by how much. Otherwise it reads "Not compared", with the reason.

Each replay has a card with its verdict, its options and its graph. The two graphs are drawn on one scale.

## Live

Live is the page of a real site. It reloads every 2 seconds and shows the limit, "GPU power", "Overshoots" today, the chart "Power today", up to eight GPUs with their limits, and the day's newest events. In Recommend only it shows "WattPlane wants" in place of the overshoots, because nothing is set. A real Solar + battery site shows "Solar", "Battery", "GPU power" and "Lowest battery".

Live shows one site: its own servers, limit and events, and nothing of another site. While an [external cap](external-cap.md) is in force for the site, Live has the figure "External cap" with its end and who sent it, a dashed line on the chart, and "External cap" top right. Until a new site's loop has answered once, Live says "Starting".

[live.md](live.md#what-live-says-when-a-number-is-missing) has the table of what Live says when a number is missing.

## GPUs

Every server and GPU of the site in use that reports. For each GPU: the pod on it, firm or flexible, how much of the GPU is in use, "Working" or "Idle for 35 min", the limit it enforces now, and the lowest limit of the last replay. A GPU with no pod reads "No work" and counts as flexible. A server that stopped reporting stays in the table, marked "not reporting". The tag "Released" marks an idle GPU whose power was reclaimed, and "Limit refused" one whose driver refused the last limit.

On real GPUs a bar above the table says what WattPlane does:

| The bar | It says | Its button |
|---|---|---|
| Recommend only | "Nothing is set on these GPUs.", and what WattPlane wants | "Set limits" |
| Setting limits | "WattPlane sets the limit of 32 GPUs." | "Stop setting limits" |
| Back to default limits | "Putting 3 GPUs back to their default limit." | None |

In Recommend only the table has the column "Wants": the limit WattPlane would set.

## Add your GPU servers

"Add servers" on GPUs opens this page, and so does "Create site" of a real site. It shows the command that installs the node agents, with the site's token in it, and lists each server found with its GPUs, their limit range, "Reporting" or "Not reporting", and its mode. On real GPUs it says "Starts in Recommend only. It reads your GPUs and sets nothing.", and shows the command that removes the agents. For a real site it says whose token it is, and has two choices: "A cluster of its own", and "A cluster shared with other sites", which adds the command that labels the site's servers and installs under a name and a node selector of the site's own. [install.md](install.md#several-real-sites) has the rest.

## Set limits

The page before any limit reaches a real GPU. It names the servers, the GPUs, their limit range, the safe limit every GPU falls to if WattPlane stops, and how to undo. On a real site it names the site, as in "Set limits on Lab rack's 8 GPUs", and no other site changes. "Set limits" turns it on, and the agents follow within a few seconds. "Keep Recommend only" changes nothing.

## Stop setting limits

Two choices. "Leave limits as they are": each GPU keeps the limit it has now. "Back to default limits": each GPU returns to its default, and the page warns when the GPUs at their defaults can draw more than the site gives. Either way the site ends in Recommend only. On a real site the page names the site, and only its GPUs are put back.

## Site

The name and numbers of the site in use, its type as a tag, "Save" and "Delete site". On a simulated site a change is used from the next replay, and on a real site from the next reading. A real site also has its "Time zone", the switch "Reclaim power from idle GPUs", and the part "External cap": the cap in force with its end and who sent it, or "None in force", the site's cap token with "Show" and "Copy", and the command that sends a cap ([external-cap.md](external-cap.md#the-token)). A real Solar + battery site has its "evcc address" with "Check": a site with none stored gets it here, and its next reading is good.

"Delete site" opens a page that says what goes and what stays. The site, its numbers and its replays are deleted. The other sites, the GPU servers, the site's token, uploaded data and every other setting stay. It cannot be undone. A site is not deleted while a replay runs on it, or while limits are being set on real GPUs.

A real site's page says other things. The site, its settings, its two tokens and its history go: every reading, limit and event. Every other site stays as it is. The GPU servers themselves leave WattPlane with the site, and are added to another site with that site's command. It is not deleted while limits are being set on its GPUs.

## Settings

Every setting, read-only: its description, the value in force, where that value comes from, and the range it allows. Settings are changed with `wattplane-ctl` or in a program's config file ([settings.md](settings.md)). For a real site the page says whose settings they are, such as "Lab rack's settings.", and names the command with the site's id: `wattplane-ctl --site 3`. Under the list, "GPU power limits" has one row for each GPU model: how many, and its lowest, highest and safe limit.
