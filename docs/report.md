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
| `gpu_samples.csv` | Every GPU sample stored in the window |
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

What a GPU drew at a reading is its sample stored nearest to the reading. The two are joined on `recorded_at`, which the inventory manager stamps on both with one clock. A GPU with no sample within 30 seconds of a reading, because its agent stopped, counts as nothing.

## The HTML report

```sh
wattplane-ctl report -html out/report.html out/following out/fixed-full out/fixed-safe
```

One file for one or more runs. It carries its own styles, charts and script and loads nothing from the network, so it can be mailed or opened from a disk. It has:

- the numbers above for every run, in one table;
- for the first run, a chart over the site's time of day of the PV, the budget and the GPU power by class, and a chart of the battery's charge;
- for each other run, its GPU power by class with its dark periods shaded;
- behind every chart, the readings as a table, and the simulator's state.

Every chart of power shares one scale, so the runs compare by eye.

`-html -` writes the page to standard output. That is how `make demo` gets it out of the inventory manager's pod, whose image has no shell to copy a file with:

```sh
kubectl -n wattplane exec deployment/wattplane-inventory-manager -- \
  wattplane-ctl report -html - /tmp/wattplane-demo/following /tmp/wattplane-demo/fixed-full /tmp/wattplane-demo/fixed-safe > out/demo/report.html
```

## The night level

```sh
wattplane-ctl report -night-level out/following
```

Prints one number, in watts: the lowest mean GPU limit at any reading between 20:00 and 05:00 at the site, rounded down to 10 W. A GPU's limit at a reading is the enforced limit of its sample stored nearest the reading. `make demo` holds every GPU at this level in its `fixed-safe` run: the one fixed limit that the following run shows the site can carry through its night.
