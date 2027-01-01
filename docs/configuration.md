# Configuration

This page lists every key of every program's config file. It is for a person who installs WattPlane and wants to know what a chart value ends up as, and for a person who runs a program by hand.

Every WattPlane program is configured the same way, in three layers. The Helm charts fill them in ([install.md](install.md)).

| Layer | Holds | Where it lives | Changed by |
|---|---|---|---|
| **Config file** | What the program connects to, where it runs, and what each setting starts with | One YAML file per program, named by `-config`. In a cluster, a ConfigMap of its own | A deploy. The program reads it once, at start |
| **Secrets** | Passwords and tokens: the database URL, the BMC's account, the console's account and keys, the site's token | A Kubernetes Secret, mounted as a file or handed over as an environment variable | A deploy |
| **Settings** | Timings, the limit mode, the safe limit, the margin | Postgres, behind the inventory manager's `SettingsService` | A person, while everything runs. See [Settings](settings.md) |

A stored setting wins over the config file for as long as it is stored. Removing it brings the file's value back.

## Rules every config file follows

- **One file per program**, with every input in it. A deployment passes `-config` and nothing else.
- **A key the program does not know is an error at start.** A misspelt key is never silently ignored.
- **Durations** are written like `2s`, `500ms` or `1m30s`. **Power** is in watts, in a key that ends in `_watts`.
- **Secrets come from a Secret.** A password reaches a program as an environment variable or a mounted file, filled from a Kubernetes Secret, so the ConfigMap holds none. The database URL has `database.url_file` and `$WATTPLANE_DATABASE_URL`; the BMC account has `$WATTPLANE_REDFISH_USERNAME` and `$WATTPLANE_REDFISH_PASSWORD`. The console's account has `$WATTPLANE_CONSOLE_EMAIL`, `$WATTPLANE_CONSOLE_PASSWORD_HASH` and `$WATTPLANE_CONSOLE_SESSION_KEY`, and its token key `$WATTPLANE_CONSOLE_TOKEN_KEY`. The node agent's site token is `$WATTPLANE_SITE_TOKEN`, and the inventory manager's extra agent token `$WATTPLANE_AGENT_TOKEN`. The BMC's `username` and `password` keys exist for running by hand.
- **A key left out has its default.** An empty file is valid.
- **Flags still work, for running a program by hand.** A flag given on the command line wins over the file. A flag that is not given does not.

With Helm, a chart's `values.yaml` holds the same keys under each program's name, and the chart renders them into that program's ConfigMap. `deploy/kind/wattplane.yaml` is laid out the same way without Helm: a ConfigMap per program, and a Secret for the database URL.

The command line tools, `wattplane-ctl` and `wattplane-query`, are run by a person and take flags only.

## Inventory manager

`wattplane-inventory-manager -config inventory-manager.yaml`

```yaml
listen: ":9090"
database:
  url_file: ""
  migrate: true
report_interval: 2s
node_stale_after: 5s
limits_valid_for: 15s
```

| Key | Default | What it does | Flag | Also a setting |
|---|---|---|---|---|
| `listen` | `:9090` | gRPC listen address | `-listen` | no |
| `database.url_file` | none | File that holds the Postgres connection URL, a mounted Secret. Without it, `$WATTPLANE_DATABASE_URL`. One of the two is required. The URL carries the password, so there is no key for the URL itself | `-database-url` takes the URL | no |
| `database.migrate` | `true` | Apply pending schema changes at start | `-migrate` | no |
| `report_interval` | `2s` | How often agents are told to report | `-report-interval` | `agent.report_interval` |
| `node_stale_after` | `5s` | How long after its last report a node counts as stale | `-stale-after` | `inventory.node_stale_after` |
| `limits_valid_for` | `15s` | How long limits stay in force after the site controller's last tick | `-limits-valid-for` | `inventory.limits_valid_for` |

Every `AgentService` call must carry a site's token, which the console makes for each site ([console.md](console.md#add-your-gpu-servers)). The token says which site the server belongs to. `$WATTPLANE_AGENT_TOKEN`, from a Secret, is one more token the inventory manager takes for the simulated side, for a cluster whose agents start before anybody creates a site, such as the kind cluster. It has no key in the file. Leave it unset on a real site.

