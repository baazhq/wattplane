# Web console

`wattplane-console` serves WattPlane's pages: sign-in, the result of the last replay, the GPUs of the site, and a day of sun replayed on the site. It is one program in the same image as the others. It keeps nothing on its own disk: it reads the fleet from the inventory manager, keeps each replay it runs there, and asks the site controller and the simulator how they are.

## On the kind cluster

`make kind-up` starts the console with the rest of the site. Then:

```sh
make console
```

forwards local port 8090 to it, prints `http://localhost:8090` and runs until Ctrl-C. `WATTPLANE_CONSOLE_PORT` picks another local port.

The development cluster has one account, in the Secret `wattplane-console` of `deploy/kind/wattplane.yaml`:

| | |
|---|---|
| Email | `admin@example.com` |
| Password | `wattplane-dev` |

That account is for the kind cluster only. `hack/demo/check-console.sh` signs in with it and checks the pages against the cluster; the `kind` workflow runs it. `make console-replay` (`hack/demo/check-console-replay.sh`) runs replays from the Replay page: stopped ones, the recorded day at each of the three speeds and the three-day run. After each run that reaches its end it checks the Overview against `wattplane-ctl report` and the simulator's `POST /hold`. It takes a little over an hour, and is the workflow's job `console-replay`. `hack/demo/check-console-setup.sh` goes through [the first visit](#the-first-visit) on a fresh cluster: it creates the site, waits for the servers, changes the battery on Settings and replays the recorded day at speed 288, then checks that the run played on the changed battery and that the step bar is gone. It takes about 7 minutes; the `kind` workflow runs it after `check-console.sh`. `hack/demo/check-agent-chart.sh` runs [the install command](#the-install-command) in place of the manifest's node agents, and once more with a token that is not the site's, then puts the manifest's agents back. It takes about 3 minutes; the `kind` workflow runs it last.

## The pages

| Path | Page |
|---|---|
| `/sign-in` | Sign in |
| `/` | Overview: the result of the last replay that ran to its end. Until one has, it says that there is none yet |
| `/create-site` | Create your site: [where the GPUs are](#where-are-your-gpus), the numbers that place has, and the site's name. Only while the site has no name; after that it opens Settings |
| `/gpus/add` | Add your GPU servers: the install command and the servers found. The table reloads every 5 seconds |
| `/gpus` | Every server and GPU the inventory manager lists: the GPU's model and range of limits, the pod on it as `namespace/name`, the pod's class, how much of the GPU is in use, whether it is working or idle, and the limit the GPU enforces now. The numbers reload every 5 seconds |
| `/replay` | Choose a day to replay, and start it. While a replay runs it opens `/replay/run` |
| `/replay/upload` | Bring your own data: upload a file of solar readings, see what the console found in it, and save it to replay |
| `/replay/run` | The replay that is running. Its numbers reload every 2 seconds. When the run reaches its end the page opens the Overview |
| `/settings` | The site's name and sizes, the install command again, and [every setting](#all-settings), read-only |
| `/settings/delete` | [Delete this site](#deleting-the-site): what goes and what stays, and the button that deletes it |

On every page the sidebar shows the site's name ("Site" until it has one), how many GPUs on how many servers are listed, and "Controller running" while the site controller answers its `/healthz`, "Controller not answering" when it does not.

On the GPUs page:

- A GPU with no pod reads "No work" and counts as flexible. A pod without the label `wattplane.baaz.dev/class: firm` is flexible too.
- The line above the table reads "No replay running. Every GPU is at full power." only when both are true. Otherwise it says how many GPUs enforce a limit below their highest. A replay is running when the simulator's `GET /state` says so, whoever started it.
- A server whose agent has stopped reporting stays in the table, marked "not reporting".
- "Use now" is the use of the GPU's latest sample, in percent.
- "State" is "Working", or "Idle" with how long: "Idle for 35 min". Which GPUs are idle and since when comes from the site controller's `GET /status` (`idle_gpus`), so it follows `controller.idle_below`. While a replay runs the time is site time: the real time at the replay's speed. A time under a minute is left out. If the controller does not answer, a GPU whose use is below 5% reads "Idle" with no time.
- A GPU whose power was released ([settings.md](settings.md#idle-gpus)) has the tag "Released" beside its limit.
- "Lowest in the last replay" is the lowest limit the GPU enforced in the last replay that ran to its end, from the GPU samples stored during it. It shows a dash until one has, and for a GPU that was not part of it.

The GPUs page has "Add servers" in its top bar, which opens `/gpus/add`.

## The first visit

Until a replay has run to its end, sign-in opens the first of these steps that is not done, and the pages of the steps show a bar of the four at the top:

| Step | Page | Done when |
|---|---|---|
| 1. Create site | `/create-site` | the site has a name |
| 2. Add servers | `/gpus/add` | one server reports |
| 3. Choose data | `/replay` | a run has started |
| 4. Run | `/replay/run` | a run has finished |

So sign-in opens `/create-site` while the site has no name, then `/gpus/add` while no server reports, then `/replay/run` while a run is going and `/replay` otherwise. A step is ticked when it is done, whichever page shows the bar: on kind the servers report before the site has a name, so "Add servers" is ticked on "Create your site". Once a run has finished the bar is gone for good and sign-in opens Overview. If the inventory manager does not answer, sign-in opens Overview and the pages show no bar.

Only sign-in leads to a step. A browser that is signed in already opens the page it asks for, so on a new kind cluster an old session lands on Overview of a site that nobody created: the sidebar reads "Site", which is what a site with no name is called. Overview then says so at its top, with a link to "Create your site". On kind the session key is the same on every cluster, so a session from a deleted cluster is still good for its 12 hours.

**"Create your site" opens with [where the GPUs are](#where-are-your-gpus).** The rest of this section is about a solar and battery site.

**The site's name and sizes** are settings of the settings store, five for a solar and battery site ([settings.md](settings.md#the-site)): `site.name`, `site.pv_peak`, `site.rated_ac`, `site.battery_capacity` and `site.battery_reserve`. "Create your site" fills the four sizes in from the simulator's `GET /site`, so that on kind nobody has to type them; the name is left empty. The pages take kW, kWh and percent and store watts, watt-hours and percent. Each size must be above 0, the reserve from 0 to 50, and the name from 1 to 60 characters on one line; a form with a value that is not right stores nothing and says under each such field what is wanted.

Settings shows the same five values. "Save changes" stores them; "Discard" opens the page again with the stored values. A change takes effect at the next replay: from then on the console sends the stored sizes with every `POST /replay` and `POST /hold`, in place of the simulator's own. A size that is not stored is the simulator's. The other values of the simulator's `replay.site`, such as the battery's charge and discharge power and the losses, stay as configured, and so do the controller's reserve margin and night allowance.

### All settings

Under the site form and the install command, Settings lists every setting of the site, read-only: there is no field, no button and nothing to send. They are changed with `wattplane-ctl settings` or in a program's config file ([settings.md](settings.md)).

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

Neither part shows a token, a key or the database address: `ListSettings` holds none, and the install command above them is the only place the site's token is shown.

### Deleting the site

At the foot of Settings, "Delete site" opens `/settings/delete`. That page says what is deleted and what is kept, and its own "Delete site" button does it; "Cancel" goes back to Settings. Nothing is removed before that second button. The console then opens "Create your site", and the first visit starts again with its step bar.

The console calls `SiteService.DeleteSite`, which in one transaction removes:

- every stored setting whose key starts with `site.`: the name, the place, the sizes of the power source and the connection limit
- every replay run with its result (table `replay_runs`), so the Overview is empty again

It keeps the GPU servers and what they reported, the site's token (so the servers keep reporting with the install command they have, and "Add servers" is ticked at once), the data a person uploaded, and every setting outside `site.`.

While a replay is running the page shows no button and says to stop the replay first; the inventory manager refuses the call too (`FAILED_PRECONDITION`), and nothing is removed. It cannot be undone: the page says so.

**Add your GPU servers** lists the servers `ListNodes` gives: the GPUs of each by model, the range of limits per GPU, and "Reporting" or "Not reporting". With no server the table reads "Waiting for the first server". "Continue to data" opens the Replay page once one server reports; until then it is greyed out. The page shows [the install command](#the-install-command), as Settings does. "Copy" puts it on the clipboard, and is hidden where the browser has no clipboard.

## Replaying a day

The Replay page lists the traces of the simulator's trace directory that have a `# region` line ([mock-and-query.md](mock-and-query.md#replaying-a-day)). A file without one, such as `sample-day.csv`, is a test file and is not shown. The row of regions shows only when the traces come from more than one: Australia, Nordics and Central Asia in that order, then any other region, then "Your data" once a day has been [brought](#bring-your-own-data). In a region recorded data comes first (`# kind: recorded`), then data worked out from weather records (`# kind: weather`), then scaled days and any calculated day. Of one kind the place nearest the equator comes first, then the sunniest day, then a day before a run of several days made from it; recordings of several days follow a place's days, the shorter run first and the sunnier of two as long. Each day carries a tag from its `# kind`: "Recorded", "From weather records" or "Calculated". A run made by replaying one day, scaled, carries its number of days.

A trace with a `# source_url` line names the page of the dataset it was made from. The page's last line, and the last line of the Overview after a run of it, end with the link "Original dataset", which opens that page in a new tab. Only a plain `https` address is linked. [third-party.md](third-party.md#data) lists every trace file with its source and licence.

A trace with a `# note` line says something about its days that its rows do not: the note follows the line under the title. "Seven March days under snow", Helsinki's week of 6 March 2018, has almost no output on any of its days, and reads "Seven recorded days, from 6 March 2018 to 13 March 2018. Snow on the modules on every day."

The simulator's image ships runs made from real data only: recorded, or worked out from weather records. The calculated clear-sky days it once had are gone. A file with `# kind: calculated` is still read if one is put in the trace directory: it reads "Calculated for a clear sky. A real day has clouds and gives less." under its title, which is its name and its city. In the list it shows its city and date, with the country when the region has days of more than one place. The page's last line is made from its place, `# latitude`, date and `# panel_tilt_degrees`.

A run worked out from weather records (`# kind: weather`, [mock-and-query.md](mock-and-query.md#runs-worked-out-from-weather-records-central-asia)) has its name and its city as its title, and under it its days and dates and then "Hourly output worked out by PVGIS from satellite and weather records for these dates. Not a recording of a plant." In the list it shows its city before its dates. The page's last line names PVGIS, the place, its latitude and the tilt of the panels, and says the data is not measured; the Overview's last line after a run of it repeats the sentence above.

**Too little sun.** When the day's solar energy, its full-sun hours times the site's solar peak, is less than the fleet's lowest draw over 24 hours, every server's base power plus every GPU's lowest limit, a warning says both numbers. On the kind cluster the runs of several days whose days give less on average have it: the two shortest of the dullest Australian runs, Helsinki's measured March and December runs, both of Tashkent's December runs and Astana's.

For the chosen day the page shows, all from the simulator's `GET /traces`, `GET /traces/{name}/series` and `GET /site` with the stored sizes in place of its own, and the fleet from `ListNodes`:

- "Full-sun hours": the hours the day would give at full output.
- "Sun is up": the first and last time with output.
- "Sun alone runs every GPU": the first and last time the trace's sun, on the site's solar peak, is at or above the fleet's full draw. The fleet's full draw is every server's base power plus every GPU's highest limit; the dashed line on the chart is that draw.
- Speed: "20 min", "10 min" and "5 min" for one day are the speeds 72, 144 and 288.

A trace with a `# days` line runs for that many days, each at its level of the `# day_scale_pct` line. Its chart shows the hours the run replays, from its start, with a line at each midnight.

A trace whose rows cover several days is a recording of its run: N + 1 days of rows for `# days: N`. Its page reads "N recorded days, from <date> to <date>" under its name, the chart draws every day's own rows, and each day of the run has a tile with that day's own full-sun hours and peak, worked out from its rows. In the list it shows its dates and the mean full-sun hours of its days. The warning for too little sun compares the mean of its days. The run's `controller.battery_until` and `controller.ready_by` are still worked out from day 1 alone, and do not change by day. The nights that the running page and the result shade run from each day's own last output to the next day's first.

**Release power from idle GPUs.** The switch above "Start replay" decides `controller.idle_release` for the run: on stores `on`, off stores `off`, whatever is stored. It opens as the setting is stored. The console does not choose the workloads: what runs on the GPUs is what the cluster runs. On kind, `hack/demo/usage.sh mixed` applies the mixed workloads and `hack/demo/usage.sh` changes their use through the site's day ([demo.md](demo.md#idle-gpus-give-up-their-power)).

**Apply a budget from outside.** The switch under the idle one has two times of day and a number of watts. See [A budget from outside](#a-budget-from-outside).

**Start replay** does this, in order:

1. Refuses if a run is going: one replay at a time. A replay that something else left running on the simulator is stopped first. It also refuses, and says so on the Replay page, while no GPU is working: no GPU with a pod reports use at or above `controller.idle_below`, as the site controller's `GET /status` gives it, or 5% when the controller does not answer. Such a run would only show GPUs at their idle power. A fleet where only some GPUs are idle starts as always.
2. Keeps a run: the trace, the speed, the site's sizes, and the settings it changes as they are stored now and as the run stores them: `controller.battery_until`, `controller.ready_by`, `controller.hold_limit`, `controller.idle_release` and `controller.idle_after`.
3. Stores `controller.hold_limit` as empty, `controller.battery_until` as the quarter hour at or after the trace first reaches the fleet's full draw, and `controller.ready_by` by the rule of [settings.md](settings.md#ready-for-the-night). Both times come from the trace at 100%, also when later days are scaled: a site's settings are made for a clear day. For the recorded day on the kind cluster they are 07:30 and 14:30. A day that never reaches the fleet's full draw stores `battery_until` as the quarter hour at or after its highest sun and no `ready_by`; so does a day whose rule gives a `ready_by` less than an hour after `battery_until`. Then the day rule stays off.
4. Stores `controller.idle_release` as the switch says, and `controller.idle_after` as 30 minutes of site time at the run's speed, never less than two controller ticks ([settings.md](settings.md#idle-gpus)).
5. Starts the simulator's replay at 14:00 with full batteries, as the demo does.

A run with a budget from outside keeps its two times and its watts too, and hands the budget in later, when the replayed day reaches the first time.

**The times are stored on the controller's clock.** The two times are worked out on the trace's own clock, its `# clock` line, and the controller reads them on its `site.time_zone`, which its `GET /status` gives. The console stores the time of day the same moment has on the controller's clock: 08:00 of a Tashkent day (`+05:00`) is stored as 13:00 for a controller on `Australia/Brisbane`. This was the smaller of the two changes the brief offered; the other was a stored time-zone setting. If the controller does not answer, the run does not start. `hack/demo/check-console-regions.sh` (`make console-regions`, the workflow's job `console-regions`, about 55 minutes) checks the regions and their order, which days have the warning, that the week under snow says so, and replays a run of three days on each clock other than Australia's to its end at speed 288: `fmi-helsinki-2017-06-22-3-days-recorded.csv` (`+02:00`), `pvgis-tashkent-2023-06-15-3-days-weather.csv` (`+05:00`) and `pvgis-almaty-2023-06-02-3-days-weather.csv` (`+06:00`), with the `battery_until` each stores worked out again from the first day of its file and its clock.

**The console watches the run itself**, every 2 seconds, so a closed browser changes nothing. A run finishes when the site time of its readings has moved 24 hours for each of its days since its first reading. Then, and on "Stop replay", and when the simulator has not answered for 30 seconds or says it is no longer replaying, the console ends the simulator's replay, stores the run's settings as they were stored before the run, and keeps how the run ended: finished, stopped or failed, with its numbers. If one of those calls fails it tries again at the next look. A console that restarts picks its running run up again, and reads the run's rows again from the inventory manager.

The run's numbers are worked out by the code that writes the demo's report (`internal/report`), from the same rows: the supply readings, the decisions and the GPU samples stored between the run's start and its end.

On the running page:

- "What WattPlane is doing now" is picked from the latest reading: the site is dark; the controller is saving for the night; the sun covers the whole load; the sun covers part of it; or it is night. One more text covers the minutes in which the sun already carries the whole load and the GPUs are still on their way up.
- "What has happened" lists the run's moments, newest first, each with its site time. "The sun could no longer carry the load" is listed once for each time the sun goes from carrying the fleet's full draw to less.
- "What has happened" also has a line each time a GPU is released and each time a released GPU wakes, from the controller's decisions with the reasons `idle_release` and `idle_wake`: "reserved has done no work for 30 minutes. Its GPU's limit is down to 100 W, and the power it held went to working GPUs." and "reserved is working again. Its GPU's limit is back up to 225 W." A GPU with no pod is named by its number and server. A GPU that was already at its lowest limit when it was released gets no line, because no decision was made for it.
- The sun at a reading is the trace's, on the site's solar peak. What the inverters report is what the site took, which is less than the sun gives when the batteries are full.
- The charge "the night needs" is the reading's night need as a share of the batteries' capacity, plus the reserve and the controller's reserve margin. The margin is the one the controller's `GET /status` gives, so a margin set in its config file counts.
- "Battery" is "Holding steady" when the charge moved less than half a point an hour over the last 30 site minutes and is not full.

- While a budget from outside is in force, one more line under "What WattPlane is doing now" gives its watts, its source, when it ends on the site's clock and whether it is met. "What has happened" has a line when a budget arrives, when it is met, with the seconds that took, and when it ends.

After a run was stopped or failed, the Replay page says so in one line. A run that reached its end shows on the Overview.

## Bring your own data

"Bring your own data" on the Replay page opens `/replay/upload`. The file is CSV with the header `time,solar_kw`, then a reading a line: a time such as `2025-03-01 12:00:00` in the site's local time, and the solar power at that time in kW. An empty power is a missing reading. A file may be up to 5 MB.

The console checks the file and shows each check passed or failed on its own line. A check that cannot be made until one before it passes shows as not checked.

1. **Evenly spaced**: the readings are in time order, and every gap is a multiple of the gap they have most often, which is from 4 seconds to 5 minutes and divides a day evenly. A larger gap is a missing reading, which check 3 counts.
2. **A full day**: the readings fall on midnight and cover at least one day from midnight to midnight. The first full day is used.
3. **No gap**: that day has every reading.
4. **Within the panels**: no reading in the file is below zero, and none is above the site's solar peak (`site.pv_peak`, or the simulator's). When one is above, the line says to change the panel size in Settings or to check the file.

When all four pass the page previews the day the way the Replay page shows one: the same three facts and the same chart, from the readings divided by the solar peak. "Save and use this data" turns the day into a trace file: each reading divided by the solar peak; `# source:` naming the file; `# name:` the file's name; `# region: Your data`; `# kind: recorded`; `# clock:` the offset at noon that day of the site controller's `site.time_zone`, from its `GET /status`, so that the times the run stores are on the controller's clock. The inventory manager keeps it (`SaveTrace`, table [`saved_traces`](database.md#saved_traces)) and the Replay page opens with it chosen. A file that passed waits to be saved in the console's memory for an hour; a console that restarted in between asks for it again.

Saved days show under the region "Your data", which appears once one exists, after the simulator's regions. A run of a saved day is kept with the trace `saved:` and its id, and the console sends the day's content in `POST /replay` and `POST /hold` as `trace_content`, with `trace_name` set to that name so that the simulator's `GET /state` names it. A day on a clock that changes for daylight saving keeps the offset of its noon all day.

`hack/demo/check-console-upload.sh` (`make console-upload`) makes a file from the recorded day, its fractions times the site's 10 kW at its own times, and checks that it passes, previews the built-in day's three facts, saves, and replays at speed 288 within 1% of the built-in day's GPU energy with no dark time; then that a file breaking each rule fails with that rule's line, and that a file over 5 MB is refused. It is the last step of the workflow's `console-replay` job, about 15 minutes.

## The result

The Overview shows the last run that reached its end. A stopped or failed run does not replace it.

**One way of working the numbers out.** The console reads the run's rows from the inventory manager with `report.Fetch` and works every number out with `report.Summarize`, the code behind `wattplane-ctl report`. The run's window is from the time its first supply reading was read (`read_at`) to the time its last was: a reading with no site time is of the scenario the simulator served just before or after the replay and is left out, and so are the samples and decisions stored before that first time or after the last. An export of that window, which ends 1 µs after the last reading so that it holds it, gives the same numbers:

```sh
wattplane-ctl export -from <first read_at> -to <last read_at + 1 µs> -label run -out run
wattplane-ctl report run
```

**The comparison is calculated, not run.** When a run reaches its end the console asks the simulator's `POST /hold` twice, for the run's trace, days, day scales, site sizes, fleet and reserve margin: once with every GPU at its highest limit ("Full power"), once with no limit, which gives the best fixed limit: the highest one that keeps the site up with the charge at least the margin above the reserve. Both answers are kept with the run. If the simulator does not answer then, the Overview asks again when it is opened, at most every 30 seconds, and until it has them it says that the comparison is not worked out yet. `POST /hold` takes every GPU alike, so a fleet of mixed GPUs is compared at the mean of their lowest and of their highest limits.

On the page:

| On the page | From |
|---|---|
| The headline | No dark time: "The site stayed up all night.", or "through all N nights" for a run of several days. Otherwise "The site was dark for N hours." and when the battery first reached its reserve |
| "Time without power" | The run's dark time. 24 bars, each a 24th of the run: one hour of a day, three hours of three days. A bar is red if the site was dark at any time in it. Under it, the dark time of full power |
| "Energy to the GPUs" | The energy the GPUs drew. The tag is how much more that is than with the best fixed limit |
| "Energy to firm work" | The energy drawn by GPUs with firm work; the tag compares it with the energy of the other GPUs. Each bar is a class's energy as a share of what its GPUs would draw at their highest limit for the whole run. Left out when the GPUs are of one class |
| "Lowest battery charge" | The lowest charge and its site time. The tag is the reserve |
| The chart | "GPU power" with a dashed line at the best fixed limit times the number of GPUs; "Battery", the charge, with a dashed line at the reserve; "Sun", the trace on the site's solar peak with each day's scale. Every night is shaded. Moving the pointer shows the nearest reading |
| "The same day, three ways" | The run, the best fixed limit and full power. "calculated" marks the two that come from the site model |
| The last line | That the fixed limits are calculated; "This run used simulated GPUs." when `simulated_gpus` of the console's config file is true, as on kind; and the trace's `# source` |

**Where the energy went.** Under the other cards, a run whose samples name pods has one more: the workloads of [the report](report.md#energy-by-workload), largest energy first, each with its class, its energy as a bar against the largest, its share, the hours it held a GPU and the hours it was idle. "No workload" is the GPUs with no pod. Above the list is one figure, "Idle GPU-hours". There are no prices.

**A run with idle GPUs is not compared with a fixed limit.** `POST /hold` takes every GPU to work all the time, at its limit. So when a run had idle GPU-hours, from 0.05, the least the figure shows as more than none, the Overview leaves out "Best fixed limit", "Full power", the percentage on "Energy to the GPUs" and the dashed line, and the panel beside the chart, so the chart takes the full width. The "Energy to the GPUs" card says why: "Not compared with a fixed limit: this run had idle GPUs." The "Where the energy went" card also says what the idle GPUs drew, and that a lower limit saves no energy on an idle GPU: the gain of releasing it is the power handed to working GPUs.

**A run that followed a budget from outside is not compared with a fixed limit either.** The fixed limits are worked out from the site's own supply and know nothing of the budget. The Overview leaves the comparison's panel out, as for a run with idle GPUs, and its "Energy to the GPUs" card says "Not compared with a fixed limit: this run followed a budget from outside." It shows the card "Budget from outside" and the hours in force on the charts, see [A budget from outside](#a-budget-from-outside).

Each card carries the number as `wattplane-ctl report` prints it in a `data-exact` attribute, which is what `hack/demo/check-console-replay.sh` compares.

## Where are your GPUs?

"Create your site" opens with that question, and the site's form on Settings has it too. A person knows where their GPUs are, not how the software sees a site. The answer decides which power source the site has, what the form asks for and how the pages name the limit. It decides nothing else: the site controller never reads the place, only what the place stores as the site's kind and connection limit.

| Place | The line under it | Site kind | What it asks for |
|---|---|---|---|
| Data centre rack | A rack with a set amount of power. | grid | "Power for the rack, kW" |
| Room or closet | An office, a lab or a comms room on a wall circuit. | grid | The breaker, see below |
| Temporary venue | A stadium, a studio or an event, on the power you are given. | grid | The breaker |
| Shared connection | Vehicle chargers or a building on the same connection. | grid | "Connection limit, kW" |
| Solar and battery | Panels and a battery, through an inverter. | solar and battery | The four sizes, as before |

The fields under the question follow the choice. A place stores `site.place` and its site kind together ([settings.md](settings.md#the-place)).

**A room and a venue are asked for the breaker**, which is what a person there can read off the panel:

- "Breaker, amps"
- "Voltage", with no value filled in: it differs by country. For a three-phase supply it is the voltage between phases.
- "Supply": single-phase or three-phase. The form opens on single-phase.
- "Share of the breaker to use, %", 80 to begin with, with the help "A load that runs all day is usually kept to 80% of the breaker. Check the rule where you are."

The console works the limit out and shows the sum under the fields as the person types, such as "16 A × 230 V × 80% = 2.9 kW for your GPUs and servers":

| Supply | The limit |
|---|---|
| Single-phase | amps × volts × share |
| Three-phase | 1.732 × volts between phases × amps × share |

It stores the four inputs, so the form opens with them again, and the result as `site.connection_limit`, rounded to a watt: 16 A at 230 V on one phase at 80% is 2,944 W, and 32 A at 400 V on three phases at 80% is 17,736 W. Amps or volts at or below zero and a share outside 1 to 100 are refused, with a line under the field, and nothing is stored.

**A site with no place stored keeps working.** It is shown as the place that matches its kind: a solar site as "Solar and battery" and a grid site as "Shared connection". So is a run kept before places were.

**The pages name the limit for the place.** Everything on [the pages of a grid site](#a-site-on-a-grid-connection) is the same, with these words:

| Place | The limit is called | The result's tag when it held |
|---|---|---|
| Data centre rack | Rack power | Stayed under the rack's power |
| Room or closet | Breaker | Stayed under the breaker |
| Temporary venue | Breaker | Stayed under the breaker |
| Shared connection | Connection limit | Stayed under the connection limit |

For a room or a venue the number shown as "Breaker" is the share of the breaker in use, the connection limit, not the breaker's full rating. A rack, a room and a venue have nothing else on the connection, so their pages speak of the servers and the GPUs against the limit and leave the other load out of the sentences; the "Other load" tile stays and reads what the meter reports.

On the Replay page every grid place shows the line about the day with nothing else on the connection, with the speed, the idle switch and the budget window. Recorded days of other load, for a shared connection only, come with a later step.

`make console-places` (`hack/demo/check-console-places.sh`) checks on the kind cluster that each of the five places can be chosen on "Create your site" and stores its place and kind, the two sums above, that a rack of 3 kW runs a replay whose result says "Stayed under the rack's power", that a site with no place stored opens as "Solar and battery" and `make demo` still passes, and that a room changed to a shared connection keeps its run, labelled "Room or closet". About 15 minutes and the time of `make demo`.

## A site on a grid connection

A site can take its power from a grid connection in place of solar panels and a battery ([grid-site.md](grid-site.md)). The console shows such a site with its own words and numbers; a solar site's pages are as they were.

**Create your site and Settings** ask [where the GPUs are](#where-are-your-gpus). Four of the five places are on a grid connection; each asks for what a person there knows and stores `site.kind=grid` and `site.connection_limit` in watts. A shared connection has one number, "Connection limit, kW", with the help "The most your GPUs, servers and everything else on this connection may draw together." It must be above 0. A solar site stores `site.kind=solar_battery` with its four sizes. What another place asked for stays stored, so switching back brings it up again. Changing the place keeps the past runs: every run is kept with the place it was replayed on, and the Overview and the Running page show it as a label, such as "Solar and battery" or "Room or closet".

**Replay** has no list of days on a grid site. One line says what the day is: "This day has nothing else on the connection: the other load is 0 W from start to end, so the connection limit is all there is to share between the servers and their GPUs." Under it are the connection limit, the other load, and what the servers and GPUs draw at full power and at their lowest. The speed, the idle switch and the [budget window](#a-budget-from-outside) are the ones of a solar replay. A run starts at 14:00 and covers 24 site hours, on a UTC clock and today's date: the day is not a recording. During the run `controller.battery_until` and `controller.ready_by` are stored empty, since a grid connection has no battery to pace, and come back when it ends.

**Before a grid run starts the console brings the GPUs under the limit.** Between replays the simulator plays a solar site, on which the GPUs can sit at limits the connection cannot carry: a run started from there would open with readings over the limit that say nothing about the day replayed. When the servers and the limits the GPUs enforce are together above the connection limit, "Start replay" stores `controller.hold_limit` at the GPUs' lowest limit and waits, at most 15 seconds, until they are at or under it or as low as they go. It then starts the simulator's replay and only after that stores the run's settings, which remove the hold. The limit held before the run comes back when it ends, like the run's other settings. With the fleet under the limit already, or no limit stored, nothing is held and the run starts at once.

**A shared connection lists recorded days of other load.** Its Replay page has a card "Other load on the connection" in place of that line. A row of choices names what shares the connection: "Nothing else", then each `# use` of [the recorded days](grid-site.md#recorded-days-of-other-load) the simulator has, where a solar site has its regions. A use lists its days, the single days before the week, each tagged "Recorded" with its source's step ("Recorded · Hourly", "Recorded · 1 min"). The chosen day's shape is drawn as a solar day's is, each reading flat until the next, with three tiles (the other load at its highest, its energy, and what the limit leaves at that moment) and a dashed line at the connection limit when it fits. The page's last line names the source and links its dataset. A run of a recorded day starts at 00:00, the day's first reading, and runs to midnight, or to the midnight after the week's last day; a budget from outside must end by 23:00. A rack, a room and a venue have nothing else on them and keep the one line.

Settings and "Create your site" ask a shared connection for one more number, "Other load at its peak, kW", with the help "Scales the recorded day to the size of what shares your connection." It is stored as `site.other_load_peak` in watts; left empty, none is stored, and "Start replay" on a recorded day says to set it.

A grid site with no connection limit stored can still be replayed: the page says that none is stored, and the run shows every GPU at its safe limit.

**Running** has four tiles in place of the sun and the battery: the limit, named for the place ("Connection limit" on a shared connection), "Other load", "Left for compute" (the limit less the other load) and "GPU power". They come from the site controller's newest reading. "What WattPlane is doing now" says what the connection leaves and where the GPUs are held to stay under it.

**The result** has four cards:

| Card | What it shows |
|---|---|
| Readings over the limit | "0 of N" with a tag named for the place, such as "Stayed under the connection limit", or the number that were over, how many spells they came in and how long the longest lasted. Over means that the other load, the servers and the limits the GPUs enforced were together above the connection limit at that reading |
| Energy to GPUs | What the GPUs drew over the run, and under it what they take at full power for the whole run |
| Energy to firm work | As on a solar run |
| Share of spare power used | Of the energy the connection had left after the other load, the share the GPUs and their servers used |

One chart, "Power on the connection", stacks the other load and compute under a line at the connection limit, with the hours of a budget from outside shaded. Under it, a run that went over has the table "Spells over the limit": one row for each spell, with when it started on the site's clock, how long it lasted in site time, its readings and the most it was over by. A spell starts at the first reading over the limit and ends at the first reading back under it. After a run of a recorded day of other load the page's last line says so, with the source's step, the peak it was scaled to, the source and a link to its dataset. There are no Battery and Sun tabs, no comparison with a fixed limit and no empty panel in its place: a fixed limit is compared against a battery running out, which a grid connection does not have. The numbers are the ones `wattplane-ctl report` prints for the run ([report.md](report.md#a-run-on-a-grid-connection)), and are kept with the run ([database.md](database.md#replay_runs)).

**The Overview** of a grid site shows, above the last result, the same state as the Running page's tiles, from the site controller's `/status`. When the controller reads a meter and no connection limit is stored, a line at the top says so: "No connection limit is stored for this site, so WattPlane cannot tell what the connection may carry and holds every GPU at its safe limit. Set the connection limit in Settings."

`make demo-grid` checks these pages on the kind cluster, over HTTP ([demo.md](demo.md#a-site-on-a-grid-connection)).

## A budget from outside

A replay can follow a [power budget from outside](outside-budget.md), with the console in the place of the other system. There is no page for it: it is one switch and a few lines on the pages a replay already has.

**On the Replay page**, "Apply a budget from outside" has "From" and "To", two times of day on the trace's clock, and "Watts". It opens off, with 09:00, 12:00 and 2000. "To" must be after "From" in the same day, and the watts zero or more. A replay ends at 14:00, the time of day it starts at, and the budget's hours must be over an hour before that, so that the result shows the limits rising again: a budget that is in force at any time from 13:00 to 14:00 is refused. One that starts at 14:00 or later is fine; its hours are at the start of each day of the run. "Start replay" says what is wrong and starts nothing otherwise.

**During the run** the console hands the budget in itself, through `BudgetService.SetBudget` with the source `replay`:

- when the replayed day reaches "From", on every day of the run;
- with an end that is what is left until "To" on the site's clock, at the run's speed: three site hours are 75 seconds when a day takes ten minutes. This is the same turning of site time into real time as for `controller.idle_after`. The budget then ends by itself;
- once for each day. A console that restarts inside the hours finds its budget and hands in no second one;
- and it ends the budget with `ClearBudget` if the run is stopped, or fails, inside the hours.

The console watches a run every 2 seconds, so the budget arrives up to a tick after "From" on the site's clock: about five site minutes late when a day takes ten minutes. It ends at "To".

A budget is the last one received. One that something else set before the hours is replaced by the run's, and one set during them replaces the run's.

**The console needs the budget token** for this: `$WATTPLANE_BUDGET_TOKEN`, the inventory manager's ([outside-budget.md](outside-budget.md#the-budget-token)). The kind cluster gives it the token. Without it the switch is shown off with a line that says why, and a start with the switch on is refused.

**On the running page**, the line and the log lines described [above](#replaying-a-day).

**On the result**:

- every chart shades the hours each budget was in force, from the reading nearest its receipt to the one nearest its end;
- the chart of GPU power has a dotted line over those hours at what the budget left for the GPUs: the budget less what the servers draw without their GPUs;
- the card "Budget from outside" has the watts, the site times in force, the time to meet it in real seconds, the readings over it of those taken under it, and what firm and flexible work kept: the energy their GPUs drew while it was in force, as a share of what they would have drawn at their highest limits. The tag is "Met" when every budget was met and no reading was over one. With several budgets, one for each day of a run, the card counts them together;
- the comparison with the fixed limits is left out, with a line that says why.

The numbers are the report's ([report.md](report.md#budgets-from-outside)).

**On the Overview, outside a run**, one line at the top says when a budget from outside is in force: its watts, its source and when it ends on the controller's clock. It reads the budgets with `ListOutsideBudgets`, which needs no token.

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

"Add your GPU servers" and Settings show the command that puts the node agent on a cluster's GPU servers:

```
helm install wattplane-agent \
  <agent_chart> \
  --namespace wattplane --create-namespace \
  --set inventory.address=<agent_inventory> \
  --set site.token=<the site's token>
```

`agent_chart` and `agent_inventory` are keys of the console's config file ([configuration.md](configuration.md#console)); the chart is `deploy/charts/node-agent` ([node-agent-chart.md](node-agent-chart.md)). On kind the chart is the one in the repository, `./deploy/charts/node-agent`, so the command runs from the repository's root, with `-f deploy/kind/node-agent-values.yaml` for what only kind needs.

**The site's token** ties the servers to the site: the inventory manager refuses every `AgentService` call without it. The console makes it when the site is created, or on the first visit to "Add your GPU servers" or Settings of a site created before tokens existed. It is `wp_` and 20 letters or digits, made from `$WATTPLANE_CONSOLE_TOKEN_KEY` and a random nonce with HMAC-SHA256. The inventory manager keeps the nonce and the token's SHA-256 (`SiteService.EnsureSiteToken`, table `site_tokens`), never the token. So the console can show the token again after a restart, as long as its token key stays the same; with another key the pages say that the token cannot be shown, and the agents keep working with the token they have. A site has one token; nothing replaces it yet.

The token travels as the gRPC metadata `authorization: Bearer <token>` over the same unencrypted connection as everything else: TLS between the agents and the inventory manager is still to come.

On kind the manifest's agents start before anybody creates a site, so they carry a fixed token, `kind-only-agent-token` in the Secret `wattplane-agent-token`, which the inventory manager also takes (`$WATTPLANE_AGENT_TOKEN`).

## Nothing from outside

The pages load nothing from another origin, and say so to the browser with a `Content-Security-Policy`. The Geist and Geist Mono fonts are served by the console from `/static/fonts/`, with their license beside them.

## Configuration

[configuration.md](configuration.md#console) lists the config file's keys.
