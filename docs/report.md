# Reports

This page is for a person who wants the numbers of a run outside the console: how a run is exported, what each number means, and how runs are compared with a fixed cap. The console's Results page uses the same code.

Every example on this page comes from simulated GPUs on the local cluster, or from a short run made for the tests. None is a measurement on real GPUs.

## Export a run

A run is what WattPlane stored between two moments of real time. `wattplane-ctl` writes it to files, and works out its numbers from the files alone.

```sh
wattplane-ctl export -from 2027-05-01T09:00:00Z -to 2027-05-01T09:10:00Z \
  -label following -sim-url http://wattplane-sim.wattplane:8020 -out out/following
```

| Flag | What it is |
|---|---|
| `-from` | The real start of the run, as RFC 3339. Needed |
| `-to` | The real end. Now, when left out |
| `-label` | The run's name, shown in its report. Needed |
| `-sim-url` | The simulator's HTTP address, for a replay. Without it, site times are shown in UTC |
| `-out` | The directory to write into. Needed |

Export a run while its servers are connected: the export keeps what they are, simulated or real. It writes `run.json`, which says what the run ran on, and one CSV file for each kind of row: `supply_readings.csv`, `decisions.csv`, `gpu_samples.csv`, `node_power.csv`, `gpus.csv`, `outside_budgets.csv` and `settings.csv`. Times are RFC 3339 in UTC, powers are in milliwatts, and an empty cell means no value.

## The numbers

```sh
wattplane-ctl report out/following
```

```
run                        following
replayed on                Simulation. 8 × L40S. One day replayed in 10 min.
site hours covered         18.72  2000-03-20 14:04 to 2000-03-21 08:47
dark time, site hours      0.00
GPU energy delivered, kWh  36.70
lowest charge              13.1%  at 2000-03-21 07:30
limit changes              128
readings over budget       0  of 235 with a budget
```

The line `replayed on` says what the run ran on: "Simulation", or "Real GPUs, recorded day", then the GPUs and how long a day took.

A replay has two clocks, real time and the time at the site. Everything is counted on the site's clock, and a reading stands until the next one.

| Number | How it is worked out |
|---|---|
| Site hours covered | From the first good reading's site time to the last one's |
| Dark time | Downtime: the site time of the readings at which the battery was empty and the site gave no power |
| GPU energy delivered | For each reading with power: what each GPU drew then, times the site time until the next reading. In total, and for firm and flexible work |
| Lowest charge | The battery's lowest charge, and when |
| Limit changes | The decisions that changed a GPU's limit |
| Readings over budget | The readings at which the servers' base power plus the limits wanted for the GPUs was above what WattPlane had worked out as available. This must be zero |

What a GPU drew at a reading is its sample stored nearest to it. A GPU with no sample within 30 seconds, because its agent stopped, counts as nothing.

### A replay of an EV charging site

Such a run has no battery, so the dark time and the lowest charge are left out. The report says "connection limit" for the grid connection and "other load" for the charger load.

| Number | How it is worked out |
|---|---|
| Readings over the connection limit | The readings at which the charger load, the servers' base power and the limits the GPUs enforced came to more than the grid connection. Every such reading counts |
| The rows under it | One for each stretch of such readings: its start, its length in site time, and the most it was over by |
| Other load | The charger load, as energy |
| Spare energy | The grid connection less the charger load, never below zero, as energy |
| Compute used | What the servers and the GPUs drew, and its share of the spare energy. It counts the servers, because the spare power has to carry both |

A rack, a room or a venue prints the same lines, with no other load.

### External caps

A run in which an [external cap](external-cap.md) was in force has one row for each cap. The report calls it a budget from outside.

| Column | How it is worked out |
|---|---|
| The name | The cap's id and, in brackets, its source |
| Received, ended | The site time of the reading nearest to the moment the cap was received, and to the moment it stopped being in force |
| Watts | What all of compute could use: servers and GPUs together |
| Met after | Real seconds from its receipt to the first time the servers' base power plus the limits the GPUs enforce was at or under it, also in a replay |
| Readings over it | Of the readings taken under it: those at which base power plus the limits wanted for the GPUs was above it |
| Firm and flexible, kWh | What GPUs with firm work and with flexible work drew while it was in force, and that as a share of what they draw at their highest limits |

### Energy by workload

A run whose samples name pods has a list of workloads, largest energy first:

```
energy by workload   class        kWh    share  held, hours  idle, hours
  demo/embeddings    firm         23.31  23.3%  71.92        0.00
  demo/llm-server-1  firm         14.24  14.2%  71.92        30.00
  no workload        unspecified  2.52   2.5%   71.92        71.92
idle GPU-hours  269.76  the GPUs drew 9.44 kWh while idle (use below 5%)
```

These rows are from simulated GPUs, on a replay of three days.

| Number | How it is worked out |
|---|---|
| A workload | The pod on the GPU, as `namespace/name`, whatever GPUs it was on. GPUs with no pod are added up under `no workload` |
| kWh and share | Counted like GPU energy delivered. The share is of all GPU energy |
| Held, hours | The site time the workload held a GPU, added up over its GPUs |
| Idle, hours | The part of that in which the GPU's use was below `controller.idle_below`, 5% as installed |
| Idle GPU-hours | The idle hours of every row, and the energy the GPUs drew in them |
| Longest wake | Printed when idle GPUs gave up their power: the longest time from a released GPU's first work to its raised limit |

**A lower limit saves no energy on an idle GPU.** An idle GPU draws its idle power whatever its limit is. Reclaiming its power changes the energy of the GPUs that work.

## The HTML report

```sh
wattplane-ctl report -html out/report.html out/following out/fixed-cap
```

One file for one or more runs, which loads nothing from the network. It has the numbers above for every run in one table, and charts over the site's time of day on one scale, so runs compare by eye.

## Comparing with a fixed cap

A fixed cap is one limit held on every GPU for the whole run, in place of following the site. There are two ways to compare with one.

- **Run it**, on every kind of site. Start a replay of the same day with "Fixed cap" on, then open Compare in the console ([console.md](console.md#compare)) or give both exports to `wattplane-ctl report -html`.
- **Calculate it**, on a Solar + battery site. The simulator works out the downtime at full power and the best fixed cap ([simulator.md](simulator.md#the-best-fixed-cap)). Results shows both beside the run as "Same day, three ways", and says that they are calculated, not run.

A run with idle GPUs, an external cap or a fixed cap of its own is not set against a calculated cap.