Every `BudgetService` call must carry a cap token. A real site's is made by the console and shown on its Site page. The simulated side's is `$WATTPLANE_BUDGET_TOKEN`, from a Secret, with no key in the file. With its token an energy management system sets an [external cap](external-cap.md#the-token), which the API calls a budget, for that site alone. It must not be the same as `$WATTPLANE_AGENT_TOKEN`: the inventory manager does not start if it is. Without it the simulated side takes no external cap.

## Site controller

`wattplane-controller -config controller.yaml`

```yaml
inventory: localhost:9090
listen: ":8080"
inverters:
  addresses:
    - localhost:5020
  unit: 1
  timeout: 3s
site:
  time_zone: UTC
poll_interval: 2s
supply_stale_after: 15s
margin_watts: 0
min_raise_watts: 5
raise_cooldown: 2s
reserve_margin_pct: 0
night_allowance_pct: 0
idle_release: false
idle_below_pct: 5
idle_after: 5m
outside_budget_required: false
evcc:
  url: ""
  timeout: 3s
```

| Key | Default | What it does | Flag | Also a setting |
|---|---|---|---|---|
| `inventory` | `localhost:9090` | Address of the inventory manager | `-inventory` | no |
| `listen` | `:8080` | HTTP listen address for `/healthz`, `/status` and `/evcc/check` | `-listen` | no |
| `inverters.addresses` | `[localhost:5020]` | Modbus TCP addresses of the simulator, which a simulated site is read from over SunSpec. At least one | `-addrs`, comma-separated | no |
| `inverters.unit` | `1` | Modbus unit ID, 0 to 247 | `-unit` | no |
| `inverters.timeout` | `3s` | How long to wait for one request to the simulator | `-timeout` | `controller.inverter_timeout` |
| `site.time_zone` | `UTC` | The time zone the simulated side keeps its clock in, and a real site with no `site.time_zone` stored ([settings.md](settings.md)), as an IANA name such as `Australia/Brisbane`. An offset such as `+10:00` is not accepted. The program carries its own copy of the time zone database | `-site-time-zone` | no |
| `poll_interval` | `2s` | How often to read the site's power and decide limits | `-poll-interval` | `controller.poll_interval` |
| `supply_stale_after` | `15s` | How long after the last good reading the supply counts as stale | `-stale-after` | `controller.supply_stale_after` |
| `margin_watts` | `0` | Watts held back from the supply before it is shared among the GPUs | `-margin-w` | `controller.margin` |
| `min_raise_watts` | `5` | The smallest raise of a GPU's limit worth making | `-min-raise-w` | `controller.min_raise` |
| `raise_cooldown` | `2s` | The least time between two raises of one GPU's limit | `-raise-cooldown` | `controller.raise_cooldown` |
| `reserve_margin_pct` | `0` | Points of charge, from 0 to 30, that the plan leaves in the batteries above their reserve when it [paces them](settings.md#the-reserve-margin) | `-reserve-margin-pct` | `controller.reserve_margin` |
| `night_allowance_pct` | `0` | Extra energy counted for the night, in percent from 0 to 50, when [a time to be ready by](settings.md#ready-for-the-night) is stored | `-night-allowance-pct` | `controller.night_allowance` |
| `idle_release` | `false` | `true`: [idle GPUs give up their power](settings.md#idle-gpus) to the GPUs that are working | `-idle-release` | `controller.idle_release` (`on` or `off`) |
| `idle_below_pct` | `5` | A GPU whose use is below this, in percent from 0 to 100, is idle | `-idle-below-pct` | `controller.idle_below` |
| `idle_after` | `5m` | How long a GPU must stay idle before it gives up its power | `-idle-after` | `controller.idle_after` |
| `outside_budget_required` | `false` | `true`: with no [external cap](external-cap.md#a-cap-that-is-required) in force, every GPU goes to its safe limit until one arrives | `-outside-budget-required` | `controller.outside_budget_required` (`on` or `off`) |
| `evcc.timeout` | `3s` | How long to wait for the answer of a site's evcc. The address is not in this file: each real Solar + battery site is read at its own stored `site.evcc_url` ([settings.md](settings.md#a-real-solar-site)). A file that still has the older key `evcc.url` is refused at start | `-evcc-timeout` | no |

## Node agent

`wattplane-node-agent -config node-agent.yaml`

| Key | Default | What it does | Flag | Also a setting |
|---|---|---|---|---|
| `inventory` | `localhost:9090` | Address of the inventory manager | `-inventory` | no |
| `cluster` | `$WATTPLANE_CLUSTER` | Name of the Kubernetes cluster the node is in. Required | `-cluster` | no |
| none | `$WATTPLANE_SITE_TOKEN` | The site's token, sent with every call to the inventory manager. Required. It comes from a Secret, so it has no key in the file | none | no |
| `node_name` | `$NODE_NAME` | Kubernetes node name. Left out in a DaemonSet, which sets `$NODE_NAME` per pod | `-node-name` | no |
| `kube_api` | the cluster the pod runs in | Address of the Kubernetes API | `-kube-api` | no |
| `limit_mode` | `recommend` | `recommend` logs each wanted limit, `autonomous` sets it, `restore` sets each GPU to its default limit once | `-limit-mode` | `agent.limit_mode` |
| `daemonset.namespace`, `daemonset.name` | none | The DaemonSet the agent's pod belongs to. An agent that stops while that DaemonSet is being deleted is being uninstalled, and puts every GPU back to its default limit first. Left out: it never does. The chart fills both in | `-daemonset-namespace`, `-daemonset-name` | no |
| `rediscover_interval` | `30s` | How often to look for a change in the node and its GPUs | `-rediscover-interval` | `agent.rediscover_interval` |
| `register_retry` | `1s` | Wait before the first retry of a registration that did not go through. It doubles each time | `-register-retry` | no |
| `register_retry_max` | `5s` | Longest wait between retries of a registration | `-register-retry-max` | no |
| `power_profiles` | built in | YAML file with the power limits of each GPU product | `-power-profiles` | no |
| `simulate_power` | `false` | Simulate each GPU's draw and energy. Simulated GPUs only | `-simulate-power` | no |
| `test_report_real_power` | `false` | Test only. With `simulate_power`, the agent says its GPU power is real, so that the pages and checks for real GPUs can be reached on fake ones. The agent reports the switch too (`test_switch`), and the console, a run's line and `make real-check` say so. Never set it on a real server | `-test-report-real-power` | no |
| `dcgm.url` | found through Kubernetes | URL of the node's DCGM exporter metrics | `-dcgm-url` | no |
| `dcgm.namespace` | `gpu-operator` | Namespace of the DCGM exporter pods | `-dcgm-namespace` | no |
| `dcgm.selector` | `app=nvidia-dcgm-exporter` | Label selector of the DCGM exporter pods | `-dcgm-selector` | no |
| `dcgm.port` | `9400` | Metrics port of the DCGM exporter pods | `-dcgm-port` | no |
| `nvml.enabled` | `false` | Read each GPU's limits from NVML and set limits through it | `-nvml` | no |
| `nvml.library` | the loader's search path | Path of `libnvidia-ml.so.1` | `-nvml-library` | no |
| `nvml.by_index` | `false` | Find a GPU by index when NVML does not know its UUID. Development clusters only | `-nvml-by-index` | no |
| `base_power.source` | `static` | `static`: the fixed value below. `redfish`: read from the server's BMC | none | no |
| `base_power.static_watts` | `0` | The base power when the source is static; what is reported until the BMC's first reading when it is redfish | `-base-power-mw`, in milliwatts | no |
| `base_power.redfish.address` | none | The BMC's IP address or host name. Required when the source is redfish. `${NODE_NAME}` and other environment variables are filled in | none | no |
| `base_power.redfish.username` | `$WATTPLANE_REDFISH_USERNAME` | BMC user name | none | no |
| `base_power.redfish.password` | `$WATTPLANE_REDFISH_PASSWORD` | BMC password. In a cluster, leave it out and use the environment variable, from a Secret | none | no |

How often the BMC is read is the `agent.base_power_poll_interval` setting, 10 seconds unless one is stored. The agent finds the chassis and the power reading by itself.

## Simulator

`wattplane-sim -config sim.yaml`. The simulator is the power side of simulated sites ([simulator.md](simulator.md)). No real site reads it.

```yaml
data: testdata/wattplane-sunspec-mock.yaml
scenario: night_discharge
listen: ":5020"
unit: 1
cycle: 0s
http_listen: ":8020"
trace_dir: testdata/traces
```

| Key | Default | What it does | Flag |
|---|---|---|---|
| `data` | `testdata/wattplane-sunspec-mock.yaml` | File with the scenarios to serve | `-data` |
| `scenario` | `night_discharge` | Scenario served first | `-scenario` |
| `listen` | `:5020` | Modbus TCP listen address | `-addr` |
| `unit` | `1` | Modbus unit ID answered | `-unit` |
| `cycle` | `0s` | Step through the scenarios at this interval. `0s` stays on one | `-cycle` |
| `http_listen` | `:8020` | HTTP control listen address. Empty turns it off | `-http` |
| `trace_dir` | `testdata/traces` | Directory of the day files that `GET /traces` lists and `POST /replay` plays by name | `-trace-dir` |

### Replaying a day

The `replay:` block is the site of a replay: a battery that fills and drains, and a load that is what the nodes and GPUs really draw. With a day file named in it the simulator starts on a replay of that trace in place of the scenarios. Without one it starts on the scenarios, and a replay is started and stopped [over HTTP](simulator.md#replaying-a-day-over-its-api). The scenarios are loaded either way: they are served again when a replay is stopped. With no such block the scenarios are served, and a replay cannot be started. [simulator.md](simulator.md#the-model-of-a-solar--battery-site) says what it simulates.

```yaml
replay:
  trace: /etc/wattplane/traces/sample-day.csv
  speed: 144          # 24 hours of site time in 10 minutes
  start: "14:00"      # time of day on the day file's clock
  loop: true          # at midnight the day starts again; site time keeps counting up
  inventory: wattplane-inventory-manager.wattplane:9090   # where the load is read from
  site:               # chosen numbers
    rated_ac_w: 5000
    pv_peak_w: 10000
    battery:
      capacity_wh: 32000
      reserve_pct: 10
      max_charge_w: 6000
      max_discharge_w: 5000
      start_soc_pct: 100
      restart_margin_pct: 5
```

| Key | Default | What it does |
|---|---|---|
| `replay.trace` | none | The day file to play from the start. Left out, the simulator starts on the scenarios |
| `replay.speed` | `1` | Seconds of site time for each second of real time. Also what a replay started over HTTP uses when the request names none |
| `replay.start` | `00:00` | Time of day on the day file's clock the replay starts at, `HH:MM`. Also for a replay started over HTTP |
| `replay.loop` | `false` | At midnight, start the day again. Without it the replay stops at midnight |
| `replay.day_scale_pct` | none | A list of numbers from 0 to 100, such as `[100, 54, 45, 100]`: the sun of each day of the run, in percent of the day file. See [several days](simulator.md#replaying-a-day-over-its-api) |
| `replay.inventory` | none | Address of the inventory manager the load is read from, once a second. Empty means no load |
| `replay.site.rated_ac_w` | none, required | The inverter's AC rating, in watts |
| `replay.site.pv_peak_w` | none, required | The array's rating: its output where the day file says 1 |
| `replay.site.inverter_efficiency_pct` | `100` | Of the power the inverter takes in for the load, the share that reaches it, from 50 to 100. See [losses](simulator.md#the-model-of-a-solar--battery-site) |
| `replay.site.own_use_w` | `0` | What the inverter draws for itself, in watts, whether it serves a load or not |
| `replay.site.battery.capacity_wh` | none, required | The battery's capacity, in watt-hours |
| `replay.site.battery.reserve_pct` | `0` | The charge the battery keeps back |
| `replay.site.battery.max_charge_w` | none, required | The most the battery charges at |
| `replay.site.battery.max_discharge_w` | none, required | The most the battery discharges at |
| `replay.site.battery.start_soc_pct` | none, required | The charge a replay starts with, from `reserve_pct` to 100 |
| `replay.site.battery.restart_margin_pct` | `0` | How far above the reserve the charge must be before a site that is down serves its load again |
| `replay.site.battery.round_trip_efficiency_pct` | `100` | Of the energy sent into the battery, the share that comes out again, from 50 to 100. Half of the loss is taken on the way in and half on the way out |

The replay keys have no flags.

## Console

`wattplane-console -config console.yaml`

```yaml
listen: ":8090"
inventory: wattplane-inventory-manager.wattplane:9090
simulator_url: http://wattplane-sim.wattplane:8020
controller_url: http://wattplane-controller.wattplane:8080
docs_url: https://github.com/baazhq/wattplane/blob/main/docs/
timeout: 3s
```

| Key | Default | What it is | Flag | Setting |
|---|---|---|---|---|
| `listen` | `:8090` | HTTP listen address of the pages | `-listen` | no |
| `inventory` | `localhost:9090` | Address of the inventory manager's gRPC API | `-inventory` | no |
| `simulator_url` | `http://localhost:8020` | HTTP address of the simulator. The console asks it whether a replay is running | `-simulator-url` | no |
| `controller_url` | `http://localhost:8080` | HTTP address of the site controller. The console asks its `/healthz` | `-controller-url` | no |
| `docs_url` | `https://github.com/baazhq/wattplane/blob/main/docs/` | Where the "Docs" links lead | `-docs-url` | no |
| `source_url` | `https://github.com/baazhq/wattplane` | Where the "Source code" links on the sign-in page and at the foot of the side menu lead: the source of the console that is running. WattPlane is under AGPL-3.0, which has a program used over a network offer its source to its users, so a changed version sets this to its own source | `-source-url` | no |
| `seed_demo_sites` | `false` | Whether the console makes the two sample sites, "Apartment garage" and "Rooftop", when there is no site, as on the local cluster of [quick-start.md](quick-start.md) | `-seed-demo-sites` | no |
| `demo_garage_limit_w` | `5000` | Grid connection of the sample site "Apartment garage", in watts | `-demo-garage-limit-w` | no |
| `demo_garage_peak_w` | `3500` | Charger peak of the sample site "Apartment garage", in watts | `-demo-garage-peak-w` | no |
| `agent_chart` | none | Address of the node agent's Helm chart in the install command that "Add your GPU servers" shows, such as `oci://registry-1.docker.io/baazhq/wattplane-node-agent`, or a path to the chart. With none, the pages say so | `-agent-chart` | no |
| `agent_inventory` | `inventory` | The inventory manager's `host:port` as the agents reach it, in the install command | `-agent-inventory` | no |
| `timeout` | `3s` | Longest wait for an answer from another program | `-timeout` | no |
| `evcc_url` | none | The evcc address New site offers for a real Solar + battery site. The chart sets it from its `evcc` block: `evcc.url`, or its own evcc's Service with `evcc.enabled` ([evcc.md](evcc.md)) | `-evcc-url` | no |
| `evcc_link` | none | Where "Open evcc" leads on New site and on Live: evcc's own pages, as a browser reaches them. With none the button is left out. The chart's `evcc.link` | `-evcc-link` | no |
| `sign_in.email` | `$WATTPLANE_CONSOLE_EMAIL` | The sign-in email of the one account. In a cluster, leave it out and use the environment variable, from a Secret | none | no |
| `sign_in.password_hash` | `$WATTPLANE_CONSOLE_PASSWORD_HASH` | The bcrypt hash of the account's password, as `wattplane-console -hash-password` prints it. In a cluster, leave it out and use the environment variable, from a Secret | none | no |

`$WATTPLANE_CONSOLE_SESSION_KEY`, from the same Secret, signs the session cookies. It has no key in the file. [console.md](console.md#sign-in) says what each of the three does.

`$WATTPLANE_CONSOLE_TOKEN_KEY`, from the same Secret, makes the site's token. It is required, at least 32 characters, and must not change: the agents run with the token it made. [console.md](console.md#add-your-gpu-servers) says how.

`$WATTPLANE_BUDGET_TOKEN`, the inventory manager's budget token from its Secret, lets a replay apply [an external cap](console.md#replay). It is optional: without it that switch is off.

## Settings with no config key

Three settings exist only in the settings store: `gpu.safe_limit` (default `0`, each GPU model's own safe limit), `agent.call_timeout` (default `5s`) and `agent.base_power_poll_interval` (default `10s`).
