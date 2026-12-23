# Exporting a run and reporting on it

The numbers of the kind cluster on this page are those of the `l40s` fleet: `make kind-up FLEET=l40s`.

A run is what the inventory manager stored between two moments of real time: the supply readings, the decisions, the history of GPU samples and node power, and the settings. `wattplane-ctl` writes a run to files, and works out its numbers and charts from the files alone.

## Export

```sh
wattplane-ctl export -from 2026-05-01T09:00:00Z -to 2026-05-01T09:10:00Z -label following -sim-url http://localhost:8020 -out out/following
```

| Flag | What it is |
|---|---|
| `-from` | The real start of the run, as RFC 3339. Needed |
| `-to` | The real end. Default: now |
| `-label` | The run's name, shown in its report. Needed |
| `-sim-url` | The mock inverter's HTTP address. Its `/state`, with the trace's fields and the speed, is kept in `run.json`. Without the flag none is kept, and site times are shown in UTC |
| `-out` | The directory to write into. Needed |

The inventory manager's address is the `-inventory` flag before `export`, as for the other commands.

| File | Rows |
|---|---|
| `run.json` | The label, the real start and end, and the simulator's `/state` |
| `supply_readings.csv` | Every supply reading read in the window, with its budget columns and `inverter_battery_states`: each inverter's battery state by name, separated by spaces. Its last two columns, `other_load_mw` and `connection_limit_mw`, are set on a meter's reading. An export made before they were added still loads, as a solar run |
| `decisions.csv` | Every decision made in the window |
| `gpu_samples.csv` | Every GPU sample stored in the window. Its last two columns, `pod_namespace` and `pod_name`, are the pod that was using the GPU: empty if none was. An export made before these columns were added still loads, with no pod on any sample |
| `node_power.csv` | Every node power reading stored in the window |
| `gpus.csv` | The GPUs as they are at the export, removed ones too: cluster, node, UUID, model, and the lowest and highest limit each accepts |
| `outside_budgets.csv` | Every [budget from outside](outside-budget.md) that was in force at some time in the window: id, watts, source, when it was received, its end, and when it was cleared, replaced by a later one, and first met |
| `settings.csv` | Every setting as it stood at the export: key, stored value, default, when it was stored |

Times are RFC 3339 in UTC, powers are in milliwatts as in the database, and an empty cell is a NULL. Rows are oldest first.

## The numbers

```sh
wattplane-ctl report out/following
```

```
run                        following
site hours covered         18.72  2000-03-20 14:04 to 2000-03-21 08:47
dark time, site hours      0.00
GPU energy delivered, kWh  36.70
  unspecified              36.70
lowest charge              13.1%  at 2000-03-21 07:30
limit changes              128
readings over budget       0  of 235 with a budget
```

