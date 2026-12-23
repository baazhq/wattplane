# One use case, end to end, on a laptop

The numbers of the kind cluster on this page are those of the `l40s` fleet: `make kind-up FLEET=l40s`.

This runs "GPU power follows the supply" and "safe floor when readings stop" on a local Kubernetes cluster. Only power is simulated: the supply, by a mock inverter, and each server's own draw, by a mock BMC. The GPUs, their labels and their metrics come from the fake GPU operator, and limits are set through NVML (NVIDIA's nvml-mock), as on a real site.

You need Docker, kind, kubectl and helm. Go is not needed: the image is built inside Docker.

## 1. Bring it up

There are two ways. To see a replay in the console, the first is all you need:

```sh
make kind-up      # about 6 minutes
make console
```

Docker needs 4 GB of memory and 2 CPUs for the default fleet, `h100`, and 3 GB and 2 CPUs for `make kind-up FLEET=l40s`. The memory is measured: the node containers of `h100` hold 2.5 GB at the most, while the cluster starts, and those of `l40s` 1.5 GB, and 1 GB is added for Docker's own programs. The 2 CPUs are chosen, since Kubernetes asks for 2 on a control plane. `make kind-up` reads what Docker has before it creates anything, and stops with less. A Docker set to exactly the number passes.

