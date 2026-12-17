# Exporting a run and reporting on it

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
| `supply_readings.csv` | Every supply reading read in the window, with its budget columns and `inverter_battery_states`: each inverter's battery state by name, separated by spaces |
| `decisions.csv` | Every decision made in the window |
| `gpu_samples.csv` | Every GPU sample stored in the window. Its last two columns, `pod_namespace` and `pod_name`, are the pod that was using the GPU: empty if none was. An export made before these columns were added still loads, with no pod on any sample |
| `node_power.csv` | Every node power reading stored in the window |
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

A run replayed faster than real time has two clocks. Everything is counted on the site's: the `site_time` of the supply readings. A reading stands until the next one. A reading with no `site_time`, from an inverter with no clock, counts on real time. Failed reads are left out.

| Number | How it is worked out |
|---|---|
| Site hours covered | From the first good reading's site time to the last one's |
| Dark time | The site time of the readings where every inverter reported the battery empty and the site's output was zero |
| GPU energy delivered | For each reading that is not dark: what each GPU drew then, times the site time until the next reading. In total, and by the workload class of the sample |
| Lowest charge | The lowest `min_soc_pct`, and the site time of the first reading that had it |
| Limit changes | The decisions that changed a GPU's limit |
| Readings over budget | Of the readings that have a `budget_mw`: those where the nodes' base power plus the sum of the limits wanted for the GPUs, once the decisions made on that reading count, was above it. This must be zero |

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
- for the first run, a chart over the site's time of day of the PV, the budget and the GPU power by class, and a chart of the battery's charge;
- for each other run, its GPU power by class with its dark periods shaded;
- behind every chart, the readings as a table, and the simulator's state.

Every chart of power shares one scale, so the runs compare by eye.

`-html -` writes the page to standard output. That is how `make demo` gets it out of the inventory manager's pod, whose image has no shell to copy a file with:

```sh
kubectl -n wattplane exec deployment/wattplane-inventory-manager -- \
  wattplane-ctl report -html - /tmp/wattplane-demo/following /tmp/wattplane-demo/fixed-full /tmp/wattplane-demo/fixed-safe > out/demo/report.html
```