With a line `replayed on` under the run's name when the export knows it: what the run ran on and how fast, such as "Simulation. 8 × L40S. One day replayed in 10 min." or "Real GPUs, recorded day. 8 × L40S. One day replayed in real time." A run on servers that reported real GPUs by the agent's test switch starts "Real GPUs (test switch), recorded day." `wattplane-ctl export` writes it into `run.json` from what the servers report and the simulator's speed at the time of the export (`gpu_mode`, `gpu_models`), so export a run while its servers are connected. The HTML report prints the same line under each run. It is the run line of the console's Results page ([console.md](console.md#simulation-or-real-gpus)).

A run replayed faster than real time has two clocks. Everything is counted on the site's: the `site_time` of the supply readings. A reading stands until the next one. A reading with no `site_time`, from an inverter with no clock, counts on real time. Failed reads are left out.

| Number | How it is worked out |
|---|---|
| Site hours covered | From the first good reading's site time to the last one's |
| Dark time | The site time of the readings where every inverter reported the battery empty and the site's output was zero |
| GPU energy delivered | For each reading that is not dark: what each GPU drew then, times the site time until the next reading. In total, and by the workload class of the sample |
| Lowest charge | The lowest `min_soc_pct`, and the site time of the first reading that had it |
| Limit changes | The decisions that changed a GPU's limit |
| Readings over budget | Of the readings that have a `budget_mw`: those where the nodes' base power plus the sum of the limits wanted for the GPUs, once the decisions made on that reading count, was above it. This must be zero |

### Budgets from outside

A run in which a [budget from outside](outside-budget.md) was in force has one more table, a row for each budget that at least one good reading was taken under. A run with none has nothing new.

```
budget from outside  received          ended             watts  met after  readings over it  firm, kWh  of full power  flexible, kWh  of full power
  12 (demo)          2019-09-07 11:02  2019-09-07 14:00  2,000  3.9 s      0 of 37           3.21       78.6%          1.17           28.6%
```

| Column | How it is worked out |
|---|---|
| The name | The budget's id and, in brackets, its source |
| Received, ended | The site time of the reading stored nearest to the moment the budget was received, and to the moment it stopped being in force: its end, or before it when it was cleared or a later budget took its place. "in force at the end" for one that outlasted the run |
| Watts | What all of compute could use: base power and GPUs together |
| Met after | Real seconds from its receipt to the first time base power plus the limits the GPUs enforce was at or under it, as the inventory manager stamped it. "never met" if it never was. This is real time also in a replay: a replay runs the site's clock faster, not the control loop |
| Readings over it | Of the good readings that carry its id: those where the nodes' base power plus the sum of the limits wanted for the GPUs, once the decisions made on that reading count, was above it |
| Firm and flexible, kWh | What the firm GPUs and the others drew while it was in force, in site time, counting nothing while the site was dark. A GPU with no class counts as flexible, as in the plan |
| Of full power | That energy as a share of what the same GPUs would have drawn at their highest limits, from `gpus.csv`. A dash for an export without that file |

### A run on a grid connection

A run whose readings are a meter's, at [a site on a grid connection](grid-site.md), has no dark time and no charge: the two lines are left out. It has these in their place:

```
connection limit                    3,000 W
readings over the connection limit  3          of 6 with a limit
  over from 2000-03-20 10:00        120.0 min  2 readings, at most 350 W over
  over from 2000-03-20 13:00        0.0 min    1 reading, at most 400 W over
other load, kWh                     9.70
spare energy, kWh                   5.30  the connection limit less the other load
compute used, kWh                   4.15  78.3% of the spare energy
```

These are the numbers of a run of six readings an hour apart, made up for the tests (`internal/report/grid_test.go`), in which the site goes over its limit twice. The second spell is the run's last reading, so it has no length.

| Number | How it is worked out |
|---|---|
| Connection limit | The limit of the run's last reading that has one. "none stored" when no reading has |
| Readings over the connection limit | Of the meter's readings with a limit: those where `other_load_mw`, the nodes' base power and the limits the GPUs enforced, from the samples stored with the reading, came to more than `connection_limit_mw`. Every such reading counts; none is left out or averaged away |
| The rows under it | One for each run of such readings in a row: its start on the site's clock, how long it lasted, from its first reading to the next reading that was not over, or to the run's last reading, its readings, and the most it was over by |
| Readings with no connection limit | Printed when there are any: the meter's readings taken with no limit stored |
| Other load | `other_load_mw` times the site time until the next reading |
| Spare energy | `connection_limit_mw` less `other_load_mw`, never below zero, over the same time. Nothing for a reading with no limit |
| Compute used | The nodes' base power plus what the GPUs drew, and its share of the spare energy. It counts the servers, not the GPUs alone, because the spare power has to carry both |

A run of [a recorded day of other load](grid-site.md#recorded-days-of-other-load) prints the same lines: the other load is then what the meter replayed, and the rows of spells are what `make demo-grid-days` reads. A spell's length is in site time; at the demo's speed of 144, a spell of 36 minutes is 15 seconds of real time.

A run with both kinds of reading, one during which the site's kind was changed, prints the solar lines and these.

### Energy by workload

A run whose samples name pods prints a second list under the numbers, largest energy first, and one line of totals:

```
energy by workload   class        kWh    share  held, hours  idle, hours
  demo/embeddings    firm         23.31  23.3%  71.92        0.00
  demo/finetune-1    flexible     19.48  19.5%  71.92        0.00
  demo/llm-server-1  firm         14.24  14.2%  71.92        30.00
  demo/reserved      firm         2.52   2.5%   71.92        71.92
  no workload        unspecified  2.52   2.5%   71.92        71.92
idle GPU-hours  269.76  the GPUs drew 9.44 kWh while idle (use below 5%)
longest wake, site minutes  4.8  of 6, from a released GPU's first work to its raised limit (demo/llm-server-1)
```

| Number | How it is worked out |
|---|---|
| A workload | The pod of the GPU's sample, as `namespace/name`, whatever GPUs it was on. Samples with no pod are added up under `no workload` |
| Class | The class of the workload's latest sample |
| kWh and share | Counted like GPU energy delivered: what the GPU drew at each reading that is not dark, times the site time until the next reading. The share is of all GPU energy |
| Held, hours | The site time the workload held a GPU, added up over its GPUs |
| Idle, hours | The part of that in which the GPU's use was below `controller.idle_below` as the run stored it, or 5% when it stored none |
| Idle GPU-hours | The idle hours of every entry, `no workload` too, and the energy the GPUs drew in them |
| Longest wake | Only for a run in which the controller raised a released GPU again ([settings.md](settings.md#idle-gpus)). A wake runs from the reading at which the GPU first works again to the reading at which it enforces the limit its `idle_wake` decision raised it to. The line gives the longest, how many there were, and the workload of the longest |

Nothing counts while the site is dark. There are no prices: the list is energy and time only.

**Idle energy is not saved by a lower limit.** An idle GPU draws its idle power whatever its limit is. Releasing its power lowers its limit and leaves its energy as it was; what changes is the energy of the GPUs that work.

What a GPU drew at a reading is its sample stored nearest to the reading. The two are joined on `recorded_at`, which the inventory manager stamps on both with one clock. A GPU with no sample within 30 seconds of a reading, because its agent stopped, counts as nothing.

## The HTML report

```sh
wattplane-ctl report -html out/report.html out/following out/fixed-full out/fixed-safe
```

One file for one or more runs. It carries its own styles, charts and script and loads nothing from the network, so it can be mailed or opened from a disk. It has:

- the numbers above for every run, in one table;
- for each run with pods, "Where the energy went": the list of workloads and the idle GPU-hours;
- for each run with budgets from outside, their table, with a note on how each column is counted;
- for each run on a grid connection, "The connection": the numbers above and every spell over the limit;
- for the first run, a chart over the site's time of day of the PV, the budget and the GPU power by class, and a chart of the battery's charge. For a run on a grid connection the chart has the other load and the connection limit in place of the PV, and there is no chart of charge;
- for each other run, its GPU power by class with its dark periods shaded;
- behind every chart, the readings as a table, and the simulator's state.

Every chart of power shares one scale, so the runs compare by eye.

`-html -` writes the page to standard output. That is how `make demo` gets it out of the inventory manager's pod, whose image has no shell to copy a file with:

```sh
kubectl -n wattplane exec deployment/wattplane-inventory-manager -- \
  wattplane-ctl report -html - /tmp/wattplane-demo/following /tmp/wattplane-demo/fixed-full /tmp/wattplane-demo/fixed-safe > out/demo/report.html
```