`make kind-up` creates a cluster with two GPU nodes of four L40S each (the fake GPU operator and NVIDIA's nvml-mock) and installs the site on it: Postgres, the inventory manager, the mock inverter, the site controller and the web console. Then it starts the node agents and the mixed sample workloads, and ends with:

```
kind-up: OK: the cluster is up with the site, the node agents and the sample workloads.

Open the console:
  make console
```

To start with no site, run `make kind-up SEED=0`: the console then makes neither of its two sample sites and opens on Sites, with no site yet, where the first site is yours to make. Sites that are on the cluster already stay; delete them on their Site page.

`make console` prints the console's address and the sign-in. Sign in, open one of the two sites that are there, and press "Start replay". Nothing else needs setting up. [The console](console.md) has the rest.

The steps below start the agents and the workloads by hand, so they want a cluster with neither:

```sh
make kind-bare    # about 5 minutes
```

It installs the same site and stops there. It ends with:

```
kind-up: OK: the cluster is up with the site installed. No node agents and no workloads run.
```

and the commands below. Until the agents start, the inventory is empty: the controller reads the supply and has no GPU to decide for. After `make kind-up`, the same state is two commands away: stop the agents and the workloads with the "To stop" commands below.

Set these first:

```sh
KC="kubectl --context kind-wattplane"
K="$KC -n wattplane"
PSQL="$K exec deploy/postgres -- psql -U wattplane -d wattplane"
CTL="$K exec deploy/wattplane-inventory-manager -- wattplane-ctl"
SIM="$K exec deploy/wattplane-sim -- wattplane-ctl"
nodes() { $PSQL -c "SELECT name AS node, base_power_mw, total_power_mw, base_power_source, base_power_read_at FROM nodes ORDER BY 1"; }
bmc() { for p in $($K get pods -l app=wattplane-node-agent -o name); do $K exec $p -c redfish-mock -- curl -fsS -o /dev/null -X PATCH -H 'Content-Type: application/json' -d "{\"PowerWatts\": {\"Reading\": $1}}" http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics; done; }
gpus() { $PSQL -c "SELECT n.name AS node, g.gpu_index, g.model, g.power_draw_mw, g.desired_limit_mw, g.enforced_limit_mw FROM gpus g JOIN nodes n ON n.id = g.node_id ORDER BY 1, 2"; }
```

### Start the node agents

```sh
$KC apply -f deploy/kind/wattplane.yaml -l wattplane.baaz.dev/component=node-agent
$K rollout status daemonset/wattplane-node-agent
```

One agent on each GPU node, with a mock BMC beside it. Within a few seconds both nodes and their eight GPUs are in the inventory (`gpus`, `nodes`).

Each mock BMC reports 250 W from the moment its pod starts. The steps below count on one more thing. The agents read their BMC every 10 seconds unless told otherwise:

```sh
$CTL set agent.base_power_poll_interval=2s
```

To stop the agents again:

```sh
$KC delete -f deploy/kind/wattplane.yaml -l wattplane.baaz.dev/component=node-agent
```

**Or through the console's install command**, as on a real site. Do not run both sets of agents at once. Open the console (`make console`), choose "Add servers", and copy the command from "Add your GPU servers". Run it from the repository's root with what only kind needs added at its end:

```sh
helm install wattplane-agent \
  ./deploy/charts/wattplane-node-agent \
  --namespace wattplane --create-namespace \
  --set inventory.address=wattplane-inventory-manager.wattplane:9090 \
  --set site.token=<the token of your site> \
  --kube-context kind-wattplane -f deploy/kind/node-agent-values.yaml
```

Its pods carry other labels than the manifest's, so with these agents use `ds/wattplane-agent` where the steps below say `ds/wattplane-node-agent`, and `-l app.kubernetes.io/name=node-agent` in `bmc`. Remove them with `helm --kube-context kind-wattplane -n wattplane uninstall wattplane-agent`. The uninstall puts every GPU back to its default limit in nvml-mock, as it does on a real server; `make demo-restore` checks that, and that a restart of the agents does not ([node-agent-chart.md](node-agent-chart.md#uninstalling)).

### Start the workloads

A GPU with no pod reports 0% utilization and draws its idle power whatever its limit is. Step 8 below explains the pods; the commands are:

```sh
$KC apply -f deploy/kind/demo-workloads.yaml          # eight pods, every GPU busy: four firm, four flexible
$KC -n demo get pods -o wide
$KC -n demo delete pod --all                          # stop them
```

The mixed set, seven pods of which some are idle, takes the place of the eight. Apply one set or the other, never both:

```sh
$KC -n demo delete pod --all --wait
$KC apply -f deploy/kind/demo-workloads-mixed.yaml
```

A pod's use is an annotation, and a running pod takes a change of it:

```sh
$KC -n demo annotate pod work-1 --overwrite run.ai/simulated-gpu-utilization=0
```

### Or let a script do all of it

```sh
make kind-check   # about 6 minutes
```

brings the cluster up the same way, starts the agents and runs the whole use case of the steps below once as a check. It ends with:

```
kind-up: OK: base power comes from the BMC; limits follow the supply and the settings, and fall to the safe limit, set through NVML
```

The `make demo` targets further down start the agents and the workloads they need themselves.

## 2. See the inventory

```sh
gpus
```

Eight GPUs, found by the agents from the node labels and the DCGM exporter. The mock inverter starts on `midday_surplus`, strong sun, so every GPU is at its highest limit: `enforced_limit_mw` equals the top of the L40S range.

## 3. Base power comes from the BMC

```sh
nodes
```

`base_power_mw` is what everything on a node that is not a GPU draws, in milliwatts: 250000 is 250 W. Each agent reads its server's power from the node's BMC over Redfish every 2 seconds. Here the BMC is DMTF's Redfish mockup server, one beside each agent. `base_power_source` is 2, read from a BMC, and `base_power_read_at` keeps moving.

Each mock BMC reports 250 W from its start. Tell them something else and watch the inventory follow:

```sh
bmc 300
sleep 5; nodes
bmc 250
sleep 5; nodes
```

The site controller takes each node's base power off the supply before it shares the rest among the GPUs, which step 6 shows. Leave it at 250 W for the numbers below.

## 4. Take the supply away

```sh
$SIM scenario at_reserve
sleep 5; gpus
```

The battery is at its reserve and there is no sun. Within about 4 seconds every GPU is at its lowest limit. `desired_limit_mw` is what the controller decided, `enforced_limit_mw` is what the GPU reports after the agent set it.

Why it happened, from Postgres:

```sh
$PSQL -c "SELECT d.decided_at, d.node_name, d.old_limit_mw, d.new_limit_mw, d.reason, r.available_now_mw FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id ORDER BY d.id DESC LIMIT 8"
```

Each decision points at the supply reading that caused it. And on the GPUs themselves:

```sh
kubectl --context kind-wattplane -n nvml-mock exec ds/nvml-mock -- nvidia-smi --query-gpu=index,power.limit --format=csv
```

## 5. Bring it back

```sh
$SIM scenario midday_surplus
sleep 5; gpus
```

`$SIM scenario` with no name lists the eight scenarios. On this small cluster every scenario but `at_reserve` supplies more than the GPUs can use, so step 6 is how to see a limit in between.

## 6. Change a setting while everything runs

```sh
$CTL settings
$CTL set controller.margin=7700
sleep 5; gpus
```

With 7700 W held back, 2300 W of the inverter's 10 kW are left: 500 W for the base power of the two nodes, as their BMCs report it, and 225 W for each GPU, if the L40S range is 100 W to 350 W. Run `bmc 300` again and each GPU drops to about 212 W, because the nodes now take 100 W more. Nothing was restarted. The controller logs the change:

```sh
$K logs deploy/wattplane-controller --tail 12
```

## 7. Stop the controller: the safe floor

```sh
$CTL set gpu.safe_limit=150
$K scale deploy/wattplane-controller --replicas=0
sleep 20; gpus
$K logs ds/wattplane-node-agent -c node-agent --tail 6
```

Nothing renews the limits now. They run out after 15 seconds, and every agent brings its GPUs down to the safe limit by itself: `enforced_limit_mw` is 150000, while `desired_limit_mw` still shows the last decision.

```sh
$K scale deploy/wattplane-controller --replicas=1
sleep 10; gpus
```

The controller is back and the GPUs return to 225 W.

The same floor holds when the inverter stops answering (`$K scale deploy/wattplane-sim --replicas=0`): after 15 seconds without a reading the controller itself decides the safe limit for every GPU, with the reason `supply_stale`.

## 8. Make the GPUs busy

A GPU with no pod reports 0% utilization, so it draws its idle power, 35 W, whatever its limit is. To see the draw follow the limit, give every GPU a pod:

```sh
$KC apply -f deploy/kind/demo-workloads.yaml
sleep 10; $PSQL -c "SELECT n.name AS node, g.gpu_index, g.utilization_pct, g.power_draw_mw, g.enforced_limit_mw FROM gpus g JOIN nodes n ON n.id = g.node_id ORDER BY 1, 2"
```

That is a namespace `demo` with eight pods that each ask for one GPU and sleep. The fake GPU operator reports 100% utilization for them, from the pod annotation `run.ai/simulated-gpu-utilization`. Every GPU now draws exactly its enforced limit: 350 W on `midday_surplus` and 100 W on `at_reserve`. `hack/demo/check-workloads.sh` applies the pods and checks both.

Four of the pods carry the label `wattplane.baaz.dev/class: firm` and four `flexible`. Each agent reads the label of the pod on each of its GPUs and reports it:

```sh
$PSQL -c "SELECT n.name AS node, g.gpu_index, g.pod_namespace, g.pod_name, g.workload_class FROM gpus g JOIN nodes n ON n.id = g.node_id ORDER BY 1, 2"
```

`workload_class` is `1` for firm and `2` for flexible. When the supply does not cover every GPU at 350 W, the flexible ones are lowered first ([settings.md](settings.md#firm-and-flexible)).

### See it in the console

```sh
make console
```

prints the address of the [web console](console.md) and the sign-in of the development cluster. Its GPUs page lists the eight GPUs with their pods, their classes and the limit each one enforces now.

## 9. Replay a day

The scenarios are frozen moments. The mock inverter can also play one day forward, with a battery that fills and drains and a load that is what the nodes and GPUs draw: 24 hours of site time in 10 minutes.

```sh
$K patch deploy wattplane-sim --type=json -p '[{"op": "replace", "path": "/spec/template/spec/containers/0/args", "value": ["-config=/etc/wattplane/config/replay.yaml"]}]'
$K rollout status deploy/wattplane-sim
state() { kubectl --context kind-wattplane get --raw /api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy/state; }
state; sleep 10; state
```

That is a made-up day. The ConfigMap also has `demo-day.yaml`, the same site on a recorded day of sun, 7 September 2019 ([mock-and-query.md](mock-and-query.md#the-real-day)); put its name in the command above to replay that one.

The run starts at 14:00 on a made-up day with a full battery. `site_time` moves 24 minutes every 10 seconds. Around 17:00 the sun no longer covers the busy GPUs and `charge_pct` starts to fall. [mock-and-query.md](mock-and-query.md#replaying-a-day) says what is simulated, and `hack/demo/check-replay.sh` checks it.

A replayed day has two clocks: real time, and the time of day at the site. The site controller reads the second from the inverter (SunSpec model 160 `Tms` of input 1) and stores it as `site_time` beside the real `read_at`, on the supply reading and on each inverter's. Its config names the site's time zone, `site.time_zone: Australia/Brisbane`, the clock of the replayed day:

```sh
$K exec deploy/postgres -- psql -U wattplane -d wattplane -c \
  "SELECT id, read_at, site_time AT TIME ZONE 'Australia/Brisbane' AS at_the_site, min_soc_pct
   FROM supply_readings ORDER BY id DESC LIMIT 5"
```

`at_the_site` moves 144 seconds for each second of `read_at`. With the scenarios the inverter reports no time and `site_time` is NULL.

### The battery paced through the night

Left alone, the GPUs run flat out into the evening, the battery is at its reserve around 01:35 and the site is dark until the sun is back. Tell the controller the time from which the sun alone carries the fleet at full power, 3,300 W, and it spreads the battery over the hours until then. On this day the sun passes 3,300 W at 07:32, so the time is the next quarter hour:

```sh
$CTL set controller.battery_until=07:45
$K exec deploy/postgres -- psql -U wattplane -d wattplane -c \
  "SELECT to_char(site_time AT TIME ZONE 'Australia/Brisbane', 'HH24:MI') AS at_the_site, pv_mw / 1000 AS pv_w,
          round(min_soc_pct::numeric, 1) AS charge_pct, round(usable_wh::numeric) AS usable_wh,
          battery_share_mw / 1000 AS share_w, budget_mw / 1000 AS budget_w, budget_rule
   FROM supply_readings ORDER BY id DESC LIMIT 5"
```

As the sun goes, the flexible GPUs are lowered first: for a while the firm GPUs are still at 350 W and the flexible ones below. With the sun gone the budget is the battery's share, near 1,700 W at first: 500 W for the two servers, 100 W for each flexible GPU and about 200 W for each firm one. The controller's `/status` shows the two classes added up under `classes`. [settings.md](settings.md#pacing-the-battery) has the arithmetic.

The simulated site loses energy on the way from the battery to the servers ([mock-and-query.md](mock-and-query.md#losses)), and the plan does not count that. So the share shrinks a little through the night, to about 1,400 W by the morning, and the plan leaves 10 points of charge above the reserve to be safe ([the reserve margin](settings.md#the-reserve-margin)): at 07:45 the charge is near 22%, where the reserve is 10%.

`hack/demo/check-pacing.sh` checks the same on the recorded day, `demo-day.yaml`, whose time is 07:30. There the firm GPUs start the night near 180 W and come down to 100 W about two hours before 07:30, when the plan's usable energy has run out, and the charge at 07:30 is about 21%. Remove the time with `$CTL set controller.battery_until=`.

### The same day at one fixed limit

To see what following the supply is worth, run the same day with every GPU held at one limit:

```sh
$CTL set controller.battery_until= controller.hold_limit=350
```

Every GPU goes to 350 W and stays there. The readings are still stored, with `budget_rule` `held`. In the night the battery reaches its reserve, the simulator's `/state` shows `"dark": true`, and the report of the exported run shows the dark time. `hack/demo/check-hold.sh` replays it and checks that. Remove the limit with `$CTL set controller.hold_limit=`.

### Export the run and report on it

Every report of a node agent is kept: the GPU samples in `gpu_samples`, the BMC readings in `node_power_samples`. With the supply readings and the decisions that is the whole run, and `wattplane-ctl` writes it to files and works out its numbers. The files are written where `wattplane-ctl` runs, here in the inventory manager's pod:

```sh
$CTL export -from 2026-05-01T09:00:00Z -label my-run -sim-url http://wattplane-sim.wattplane:8020 -out /tmp/my-run   # -from: when you started the replay
$CTL report /tmp/my-run
$CTL report -html /tmp/report.html /tmp/my-run
kubectl --context kind-wattplane -n wattplane cp "$($K get pod -l app=wattplane-inventory-manager -o name | cut -d/ -f2):/tmp/report.html" report.html
```

The report gives the site hours covered, the dark time, the GPU energy delivered, the lowest charge, the number of limit changes and the readings over budget. The HTML file has the same numbers and charts over the site's day, and loads nothing from the network. [report.md](report.md) says how each number is worked out.

Put the scenarios back with:

```sh
kubectl --context kind-wattplane apply -f deploy/kind/wattplane.yaml
```

## 10. The demo, in one command

Everything from step 8 on, run for you on a recorded day of sun and put into one report:

```sh
make demo         # a little over 30 minutes; brings the cluster up first if it is not
make demo-watch   # in a second terminal: one line per tick
```

`make demo` makes the eight GPUs busy with four firm and four flexible pods, sets every mock BMC to 250 W, and replays 7 September 2019 at a solar and battery site three times. Each run restarts the simulator, so each starts at 14:00 with a full battery, lasts 24 site hours, which is 10 minutes, and is exported under its name. Every export covers the same span: from the run's first reading to the first reading at or after 24 site hours.

| Run | Settings | What it shows |
|---|---|---|
| `following` | `controller.battery_until=07:30`, `controller.ready_by=14:30` | WattPlane follows the supply, paces the battery through the night and fills it for the night by day |
| `fixed-full` | `controller.hold_limit=350` | The same site with every GPU at full power, whatever the supply |
| `fixed-safe` | `controller.hold_limit` at the highest fixed limit that keeps the site up | The best the same site can do with one limit for the whole day |

That limit is not taken from a run. Before the first run, `wattplane-sim -best-hold` works it out from the simulator's own model of the site and the day ([mock-and-query.md](mock-and-query.md#the-best-fixed-limit)): the highest limit, in steps of 1 W, at which the site is never dark and the charge stays at or above the reserve plus the controller's reserve margin, the floor the plan of the `following` run keeps too. For this day, with a margin of 10, it is 148 W.

At the end it removes the settings, puts the scenarios back, prints the three reports and writes:

- `out/demo/report.html`: one page that opens with no network. A chart of the `following` run over the site's time of day, with the sun, the budget and the GPU power of each class, and the charge below it; the GPU power and the dark periods of the two other runs; and the numbers of all three.
- `out/demo/following.txt`, `fixed-full.txt` and `fixed-safe.txt`: the reports as printed. [report.md](report.md) says how each number is worked out.

It then checks the three reports against each other, and fails if one does not hold:

- `following` has no dark time and no reading over its budget, its lowest charge is at or above the reserve plus the reserve margin, and its charge is 99% or more again before the 24 site hours are over;
- `fixed-full` has dark time above zero;
- `fixed-safe` has no dark time, and over the day `following` delivered more GPU energy than it.

`make demo-watch` prints the time at the site, the sun, the charge, the budget, what the firm and the flexible GPUs draw, and `DARK` while the site is dark:

```
site_time     pv_w   charge  budget_w   firm_w  flexible_w  dark
07 17:03       733    94.1%  2373         1400         472
07 17:27       628    91.7%  2258         1356         400
07 17:36       275    90.7%  1895          992         400
07 17:41       189    90.2%  1809          908         400
07 17:46         0    89.7%  1620          720         400
```

Those lines are the sunset of the `following` run, with `controller.battery_until=07:30` and `controller.ready_by=14:30`: the flexible GPUs are at their lowest first, then the firm ones come down to what the battery's share carries, 180 W each. The next morning the same run shows the firm GPUs raised first as the sun comes up:

```
08 06:29         0    24.1%  1300          400         400
08 06:39       482    23.5%  1426          524         400
08 06:53      1159    22.7%  2529         1400         628
08 07:12      2530    21.7%  2917         1400        1016
08 07:27      3451    21.6%  3657         1400        1400
08 07:31      3855    21.6%  3790         1400        1400
08 08:05      6747    24.9%  4806         1400        1400
08 10:00      9320    58.5%  5000         1400        1400
```

The first of those lines is the end of the night: the budget never goes below the 1,300 W the fleet draws at its lowest, so no reading is over its budget. At 07:30 the night is over and the rule for the day takes its place ([settings.md](settings.md#ready-for-the-night)): the battery holds less than the coming night needs, so part of the sun is left for the battery. That part is phased in over the first hour of the day, and by then the sun has risen past it: every GPU stays at its highest. Before the saving was phased in, the budget fell to the fleet's lowest draw at 07:30 and every GPU went to its lowest limit for half an hour while the sun rose. The two lines from 07:31 on are from the controller and the simulator run in one process, not from a cluster.

The exported CSV files stay in the inventory manager's pod, under `/tmp/wattplane-demo`.

### Three days in a row

`make demo` replays one sunny day and starts with full batteries, so it cannot show a battery that starts the night part full. `make demo-days` can:

```sh
make demo-days    # a little over an hour; brings the cluster up first if it is not
```

It replays the recorded day for three site days from 14:00, with the sun of the second day at 54% and of the third at 45% (`demo-days.yaml`, [mock-and-query.md](mock-and-query.md#several-days)), twice. Each run is 72 site hours, 30 minutes.

| Run | Settings | What it shows |
|---|---|---|
| `ready` | `controller.battery_until=07:30`, `controller.ready_by=14:30` | By day WattPlane leaves part of the sun for the battery until it holds the night's energy ([settings.md](settings.md#ready-for-the-night)) |
| `unready` | `controller.battery_until=07:30` | By day the GPUs get all the sun. After a weak day the battery starts the night part full |

It fails if one of these does not hold:

- `ready` has no dark time, no reading over its budget, a lowest charge above the reserve, and readings under the rule `night_saving`;
- `unready` has dark time above zero;
- `ready` delivered more GPU energy than the best fixed limit would have. That limit is not run. `wattplane-sim -best-hold -days 3` works it out for the three days, held to the reserve plus the controller's reserve margin, and a held limit with no dark time delivers the limit × the GPUs × 72 hours.

Both times are the recorded day's, at 100%: a site's settings are made for a clear day. The reports are written to `out/demo-days/`.

### Idle GPUs give up their power

The demos above keep every GPU busy, so they cannot show what a GPU that does no work costs the others. `make demo-usage` can:

```sh
make demo-usage    # a little over an hour; brings the cluster up first if it is not
```

It runs the mixed workloads, `deploy/kind/demo-workloads-mixed.yaml`, in place of the all-busy ones:

| Pod | Class | Works |
|---|---|---|
| `llm-server-1`, `llm-server-2` | firm | 08:00 to 22:00 at the site |
| `embeddings` | firm | always |
| `reserved` | firm | never |
| `finetune-1`, `finetune-2` | flexible | always |
| `notebook` | flexible | 10:00 to 12:00 at the site |
| none: the eighth GPU has no pod | | |

`hack/demo/usage.sh` follows the site time of the simulator's `/state` and sets each pod's `run.ai/simulated-gpu-utilization` to 100 or 0 as its hours come and go. By its source (v0.2.1), the fake GPU operator picks a changed annotation up on the running pod within seconds, with no restart; `hack/demo/usage.sh check` proves that on a cluster, and the `kind` workflow runs it.

Then it replays three recorded days, "Three typical days" (`aemo-solar-2020-03-18-3-days-recorded.csv`), from 14:00, twice. Each run is 72 site hours, 30 minutes.

| Run | Setting | What it shows |
|---|---|---|
| `off` | `controller.idle_release=off` | Power is shared by class alone: `reserved` and the empty GPU keep a firm and a flexible share they never use |
| `on` | `controller.idle_release=on` | A GPU that has done no work for 30 site minutes goes to 100 W, and working GPUs get the power it held ([settings.md](settings.md#idle-gpus)) |

Everything else is the same in both: `controller.battery_until=07:30`, `controller.ready_by=14:30`, and `controller.idle_after=12.5s`, which is 30 site minutes at this speed.

It writes `out/demo-usage/usage.txt`, which sets the two runs side by side: the energy to working GPUs, which is all GPU energy less what GPUs drew while idle; the idle GPU-hours and the workloads they belong to; the hours without power; the readings over budget; and the longest wake. The two full reports and `report.html` are beside it. It fails if one of these does not hold:

- neither run has a reading over its budget;
- `off` releases no GPU, and `on` does;
- in `on`, the GPU of `reserved` and the GPU with no pod enforce 100 W from ten seconds after their release to the end of the run;
- working GPUs got more energy in `on` than in `off`. No number is asked of the gain;
- `reserved` is listed with about 72 idle GPU-hours, less the hours the site was dark.

At the end it removes the settings, stops the replay and runs the all-busy workloads again.

**What this run may claim.** An idle GPU draws its idle power whatever its limit, 35 W for these simulated GPUs, so the idle GPUs' energy is the same in both runs. Releasing them saves no energy. The gain is that the power the site held for them goes to GPUs that work: more work from the same site power. Do not compare either run with a fixed limit: that comparison takes every GPU to work all the time.

### A budget from outside

The demos above let WattPlane work its budget out from the site's own supply. `make demo-budget` hands it one from outside ([outside-budget.md](outside-budget.md)):

```sh
make demo-budget    # about 15 minutes; brings the cluster up first if it is not
```

It runs the all-busy workloads and replays the recorded day (`aemo-solar-2019-09-07.csv`) once, for 24 site hours from 10:00, ten minutes, with the battery paced as in `make demo`: `controller.battery_until=07:30` and `controller.ready_by=14:30`. When the site's clock reaches 11:00 it sets a budget of 2,000 W that ends at 14:00 on that clock, about 75 seconds later:

```sh
wattplane-ctl budget set 2000W --for 75s --source demo
```

What the fleet draws at full power, about 3,300 W, and at its lowest, about 1,300 W, is read from the fleet, not written in the script. It checks:

1. within 15 seconds of real time of the budget's receipt, base power plus the limits the GPUs enforce is at or under 2,000 W;
2. no reading taken while the budget was in force is over it;
3. the flexible GPUs are at their lowest limit before any firm GPU is lowered, and no firm GPU is lower than a flexible one;
4. the decisions carry the reason `outside_budget`, and the readings the budget's id;
5. after 14:00 the limits rise again, and the reasons are the site's own;
6. `wattplane-ctl budget status` says the budget is met, and how long that took.

Then it holds the site at 11:00, when the sun carries every GPU, by replaying the day at the speed of a real clock, and checks:

7. a budget of 500 W, below the fleet's lowest draw, puts every GPU at its lowest limit; the status says it is below the lowest, and nothing is switched off;
8. with `controller.outside_budget_required=on` and no budget, every GPU goes to the safe limit with the reason `outside_budget_missing`, and a budget raises them again;
9. with every GPU held at its highest limit (`controller.hold_limit`), a budget of 2,000 W sets the hold aside: compute is limited to 2,000 W or less, and when the budget ends every GPU is back at the held limit;
10. a call with no token, and a call with the agents' token, are both refused. Each is made from a pod of its own, because `wattplane-ctl` takes the token from its environment.

It writes the run's report to `out/demo-budget/report.html` and `out/demo-budget/budget.txt`, with [the budget's row](report.md#budgets-from-outside). At the end it removes the settings, ends any budget and stops the replay, so the scenarios are back.

To watch the same thing from the console, turn on "External cap" on the Replay page ([console.md](console.md#an-external-cap)).

**What this run may claim.** WattPlane brought compute under a budget it was handed within seconds, kept it there, slowed flexible work first, and went back to the site's own budget when it ended. Say nothing about what the budget is for: the demo's 2,000 W is a number, not a grid signal or a price. The fixed-limit comparison of `make demo` does not apply to a run with a budget: fixed limits are worked out from the site's own supply.

### A site on a grid connection

The demos above play a site with solar panels and a battery. `make demo-grid` plays one whose power comes through a grid connection with a limit ([grid-site.md](grid-site.md)):

```sh
make demo-grid    # about 15 minutes and the time of make demo; brings the cluster up first if it is not
```

It runs the all-busy workloads, stores `site.kind=grid`, and starts replays of a grid day on the simulator, which then serves a meter in place of the inverter. The day has nothing else on the connection: the other load is 0 W from start to end. What the fleet draws at full power, about 3,300 W, and at its lowest, about 1,300 W, is read from the fleet, not written in the script. It checks:

1. with a connection limit of 3,000 W, below the fleet's full draw: no reading is over the limit, every firm GPU is at its highest limit and the flexible GPUs share the rest;
2. the same with a budget from outside of 2,000 W from 09:00 to 12:00 on the site's clock: the budget is met, no reading is over it, and the limits rise again after 12:00;
3. with a connection limit of 5,000 W, above the fleet's full draw: every GPU is at its highest limit;
4. with no connection limit stored: every GPU goes to its safe limit with the reason `connection_limit_missing`, the site controller's log says why once, and the console's Replay page says why;
5. switched back to solar and battery, with the connection limit still stored: `make demo` passes as before;
6. from the console alone, over HTTP: the Site page of the EV charging site stores a grid connection of 3 kW and a charger peak of 1 kW, the garage's typical weekday is replayed with an external cap of 2,000 W from 09:00 to 12:00 and runs to its end, and Results shows as many overshoots as the run stored, none longer than 10 seconds, and "Limit held".

Checks 1 and 2 are one run of nine site hours from 06:00, four minutes. Checks 3 and 4 hold the site at 12:00 by playing the day at the speed of a real clock. Check 5 runs last because it takes longest; `WATTPLANE_DEMO_GRID_SOLAR=skip make demo-grid` leaves it out.

One thing about the simulated site shows in the run. Between replays the simulator plays the solar site again, on which the GPUs go to their highest limit, above this connection's 3,000 W. A grid run that started from there would open with readings over the limit that say nothing about the day. So the run of checks 1 and 2 starts with every GPU held at its lowest limit and lets go once the first reading of the meter is in, and the console does the same before a run it starts ([console.md](console.md#what-start-replay-does)).

It writes the run's report to `out/demo-grid/report.html` and `out/demo-grid/grid.txt`. At the end it puts the site's settings back as they were, ends any budget and stops the replay.

**What this run may claim.** With a connection limit below the fleet's full draw, WattPlane kept the servers and GPUs under it at every reading, gave firm work full power and shared the rest among flexible work, and followed a lower budget from outside while one was in force. The day has no other load, so it says nothing yet about a connection that something else draws on.

### A recorded day of other load

`make demo-grid` plays a connection with nothing else on it. `make demo-grid-days` plays one that carries something else: the simulator's meter replays [a recorded day of other load](grid-site.md#recorded-days-of-other-load), so what is left for the servers and their GPUs moves through the day.

```sh
make demo-grid-days    # about 15 minutes; brings the cluster up first if it is not
```

It runs the all-busy workloads, stores a shared connection of 6,000 W with an other load of 4,000 W at its peak, and replays the typical weekday of the apartment garage: the day's 24 site hours from 00:00 at 144 times the speed of a clock, ten minutes. The GPUs start at their lowest limit, as in `make demo-grid`. It checks:

1. when the other load rises, the servers and the limits the GPUs enforce are back at or under what is left within 15 seconds of real time;
2. the readings over the limit are counted and each spell is listed with its length. It does not ask for none: a limit can only be lowered after the reading that shows the rise. It asks that each spell ends within the time of check 1;
3. on every step down the flexible GPUs are lowered before the firm ones: no firm GPU is lowered while a flexible one is above its lowest limit;
4. when the other load falls, limits rise;
5. a budget from outside of 1,500 W from 10:00 to 12:00 on the site's clock, lower than anything the connection leaves, still wins: it is met, and the plan is never above it while it is in force.

A reading is over when the servers' base power and the limit every GPU last reported that it enforces are together above what the reading says is left. The script lists each spell with its real time, and the report lists them in site time.

Another recorded day is named with `WATTPLANE_DEMO_LOAD_TRACE`:

```sh
WATTPLANE_DEMO_LOAD_TRACE=load-charging-station-2023-06-26-typical-weekday.csv make demo-grid-days
```

With 4,000 W at the peak and 6,000 W on the connection, at least 2,000 W is always left, and the fleet draws about 3,300 W at full power: the GPUs are lowered only while the other load is above about 2,700 W, two thirds of its peak. A day that never gets there fails check 1, which says how many times the other load rose above what the limits left.

It writes the run's report to `out/demo-grid-days/report.html` and `out/demo-grid-days/grid-days.txt`, puts the site's settings back as they were, ends the budget and stops the replay. It has not been run on a cluster yet.

### What the demo may claim

- The sun is a real recorded day: AEMO's 4-second readings of an Australian solar plant ([third-party.md](third-party.md)). The battery, the inverter and the GPUs are simulated. The day's readings are as recorded; the time of day they are placed at was worked out from the sun, because the recording has holes ([mock-and-query.md](mock-and-query.md#the-real-day)).
- WattPlane keeps the site up through a night in which the same site at full power goes dark.
- Over the day, WattPlane delivers more GPU energy than the highest fixed limit that keeps the site up, because it uses the day's sun.
- Do not claim more power at night. Through the night WattPlane's limits sit a little below that fixed limit: it spends the battery no faster, and takes its gain in the daylight hours.
- Do not claim more GPU energy than the full-power run. That run delivers about as much, because a dark site spends nothing.
- Say nothing about work done. Fake GPUs do no work.

## 11. Clean up

```sh
$CTL set controller.margin= gpu.safe_limit=     # back to the defaults
make kind-down                                  # delete the cluster
```

## Recommend mode

The agents on this cluster set limits themselves. To see them only recommend, with a row per recommendation for a console to show:

```sh
$CTL set agent.limit_mode=recommend
$SIM scenario at_reserve
sleep 6
$PSQL -c "SELECT node_name, gpu_uuid, current_limit_mw, recommended_limit_mw, status FROM recommendations ORDER BY id DESC LIMIT 8"
$CTL set agent.limit_mode=
```
