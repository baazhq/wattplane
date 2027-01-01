# Console design

This page is for a person who changes the console. It holds what the user guide leaves out: the paths, the rules for words and numbers, the look with its sizes and colours, and the checks. [../console.md](../console.md) says what each page is for and is not repeated here.

The console is `wattplane-console`, one program in the same image as the others. Its code is `internal/console`: the pages' handlers, the templates in `templates/`, and the stylesheet, scripts, fonts and pictures in `static/`. It keeps nothing on its own disk: it reads the fleet from the inventory manager, keeps each site and each replay there, and asks the site controller and the simulator how they are.

## The pages

| Path | Page |
|---|---|
| `/sign-in` | Sign in |
| `/sites` | Sites: one card a site, "Open" and "New site". Where sign-in and `/` lead. With no site and no GPU server it is [Get started](../console.md#get-started) |
| `/sites/new` | New site: the site type, the name and the type's numbers |
| `/live` | Live: the open site when it is [a real site](../live.md). Its numbers reload every 2 seconds |
| `/replay` | Replay a day on the open site: the data, the chosen day, and "Start replay". While a replay runs it opens `/replay/run` |
| `/replay/run` | The replay that is running. Its numbers reload every 2 seconds. When the run reaches its end the page opens Results |
| `/replay/upload` | Upload your own data: a file of readings, what the console found in it, and "Save and use this data" |
| `/results` | Results: the last replay of the open site that ran to its end. Until one has, "No replay yet" and the button "Replay a day" |
| `/results/compare` | Compare: two finished replays of the open site beside each other. "Compare" on Results opens it once the site has two |
| `/gpus` | Every server and GPU the inventory manager lists. The numbers reload every 5 seconds |
| `/gpus/add` | Add your GPU servers: the install command and the servers found. The table reloads every 5 seconds |
| `/gpus/set-limits` | [Set limits](../console.md#set-limits): the page before any limit reaches a real GPU. On real GPUs only |
| `/gpus/stop-limits` | [Stop setting limits](../console.md#stop-setting-limits), with its two choices. On real GPUs only |
| `/site` | Site: the open site's name and numbers, its type as a tag, "Save" and "Delete site" |
| `/site/delete` | [Delete site](../console.md#site): what goes and what stays, and the button that deletes it |
| `/settings` | [Every setting](../console.md#settings), read-only, and the GPU power limits. No form |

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
| External cap | An [external cap, a power budget from outside](../external-cap.md) |
| Reclaim power from idle GPUs | `controller.idle_release` ([settings.md](../settings.md#idle-gpus)) |

The command line, the settings' keys, the API and the logs keep their own names.

**Numbers.** A number, a space and its unit: "5 kW", "32 kWh", "155 W", "4 s"; percent has no space. kW for the site, W for one GPU, kWh for energy, one decimal at most. The site's time is written 17:40. How long WattPlane took to react is in seconds of the wall clock.

## What Start replay does

On a solar site, in order:

1. Refuses if a run is going: one replay at a time. A replay that something else left running on the simulator is stopped first. It also refuses, and says so on the Replay page, while no GPU is working: no GPU with a pod reports use at or above `controller.idle_below`, as the site controller's `GET /status` gives it, or 5% when the controller does not answer. Such a run would only show GPUs at their idle power. A fleet where only some GPUs are idle starts as always.
2. Keeps a run against the open site: the trace, the speed, the site's numbers, and the settings it changes as they are stored now and as the run stores them: `controller.battery_until`, `controller.ready_by`, `controller.hold_limit`, `controller.idle_release` and `controller.idle_after`.
3. Stores `controller.hold_limit` as empty, `controller.battery_until` as the quarter hour at or after the trace first reaches the fleet's full draw, and `controller.ready_by` by the rule of [settings.md](../settings.md#ready-for-the-night). Both times come from the trace at 100%, also when later days are scaled: a site's settings are made for a clear day. For the recorded day on the kind cluster they are 07:30 and 14:30. A day that never reaches the fleet's full draw stores `battery_until` as the quarter hour at or after its highest sun and no `ready_by`; so does a day whose rule gives a `ready_by` less than an hour after `battery_until`. Then the day rule stays off.
4. Stores `controller.idle_release` as the switch says, and `controller.idle_after` as 30 minutes of site time at the run's speed, never less than two controller ticks ([settings.md](../settings.md#idle-gpus)).
5. With "Fixed cap" on, stores `controller.hold_limit` as the watts typed and `controller.idle_release` as `off` instead (`controller.hold_limit`).
6. Starts the simulator's replay at 14:00 with full batteries.

A trace with a `# days` line runs for that many days, each at its level of the `# day_scale_pct` line. A trace whose rows cover several days is a recording of its run: N + 1 days of rows for `# days: N`. The run's `controller.battery_until` and `controller.ready_by` are worked out from day 1 alone, and do not change by day.

**The times are stored on the controller's clock.** The two times are worked out on the trace's own clock, its `# clock` line, and the controller reads them on its `site.time_zone`, which its `GET /status` gives. The console stores the time of day the same moment has on the controller's clock: 08:00 of a Tashkent day (`+05:00`) is stored as 13:00 for a controller on `Australia/Brisbane`. If the controller does not answer, the run does not start.

On an EV charging site:

1. The same refusals.
2. A run of a recorded day starts at 00:00, the day's first reading, and runs to midnight, or to the midnight after the week's last day. The day with nothing else on the connection starts at 14:00 and covers 24 site hours, on a UTC clock and today's date: it is not a recording.
3. During the run `controller.battery_until` and `controller.ready_by` are stored empty, since a grid connection has no battery to pace, and come back when it ends.
4. **Before the run starts the console brings the GPUs under the limit.** Between replays the simulator plays a solar site, on which the GPUs can sit at limits the connection cannot carry: a run started from there would open over the limit in a way that says nothing about the day replayed. When the servers and the limits the GPUs enforce are together above the grid connection, "Start replay" stores `controller.hold_limit` at the GPUs' lowest limit and waits, at most 15 seconds, until they are at or under it or as low as they go. It then starts the simulator's replay and only after that stores the run's settings, which remove the hold. With the fleet under the limit already, or no limit stored, nothing is held and the run starts at once.
5. With "Fixed cap" on, the run's settings hold `controller.hold_limit` at the watts typed and `controller.idle_release` as `off`, so the hold of step 4, if there was one, is replaced by the run's own when the replay has started (`controller.hold_limit`).

**The console watches the run itself**, every 2 seconds, so a closed browser changes nothing. A run finishes when the site time of its readings has moved 24 hours for each of its days since its first reading. Then, and on "Stop", and when the simulator has not answered for 30 seconds or says it is no longer replaying, the console ends the simulator's replay, stores the run's settings as they were stored before the run, and keeps how the run ended: finished, stopped or failed, with its numbers. If one of those calls fails it tries again at the next look. A console that restarts picks its running run up again, and reads the run's rows again from the inventory manager.

The run's numbers are worked out by the code that writes a replay's report (`internal/report`), from the same rows: the supply readings, the decisions and the GPU samples stored between the run's start and its end.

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

## The site token and the install command

"Add your GPU servers" shows the command that puts the node agent on a cluster's GPU servers:

```
helm install wattplane-agent \
  <agent_chart> \
  --namespace wattplane --create-namespace \
  --set inventory.address=<agent_inventory> \
  --set site.token=<the site token>
```

`agent_chart` and `agent_inventory` are keys of the console's config file ([configuration.md](../configuration.md#console)); the chart is `deploy/charts/wattplane-node-agent`. The `wattplane-server` chart sets both for its cluster ([../install.md](../install.md)). On kind the chart is the one in the repository, `./deploy/charts/wattplane-node-agent`, so the command runs from the repository's root, with `-f deploy/kind/node-agent-values.yaml` for what only kind needs.

**The site token** ties the servers to the installation: the inventory manager refuses every `AgentService` call without it. There is one for all the console's sites, since they share the GPU servers. The console makes it when the first site is created, or on the first visit to "Add your GPU servers". It is `wp_` and 20 letters or digits, made from `$WATTPLANE_CONSOLE_TOKEN_KEY` and a random nonce with HMAC-SHA256. The inventory manager keeps the nonce and the token's SHA-256 (`SiteService.EnsureSiteToken`, table `site_tokens`), never the token. So the console can show the token again after a restart, as long as its token key stays the same; with another key the page says that the token cannot be shown, and the agents keep working with the token they have. Nothing replaces the token yet.

The token travels as the gRPC metadata `authorization: Bearer <token>` over the same unencrypted connection as everything else ([../install.md](../install.md#what-it-does-not-do)).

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

**Source code.** The sign-in page, beside "Docs", and the foot of the side menu, under "Docs", have the link "Source code". It leads to `source_url` of the console's config file ([configuration.md](../configuration.md#console)). WattPlane is under AGPL-3.0, which has a program used over a network offer its source to its users, so a changed version sets `source_url` to its own source.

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
| `check-console-modes.sh` | `console-modes` | [Limits on real GPUs](../install.md#recommend-only-set-limits-and-putting-limits-back), with the agent chart in recommend mode and the test-only key `test_report_real_power`: no limit changes for 30 seconds and recommendations are stored, Replay starts nothing, "Set limits" makes every GPU enforce its wanted limit, a restarted agent leaves every limit as it was, "Back to default limits" and `helm uninstall` bring every GPU to its default. Every limit is read from the driver with `nvidia-smi` | 5 min |
| `check-console-replay.sh` | `console-replay` | On Rooftop: stopped replays, the recorded day at each of the three speeds and the three-day run, each result against `wattplane-ctl report` and the simulator's `POST /hold` | 1 hour |
| `check-console-upload.sh` | `console-upload` | On Rooftop: a file made from the recorded day passes, previews the built-in day's three facts, saves, and replays within 1% of the built-in day's GPU energy with no downtime; a file breaking each rule fails with that rule's line; a file over 5 MB is refused | 15 min |
| `check-console-regions.sh` | `console-regions` | On Rooftop: the regions and their days in order, which days warn of too little sun, the week under snow, and a run of three days on each clock other than Australia's replayed to its end | 55 min |
| `check-grid.sh` | `demo-grid` | A grid connection through the controller ([demo.md](../ev-charging.md)), then from the console: the Site page stores a grid connection and a charger peak, and a typical weekday with an external cap runs to "Limit held" | 15 min and `make demo` |
| `check-agent-chart.sh` | | [The install command](../console.md#add-your-gpu-servers) in place of the manifest's node agents, and once more with a token that is not the site's | 3 min |
| `check-install.sh` | `make demo-install` | [The install for a real cluster](../install.md): the `wattplane-server` chart in a namespace of its own, its Secrets, its install command run as shown, an upgrade and an uninstall | 6 min |
| `check-live.sh` | `make demo-live` | [A real site](../live.md), with the `wattplane-server` chart in a namespace of its own, on either fleet with the rack's power from the fleet's file (`CHECK_LIVE_RACK_KW`), and agents on the test-only key `test_report_real_power`: a simulated site opens on Replay; a rack made as a real site opens on Live with "Fixed limit"; the controller's `/status` has the source `fixed` and the rack's power; another site is not opened or made and no replay starts, in the console and in the inventory manager; "Set limits" gives every GPU the plan's limit and holds the site against deleting; after "Stop setting limits" the site is deleted and the first one opens again. Then [a real solar site](../evcc.md) on an evcc that the check starts from `EVCC_IMAGE` (`evcc/evcc:0.321.1`) on evcc's demo devices: the chart gets its address as `evcc.url` and a link as `evcc.link`, New site's box says "Connected" and "Open evcc" leads to the link, the site's `/status` has the source `evcc` and evcc's numbers, and Live shows them. The site's clock is put in the hour from 13:00, so that "Battery ready by" 16:00 is under three hours away with the battery short of the night's energy: the newest reading's rule is `night_saving`, the check prints the reading, and Events says "Saving for the night. Battery at 64%". Last the stopped inverter, with evcc reading the chart's simulator through its SunSpec hybrid inverter entry: "Battery is not set." until the Site page stores a size; the simulator is stopped, Live says "evcc has no reading from the inverter." within `supply_stale_after` plus 30 s, and every GPU goes to its safe limit; the check prints how long it took, and how long evcc went on with its last numbers; the simulator is started, and Events has "Readings are back" | 8 min |

`check-console-setup.sh` and `check-console-places.sh` went with what they checked: the steps of the first visit and the five places of "Where are your GPUs?".

## Nothing from outside

The pages load nothing from another origin, and say so to the browser with a `Content-Security-Policy`. The Geist and Geist Mono fonts are served by the console from `/static/fonts/`, with their license beside them.
