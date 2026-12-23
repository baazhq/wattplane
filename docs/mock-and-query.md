# Mock inverter and query client

The numbers of the kind cluster on this page are those of the `l40s` fleet: `make kind-up FLEET=l40s`.

## wattplane-sim

Serves one scenario of `testdata/wattplane-sunspec-mock.yaml` over Modbus TCP. `testdata/wattplane-sunspec-mock-large.yaml` holds the same scenarios for an inverter 6.3 times the size, 63 kW: the kind cluster serves it when its simulated fleet draws 10 kW or more at full power, so that every GPU rests at its highest limit. With a `replay:` block in its config file it replays a day in place of the scenarios: see [Replaying a day](#replaying-a-day).

| Flag | Default | Meaning |
|---|---|---|
| `-data` | `testdata/wattplane-sunspec-mock.yaml` | data file |
| `-scenario` | `night_discharge` | scenario served first |
| `-addr` | `:5020` | Modbus TCP listen address |
| `-unit` | `1` | unit ID it answers |
| `-cycle` | `0` (off) | step through the scenarios in order at this interval |
| `-http` | `:8020` | HTTP control address; empty turns it off |
| `-best-hold` | off | print [the best fixed limit](#the-best-fixed-limit) of the replay in the config file and exit; takes `-gpus`, `-base-w`, `-min-w`, `-max-w`, `-margin-pct` and `-days` |

What it serves:

- The scenario's `registers.words`, starting at wire address `registers.start` (40000), as holding registers. Only function code 3 is served.
- A read outside that block gets Modbus exception 2 (illegal data address). That is what makes a scanner's probes at 0 and 50000 fail cleanly.
- Writes, and the other function codes, get exception 1 (illegal function). The mock is read-only, like the agent's view of the inverter.
- A request for another unit ID gets exception 11 (gateway target failed to respond).

HTTP control:

| Route | Does |
|---|---|
| `GET /scenario` | the scenario being served: id, note, site values, expected numbers |
| `GET /scenarios` | every scenario, with the current one marked |
| `POST /scenario/{id}` | switch scenario; 404 for an unknown id |

The simulator has more routes, for [replaying a day](#the-replay-over-http). All of them are served whether a replay runs or the scenarios do.

### Replaying a day

`wattplane-sim` can play one day of a solar trace forward in place of the scenarios. It starts on a replay when the `replay:` block of its [config file](configuration.md#replaying-a-day) names a trace, and it starts or stops one while it runs when it is told to [over HTTP](#the-replay-over-http). The scenarios are frozen moments with registers worked out ahead of time; a replay has a battery that fills and drains and a load that is what the fleet really draws, and builds its registers from the state of the moment on every read.

**The trace file.** Lines starting with `#` come first and carry `source`, `date`, `clock` (the offset from UTC, such as `+10:00`), `step_seconds` and `peak_mw`. Other `#` lines are kept and given out by `GET /traces`. The console reads ten of them: `source_url` (the page of the dataset the trace was made from, which the console links to), `name` and `place` (what the page calls the day and where it was recorded or calculated for), `region` (a trace without it is not listed), `kind` (`recorded`, `weather`, `scaled` or `calculated`), `note` (something to know about the trace's days that its rows do not say, such as `snow on the modules on every day`, which the Replay page shows under the title), for a day worked out or calculated for a place `latitude` (degrees, north above zero) and `panel_tilt_degrees`, and for a run of several days `days` and `day_scale_pct` (each day's share of the sun in percent, separated by commas, with one more for the morning after the last day). Then a header line `t_seconds,pv_fraction` and one row per step, from midnight to the end of the day. `t_seconds` counts from midnight of `date` on the trace's clock. The rows may also cover several whole days, up to 32, with `t_seconds` counting on from midnight of `date`: a recording of the days of a run. Such a file must have `days`, the length of its run, and hold one day of rows more than that, because a run of N days starts at 14:00 on day 1 and ends at 14:00 on day N + 1. It cannot have `day_scale_pct`: a recording of several days cannot also be scaled. The replay plays each day from that day's own rows. Rows that are not a whole number of days are an error. `pv_fraction` is the array's output as a fraction of its rating, from 0 to 1. `testdata/traces/sample-day.csv` is a made-up day at a 4-second step: a half sine wave from 06:10 to 18:20 that peaks at 0.95, with two dips to half the curve, from 13:10 to 13:25 and from 14:40 to 14:50.

**The model.** It steps every 250 ms of real time. Each step covers 250 ms × `speed` of site time.

1. Sun: the mean `pv_fraction` over the step, times `pv_peak_w`, times the day's scale when the run has [several days](#several-days).
2. Load: the base power plus the GPU draw of every live node, read from the inventory manager's `ListNodes` once a second.
3. Intake: what the inverter takes in to serve the load. That is the load divided by the inverter's efficiency, plus its own use. With no [losses](#losses) it is the load.
4. If the sun gives more than the intake, the rest charges the battery, up to `max_charge_w` and up to full. Sun the battery cannot take is not produced: the PV reported is the intake plus the charge, the way an inverter holds its panels back.
5. If the sun gives less than the intake, the battery makes up the difference, up to `max_discharge_w` and down to the reserve.
6. If the intake still cannot be met, the site goes **dark**: the output is zero, the load is not served, and the sun charges the battery. It stays dark until the charge is above the reserve plus `restart_margin_pct`. The cluster itself keeps running; dark is a state the simulator reports.

#### Losses

Real equipment loses energy at every conversion. Three keys of `replay.site` put that into the model. With none of them set nothing is lost, and the model is what it was before they existed.

| Key | What it does |
|---|---|
| `inverter_efficiency_pct` | From 50 to 100, 100 when left out. To serve a load the inverter takes in the load divided by this |
| `own_use_w` | In watts, 0 when left out. What the inverter draws for itself. It is added to the intake in every step |
| `battery.round_trip_efficiency_pct` | From 50 to 100, 100 when left out. Of the energy sent into the battery, this much comes out again |

- **The inverter.** A load of 1,000 W with an efficiency of 95% and an own use of 60 W takes 1,000 ÷ 0.95 + 60 = 1,112.6 W into the inverter. The AC output is still 1,000 W.
- **The battery.** The round-trip loss is split evenly between charging and discharging: energy going into the battery is multiplied by the square root of the round-trip efficiency, and energy coming out is divided by it. At 96%, an hour of charging at 1,000 W stores 1,000 × √0.96 = 979.8 Wh, and an hour of discharging at 1,000 W takes 1,000 ÷ √0.96 = 1,020.6 Wh out of the store.
- **The rates.** `max_charge_w` and `max_discharge_w` bound the power at the battery: what is sent into it before the loss, and what comes out of it after the loss.
- **What is reported.** The PV reported is what the inverter takes in for the load plus what goes into the battery. The battery's power is the power at the battery. The AC output is the load. So with losses the PV and the battery together are more than the AC output.
- **When dark.** The output is off but the inverter still draws its own use: from the sun first, then from the battery, which may take the charge below the reserve.

The site controller does not correct its budget for these losses. It leaves a margin above the reserve in its plan instead: see [the reserve margin](settings.md#the-reserve-margin). On the kind cluster the three keys are 95, 60 and 96. They are working values, until a power engineer has reviewed the model.

#### Several days

With `loop: true` the trace starts again at midnight. The site time keeps counting and the battery keeps its charge, so a replay can run for several days. `replay.day_scale_pct` makes those days differ: a list of numbers from 0 to 100.

- Day 1 is the day, on the trace's clock, in which the replay starts. A replay started at 14:00 is in day 1 until midnight.
- The n-th number scales the trace's fractions on day n: with `[100, 54]`, day 2 gives 54% of day 1's sun at the same time of day.
- Days past the end of the list use the last number.
- With no list every day plays as recorded.

`GET /state` says which day of the run it is, `day`, and that day's number, `day_scale_pct`. On the kind cluster `demo-days.yaml` of the ConfigMap `wattplane-sim` is the recorded day with `day_scale_pct: [100, 54, 45, 100]`; the 54 and 45 are example levels for an average day and a dull one.

**The registers.** The same map as the scenarios: models 1, 103, 120, 124 and 160 from wire address 40000. A point not listed here is not implemented.

| Point | What it is |
|---|---|
| Model 160 `DCW`, inputs 1 and 2 | The PV reported, split in two |
| Model 160 `DCW`, input 3 and input 4 | Battery charging, and battery discharging |
| Model 160 `Tms`, every input | The site time, in seconds since 2000-01-01 00:00:00 UTC, from the trace's `date`, `clock` and the replay's position |
| Model 103 `W` | The AC output: the load, or zero when dark. With [losses](#losses) it is less than the PV and the battery together |
| Model 124 `ChaState` | The charge, in percent |
| Model 124 `ChaSt` | What the battery is doing: charging, discharging, full or holding; empty when dark |
| Model 120 `WRtg`, `WHRtg`, `MaxChaRte`, `MaxDisChaRte`; model 124 `MinRsvPct`; model 1 | Fixed, from `replay.site` |

Each scale factor is picked once, when the replay starts, to keep the most decimals with which the largest value still fits, and stays fixed for the run.

#### The replay over HTTP

These routes are served in both modes, beside the scenario routes. Answers are JSON. A request that cannot be done answers with `{"error": "..."}` and changes nothing.

| Route | Does |
|---|---|
| `GET /state` | With a replay running: `running: true`, `site_time`, `hours_done` (site hours since the replay's start), `pv_available_w`, `pv_reported_w`, `charge_pct`, `battery_w` (positive when discharging), `load_w`, `dark`, `speed`, `day` and `day_scale_pct` (the day of the run and what its sun is scaled by), and under `trace` the trace's file name, `name`, and its `source`, `date`, `clock`, `step_seconds` and `peak_mw`. With none: `running: false` and `scenario`, the scenario being served |
| `GET /traces` | Every `.csv` file of the trace directory (`trace_dir`), by name: its `name`, its `#` lines under `fields`, and under `facts` the day's `full_output_hours` (the sum of the fractions times the step), `first_output` and `last_output` (the start of the first row with output and the end of the last, as `HH:MM:SS`, and as `first_output_seconds` and `last_output_seconds`), and `highest_fraction`. `facts` is the trace's first day; `days` has the same facts for each day of rows, one for most traces and N + 1 for a recording of a run of N days. A file that is no trace has `error` in place of the rest |
| `GET /traces/{name}/series?points=288` | The fractions of all the trace's days averaged into that many equal parts from midnight of the first, under `fractions`, with `seconds_per_point`. `points` is from 1 to the trace's number of rows; left out it is 288, one part for every 5 minutes |
| `GET /site` | The site the simulator was configured with: `replay.site` of its config file. 404 when the file has no `replay:` block |
| `POST /replay` | Starts a replay, or starts it again when one runs. Answers with the state after the replay's first step |
| `POST /replay/stop` | Ends the replay and serves the scenario `midday_surplus` again. Answers with the state. With no replay running it changes nothing |
| `POST /hold` | Plays the site model with every GPU held at one limit and answers with what that gives. It starts no replay |

**`POST /replay`** takes a JSON body:

```json
{
  "trace": "aemo-solar-2019-09-07.csv",
  "speed": 144,
  "start": "14:00",
  "day_scale_pct": [100, 54, 45, 100],
  "site": {"rated_ac_w": 5000, "pv_peak_w": 10000, "battery": {"capacity_wh": 32000, "reserve_pct": 10}}
}
```

| Key | What it is |
|---|---|
| `trace` | The file name of a trace of the trace directory. A name, never a path |
| `trace_content` | In place of `trace`: the content of a trace file |
| `trace_name` | With `trace_content`: the name `GET /state` gives it. Left out, the name is empty |
| `speed`, `start` | Left out, the `speed` and `start` of the config file's `replay:` block |
| `day_scale_pct` | The [day scales](#several-days). Left out, every day is as recorded |
| `site` | The four sizes to use in place of the configured ones: `rated_ac_w`, `pv_peak_w`, `battery.capacity_wh` and `battery.reserve_pct`. One left out keeps the configured size. A request that names `rated_ac_w` gets the battery's `max_charge_w` and `max_discharge_w` and the inverter's `own_use_w` multiplied by that size over the configured `rated_ac_w`: a battery with the configured rates behind an inverter ten times the size could not give what the sun leaves uncovered, and the site would be dark with a full battery. A request for the configured size changes nothing. Every other number of the site, the losses in percent among them, is always the configured one |

A replay started this way always starts its trace again at midnight. It needs a `replay:` block in the config file, for the site: without one the answer is 409. The simulator is not restarted, so the site controller keeps its connection: its next reading is of the replayed site.

**`POST /hold`** takes the same keys, and:

| Key | What it is |
|---|---|
| `gpus`, `base_w` | The number of GPUs, and what all the servers draw without them, in watts |
| `limit_w` | The limit to hold every GPU at. Left out, the [best fixed limit](#the-best-fixed-limit) is found first, 1 W apart, from `max_w` down to `min_w` |
| `min_w`, `max_w` | A GPU's range of limits. Needed with no `limit_w` |
| `margin_pct` | With no `limit_w`: the points of charge above the reserve the best fixed limit keeps the battery at or above |
| `days` | How many times 24 site hours to play. Left out, 1; at most 31 |

It answers with `found`, `limit_w`, `best` (true when the limit is the best fixed limit it found), `hours` (the site time played), `dark_hours`, `gpu_energy_wh` (the limit times the number of GPUs, for the time the site was not dark) and `lowest_charge_pct`. When no limit was given and none of the range keeps the site up, `found` is false and `reason` says so. It plays the code of `-best-hold`, in the replay's own steps, so `speed` must be 10 or more.

On the kind cluster the deployment starts on `sim.yaml` of the ConfigMap `wattplane-sim`: the scenarios, with the site of a replay and no trace. `hack/demo/check-replay-api.sh` starts the recorded day over HTTP, checks the site time's pace and the controller's readings, asks `POST /hold`, and stops the replay again. The file `replay.yaml` of the same ConfigMap starts the simulator on a replay of the sample day: `hack/demo/check-replay.sh` restarts the simulator on it, checks the site time's pace, the charge, the controller's readings and the `site_time` it stores, and switches back.

The scenarios do not implement `Tms`, so with them the site controller stores no `site_time`.

#### A grid connection

`POST /replay` with `"kind": "grid"` plays a site on a grid connection ([grid-site.md](grid-site.md)) in place of the solar site:

```json
{"kind": "grid", "speed": 144, "start": "14:00", "site": {"connection_limit_w": 3000, "other_load_peak_w": 0}}
```

| Key | What it is |
|---|---|
| `kind` | `solar_battery`, also when left out, or `grid` |
| `trace` | Not needed for a grid replay. With none the simulator plays a day on which the other load is 0 W from start to end, on today's date and a UTC clock. With the file name of [a recorded day of other load](#recorded-days-of-other-load), or its content in `trace_content`, it plays that day: the other load is each row's `load_fraction` times `site.other_load_peak_w`. A solar trace is refused, as a trace of other load is by a solar replay |
| `site.connection_limit_w` | The connection's limit, for `GET /state`. Left out, the site has none. The site controller does not get it from here: it reads `site.connection_limit` from the settings |
| `site.other_load_peak_w` | The other load's peak, which a recorded day of other load is scaled to. Left out, 0 |

While a grid replay runs the simulator serves a meter over Modbus, SunSpec model 203, whose total power is the other load, in place of the inverter, MPPT and storage models. It keeps one model 160 with a single input for `Tms`, the site's clock: a meter model has none. It needs no `replay:` block in the config file.

`GET /state` of a grid replay has `kind: "grid"`, `connection_limit_w` (left out when the site has none), `other_load_w`, `left_for_compute_w` (the limit less the other load, never below zero) and `over_limit` (whether the other load and `load_w`, the load the simulator was last told, are together above the limit), with `site_time`, `hours_done` and `speed` as for any replay. The last two are left out with the limit when the site has none. The sun and battery numbers mean nothing in it, and `trace.name` is empty for the day with no trace. A solar replay's state has `kind: "solar_battery"`.

`POST /hold` refuses a grid replay: the best fixed limit is found against a battery running out.

`POST /replay/stop` ends it, and the simulator serves the solar scenario again.

### The real day

Every trace in `testdata/traces/` that the console lists is made from real data: recorded in Australia and in Helsinki, or worked out by PVGIS from weather records for Central Asia. The seven calculated clear-sky days (`calculated-*.csv`, made with pvlib for Helsinki, Tashkent and Almaty) are no longer shipped. A file with `# kind: calculated` is still read, by the simulator and by the console, which calls it "Calculated": someone may bring one. The console's tests keep a small one in `internal/console/testdata/`.

`testdata/traces/aemo-solar-2019-09-07.csv` is one day of a real solar plant, 7 September 2019: AEMO's 4-second solar generation, from the "Solar Power Dataset (4 Seconds Observations)", Monash University, Zenodo, doi:10.5281/zenodo.4656027, CC BY 4.0. The plant is not named. Each reading is divided by the 99.9th percentile of the whole series, 116.2 MW; a negative value is 0 and a value above the peak is 1. On the kind cluster its replay config is `demo-day.yaml` of the ConfigMap `wattplane-sim`. The simulator multiplies each fraction by the site's `pv_peak_w`, 10,000 W there, so a row of 0.50 is 5,000 W of sun.

`hack/demo/solartrace` makes the file. It uses the Go standard library only, downloads the dataset (0.8 MB) unless `-zip` names a copy, and checks its MD5.

```sh
go run ./hack/demo/solartrace list                       # one line per day, and the day picked
go run ./hack/demo/solartrace convert -date 2019-09-07   # writes the trace, prints battery_until and ready_by
```

`list` prints for each day its energy as hours at full output, its number of dips, whether it has a flat zero stretch in daylight, and the first time its output passes 33% of the peak, which is the kind fleet's full draw of 3,300 W on a 10 kW array. A dip is a fall of at least 30% of the peak within 5 minutes that is back to within 10% of the peak of where it fell from, within 30 minutes of its lowest point. A flat zero stretch is 10 minutes or more at zero between the day's first and last output.

The day is picked by rule, not by eye: of the days of September 2019 with no flat zero stretch in daylight, the one with the most energy among those with at least two dips. That is 7 September: 7.75 hours at full output and 3 dips. Its output first passes 33% at 07:23:08, so the demo sets `controller.battery_until=07:30`, the next quarter hour. Its output is last at or above 33% at 16:44:20. `convert` also prints the time to store as `controller.ready_by`: two hours before that, rounded down to a quarter hour, 14:30.

The array needs no resizing for this day. Replayed from 14:00 with a full battery and the battery paced until 07:30, the charge is back at 99% or more, which is what full means here, before 14:00 the next day, so a run ends as it started and `pv_peak_w` stays at 10,000 W.

**The day's clock is placed by the sun, not read from the file.** The dataset is one run of 7,397,222 readings with one start time, 1 August 2019 00:00:03, and a header that says no reading is missing. Counted at 4 seconds a reading, the first day fits the clock: the sun is up from about 07:00 to 17:30, taken as UTC+10. On the second day the output stops at 10:55, and from then on the sun would rise near 19:30 and set near 06:00: about 11.5 hours of readings are not in the file. More holes follow from mid November 2019.

So `solartrace` cuts the series into days at its nights, and places each day's clock so that the middle of its output falls on the plant's solar noon. Solar noon by the clock is measured on the first day, which is on the clock as recorded, and moved to each later date by the equation of time. The middle of a day's output is the median over the days around it, so a cloudy morning does not move it. That is good to about ten minutes. `list` shows for every day whether its clock is as recorded or placed.

Only that one hole lies before September 2019. Later months come after more holes, some of which may hide whole days, so their dates may be off by a day or two; `list` prints them, and the pick leaves them out.

**Runs of several real days.** The recording goes on for eleven months, so runs of several days are cut from it as they were recorded, with no scaling.

```sh
go run ./hack/demo/solartrace windows -days 3                                             # every run of 3 days, and two picks
go run ./hack/demo/solartrace convert -date 2020-03-18 -days 3 -name "Three typical days" # writes the run
```

`windows -days N` prints every start date from which the recording has N + 1 whole days in a row that can make a run of N days: none of them has a flat zero stretch in daylight, and no hole of the recording lies between them. For each it prints the mean full hours of those days and the lowest day. Then it names two picks by rule: the **typical** run, whose mean is nearest the median of all the runs' means, and the **dullest**, whose mean is the lowest. Of two alike the earlier is taken.

`convert -date D -days N` writes `testdata/traces/aemo-solar-<D>-<N>-days-recorded.csv`: N + 1 days of rows, one a minute, each the mean of that minute's fifteen readings, with `# kind: recorded`, `# days: N`, `# region: Australia`, the same `# source`, `# clock` and `peak_mw` as the one day, and `# source_url`, the dataset's page. `-name` is the file's `# name` line. Each day of a run keeps its own clock placed by the sun, as above.

Eight such files are in `testdata/traces`, the typical and the dullest run for 2, 3, 5 and 7 days:

| Run | Typical | Mean full hours | Dullest | Mean full hours | Its lowest day |
|---|---|---|---|---|---|
| 2 days | from 18 August 2019 | 7.11 | from 25 April 2020 | 1.58 | 1.40 |
| 3 days | from 18 March 2020 | 7.22 | from 24 April 2020 | 2.60 | 1.40 |
| 5 days | from 20 August 2019 | 7.27 | from 22 April 2020 | 3.43 | 1.40 |
| 7 days | from 16 March 2020 | 7.24 | from 20 April 2020 | 3.77 | 1.40 |

The means are over all N + 1 days of rows. The four dullest runs end on the same three dull days, 25 to 27 April 2020. The runs of 2020 come after seven holes of the recording, so their dates are counted from its start and may be a day or two off; their `# source` line says so. The two runs of August 2019 lie before those holes.

### Recorded days of other load

A trace of other load is the second kind of trace file. Its `#` lines carry `source`, `use` (what the load is, such as `office building`), `date`, `clock`, `step_seconds` and `peak_w`, the peak of its source in watts, in place of `peak_mw`. Then the header line `t_seconds,load_fraction` and one row per step: the load as a fraction of that peak, from 0 to 1. `step_seconds` is the source's own step, 3600 for an hourly meter, and the simulator holds each value until the next row: it works nothing out between two readings. The rows cover one day, or several whole days with `# days: N` and N days of rows: a run of a recorded day starts at its first midnight. It cannot have `day_scale_pct`. `GET /traces` marks such a file `"load": true`, and `GET /state` of its replay has `use` and `peak_w` under `trace`.

`hack/demo/loadtrace` makes the files from local copies of the sources, which are not in the repository and are not downloaded. It uses the Go standard library only.

```sh
go run ./hack/demo/loadtrace list    -source charging-station -file Measurement_data.xlsx   # one line per day, and the three runs
go run ./hack/demo/loadtrace convert -source charging-station -file Measurement_data.xlsx   # writes the three trace files
go run ./hack/demo/loadtrace list    -source office -file electricity.csv
go run ./hack/demo/loadtrace convert -source office -file electricity.csv
```

A third command, `room`, reads every reading of a source, with no day left out, and prints what the load leaves for a fleet on a limit: the hours read, the hours above the limit with the fleet at full power and at its lowest, the energy the GPUs can take as a share of full power, and the fixed cap that fits at the source's recorded peak. [charging-site-numbers.md](charging-site-numbers.md) takes its numbers of the whole recording from it:

```sh
go run ./hack/demo/loadtrace room -source apartment-garage \
  -file "Dataset 5_AMS data from garage Bl2.csv" \
  -limit-w 40000 -base-w 8000 -gpus 32 -min-w 200 -max-w 700
```

`Measurement_data.xlsx` is from <https://github.com/DESL-EPFL/Level-3-EV-charging-dataset>; the tool reads the workbook's two sheets itself and adds the two plugs minute by minute. `electricity.csv` is `data/meters/raw/electricity.csv` of the zip of <https://doi.org/10.5281/zenodo.3887306> (595 MB); the tool reads one building's column. `list` says for every day whether it is fit and why not. [grid-site.md](grid-site.md#recorded-days-of-other-load) has the rules, the three runs and what was found in each source.

### Measured days from Helsinki

The six `testdata/traces/fmi-helsinki-*-days-recorded.csv` files are the measured output of the Finnish Meteorological Institute's own solar system in Helsinki (Kumpula): "PV production data with ancillary PV and meteorological data including solar radiation measurements from FMI's outdoor solar laboratories in Helsinki, Kuopio and Sodankylä (Finland)", version 4, doi:10.57707/fmi-b2share.c7b3ec9f19324a6497639d6d8c0cde84, <https://fmi.b2share.csc.fi/records/238fk-zyw57>, CC BY. Cite Karhu, Lindfors, Wandji Nyamsi et al. 2026, Geoscience Data Journal 13(1), e70039, <https://doi.org/10.1002/gdj3.70039>.

`solartrace` reads a local copy of `FMI_Helsinki_PV.csv` (428 MB, MD5 `7703e57c832060b8dc6ab94299ecbeeb`). It does not download it, and the file is not in the repository. A gzipped copy, named `.gz`, is read too.

```sh
go run ./hack/demo/solartrace list    -source fmi-helsinki -file FMI_Helsinki_PV.csv -month 06
go run ./hack/demo/solartrace windows -source fmi-helsinki -file FMI_Helsinki_PV.csv -month 06 -days 3
go run ./hack/demo/solartrace convert -source fmi-helsinki -file FMI_Helsinki_PV.csv -date 2017-06-22 -days 3 -name "Three typical June days"
```

`-month` keeps the days of one month, of any year; for `windows` every day of a run must be in it. `list`, `windows` and `convert -days` otherwise work as for the Australian recording.

What the file holds, read from its 67 lines of header and its rows:

| | |
|---|---|
| Time step | One row a minute, 3,340,800 rows from 26 August 2015 to 31 December 2021 with none missing. `utctime` is UTC, written `2015-08-26 00:01:00`, and is the end of the minute the row covers |
| Output | `pv_inv_out`, in watts: the inverter's output to the grid (AC). `pv_inv_in`, `pv_str_1` and `pv_str_2` are the DC side and are not used |
| No output | `pv_inv_out` is never zero. It is empty while the inverter is off: at night, and under snow |
| Rated power | Not in the header. The highest reading is 20,224 W |
| Tilt and direction | The header gives the tilt of the plane of the modules, 15 degrees. It does not give the direction they face |
| Snow | `vis_SnoP`, by eye from the data: 0 no snow on the modules, 1 unclear, 2 probably at least partially covered, 3 probably extensively covered, 4 probably totally covered. One value for each UTC day |
| Quality | `dataQC`: 0 missing data or serious problems, 1 no or only minor problems, 2 unclear. One value for each UTC day; 35 days are 0 and none is 2. `Viss_instant` and `Viss_day` are flags of another quality check; the header names the filters by number only, so they are not used |

How a trace is made from it:

- The clock is `+02:00`, Finnish standard time, all year. The minute that starts at a time is the row stamped a minute later.
- A minute with no reading is 0. Each reading is divided by the 99.9th percentile of all the minutes, 18,961 W.
- A day is left out of every run when `dataQC` is 0, or when it has more than ten minutes in a row of daylight with no reading and the file does not say the modules were under snow (`vis_SnoP` below 2). Daylight is a global radiation, `GLOB_PT1M_AVG`, of 50 W/m² or more. That leaves out 42 of the 2,319 whole days.
- Days with snow on the modules (`vis_SnoP` 2 or more, 358 days) are real and are kept: under snow the inverter does not start, and the output is 0. `list` and `convert` print which days they are, and `convert` writes them into the trace file as its `# note` line, such as `snow on the modules on every day` or `snow on the modules on 7 December`. The Replay page shows that line, so a week with no output says why.

The six files, picked by the same rule as the Australian runs, from the runs whose days are all in the month:

| File | Pick | Full hours of its days |
|---|---|---|
| `fmi-helsinki-2017-06-22-3-days-recorded.csv` | June, 3 days, typical | 6.11, 5.30, 6.49, 7.22 |
| `fmi-helsinki-2016-06-16-7-days-recorded.csv` | June, 7 days, dullest | 0.68, 3.83, 0.99, 2.15, 5.77, 7.89, 6.78, 4.54 |
| `fmi-helsinki-2019-03-01-3-days-recorded.csv` | March, 3 days, typical | 2.52, 2.15, 2.35, 0.70 |
| `fmi-helsinki-2018-03-06-7-days-recorded.csv` | March, 7 days, dullest: named "Seven March days under snow" | 0.03, 0.06, 0.00, 0.00, 0.00, 0.00, 0.00, 0.01, all under snow |
| `fmi-helsinki-2017-12-07-3-days-recorded.csv` | December, 3 days, typical | 0.01 (snow), 0.02, 0.14, 0.04 |
| `fmi-helsinki-2016-12-19-7-days-recorded.csv` | December, 7 days, typical | 0.04, 0.05, 0.02, 0.01, 0.14, 0.00, 0.03, 0.12 |

A typical December day in Helsinki gives these modules a few hundredths of a full-sun hour. A clear sky on 21 December, with panels at 40 degrees, would give 1.4.

The dullest March week is a week under snow, not a week of dull weather: the modules were covered on all eight days, so the inverter hardly started. The run is named for that, and its `# note` line says it.

### Runs worked out from weather records, Central Asia

The nine `testdata/traces/pvgis-*-days-weather.csv` files are not recordings of a plant. They are the hourly output that [PVGIS](https://re.jrc.ec.europa.eu/pvg_tools/en/#HR) 5.3, the European Commission's Photovoltaic Geographical Information System, works out for a place from satellite and weather records of the dates: real weather, calculated power. Their `# kind` is `weather`, and the console says so beside each of them.

`solartrace` asks PVGIS for one year of one place, 1 kW of panels with 14% of losses, at the tilt PVGIS finds best, facing the equator:

```sh
go run ./hack/demo/solartrace list    -source pvgis -lat 41.31 -lon 69.24 -clock +05:00 -place "Tashkent, Uzbekistan" -month 06
go run ./hack/demo/solartrace windows -source pvgis -lat 41.31 -lon 69.24 -clock +05:00 -place "Tashkent, Uzbekistan" -month 06 -days 3
go run ./hack/demo/solartrace convert -source pvgis -lat 41.31 -lon 69.24 -clock +05:00 -place "Tashkent, Uzbekistan" -date 2023-06-15 -days 3 -name "Three typical June days"
```

`-year` is the year asked for, 2023 unless given. `-file` reads a saved answer in place of asking, gzipped or not; the call is

```
https://re.jrc.ec.europa.eu/api/v5_3/seriescalc?lat=41.31&lon=69.24&startyear=2023&endyear=2023&pvcalculation=1&peakpower=1&loss=14&optimalinclination=1&aspect=0&outputformat=json
```

What the answer holds, and how a trace is made from it:

- `outputs.hourly` has one entry an hour, 8,760 for 2023, each with a `time` written `20230101:0030`, in UTC, and `P`, the system's output in watts. The answer calls the values hourly averages. For these places PVGIS uses its radiation database `PVGIS-ERA5`, whose times are at the half hour; an entry is taken as the hour its time falls in, so `0030` is the hour from 00:00 to 01:00.
- The hours are moved to the place's clock, `-clock`, which must be whole hours from UTC: `+05:00` for Tashkent, and `+06:00` for Almaty and Astana, the clock Kazakhstan kept in 2023. A year of answers gives every day of the year but the first, which the move leaves short.
- A trace has one row an hour, `# step_seconds: 3600`: the hours as PVGIS gives them, with nothing worked out between them. Each is divided by the 99.9th percentile of the year's hours: 851 W for Tashkent, 912 W for Almaty and 926 W for Astana, for the 1 kW of panels.
- `# panel_tilt_degrees` is the tilt PVGIS chose, `inputs.mounting_system.fixed.slope.value`: 38 degrees for Tashkent, 41 for Almaty and 42 for Astana. `# latitude` is the answer's own.
- `# source` reads "PVGIS 5.3 hourly data, PVGIS-ERA5", the radiation database being the one the answer names, followed by the credit PVGIS prints under its own output, "PVGIS © European Union, 2001-2026". `# source_url` is PVGIS's page for hourly data.
- The file is named `pvgis-<place>-<date>-<N>-days-weather.csv`, the place being the name up to its first comma, in small letters.

PVGIS does not put snow on the panels, and its hours for these places come from a reanalysis of the weather on a grid of 0.25 degrees, not from a measurement at the place. The runs are picked by the same rule as the recorded ones, from the runs of 2023 whose days are all in the month: one year, so "typical" and "dullest" are of that June or December only.

| File | Pick | Full hours of its days |
|---|---|---|
| `pvgis-tashkent-2023-06-15-3-days-weather.csv` | Tashkent, June, 3 days, typical | 5.94, 6.12, 6.13, 5.05 |
| `pvgis-tashkent-2023-06-18-7-days-weather.csv` | Tashkent, June, 7 days, dullest | 5.05, 5.49, 5.22, 6.12, 6.12, 6.33, 6.24, 3.33 |
| `pvgis-tashkent-2023-12-11-3-days-weather.csv` | Tashkent, December, 3 days, typical | 0.57, 2.88, 5.79, 2.49 |
| `pvgis-tashkent-2023-12-08-7-days-weather.csv` | Tashkent, December, 7 days, dullest | 0.68, 1.64, 4.58, 0.57, 2.88, 5.79, 2.49, 1.53 |
| `pvgis-almaty-2023-06-02-3-days-weather.csv` | Almaty, June, 3 days, typical | 5.53, 3.80, 5.50, 5.07 |
| `pvgis-almaty-2023-06-07-7-days-weather.csv` | Almaty, June, 7 days, dullest | 4.32, 5.84, 5.87, 5.03, 4.29, 5.13, 3.01, 3.95 |
| `pvgis-almaty-2023-12-04-3-days-weather.csv` | Almaty, December, 3 days, typical | 2.16, 5.04, 4.61, 3.97 |
| `pvgis-almaty-2023-12-09-7-days-weather.csv` | Almaty, December, 7 days, dullest | 1.38, 3.72, 1.74, 2.08, 5.55, 5.79, 3.57, 1.30 |
| `pvgis-astana-2023-12-18-7-days-weather.csv` | Astana, December, 7 days, dullest | 0.49, 0.51, 0.71, 0.21, 0.48, 3.33, 2.41, 2.21 |

### The best fixed limit

```sh
wattplane-sim -config demo-day.yaml -best-hold -gpus 8 -base-w 500 -min-w 100 -max-w 350 -margin-pct 10
```

Prints one number, in watts, and exits: the highest limit that every GPU can be held at for the whole day without the site going dark. It reads the replay block of the config file and the trace, and uses no clock and no network, so the same file gives the same answer.

For each limit from `-max-w` down to `-min-w`, 1 W apart, it plays the replay's model through 24 site hours from `start`, in the replay's own step of site time (250 ms × `speed`), with the load held at `-base-w` plus `-gpus` times the limit. `-base-w` is what all the servers draw without their GPUs. The trace starts again at midnight for this, whatever `loop` says. With `-days N` it plays N times 24 site hours from `start`, with the day scales of the config file, and the limit has to hold through all of them. Without it, it plays one day.

It plays the same model as a replay, so it takes the [losses](#losses) of the config file with no flag of its own.

The first limit at which the site is never dark and the charge never falls below its floor is printed. If no limit does, it fails. The floor is the reserve plus `-margin-pct` points of charge, which is the floor the controller's plan keeps with [the reserve margin](settings.md#the-reserve-margin): a fixed limit that may drain the battery further than the plan may would make an unfair comparison. With no `-margin-pct`, or one under 1, the floor is one point above the reserve.

`POST /hold` with no `limit_w` finds the same limit with the same code.

`make demo` holds every GPU at this limit in its `fixed-safe` run, and passes the controller's `reserve_margin_pct` as `-margin-pct`. On the kind cluster, with the losses and a margin of 10, it is 148 W for the recorded day, and 114 W for the three days of `demo-days.yaml`.

## wattplane-query

Scans a device and prints every implemented point. It only reads.

| Flag | Default | Meaning |
|---|---|---|
| `-addr` | `localhost:5020` | device address |
| `-unit` | `1` | unit ID |
| `-timeout` | `3s` | per-request timeout |
| `-model` | all | comma-separated model IDs |
| `-point` | all | comma-separated point names, case-insensitive |
| `-all` | off | also show points that are not implemented |
| `-site` | off | show off-grid site summary instead of raw points |
| `-json` | off | JSON output |
| `-watch` | off | read again at this interval |

It works against any SunSpec int+SF device, not only the mock. Models with no embedded definition are listed but not decoded.

Examples:

```bash
bin/wattplane-query -addr localhost:5020
```

```bash
bin/wattplane-query -model 124,160 -point ChaState,MinRsvPct,ChaSt,DCW
```

```bash
bin/wattplane-query -point ChaState,DCW -json -watch 2s
```

```bash
bin/wattplane-query -site -watch 2s
```

With `-site` and several addresses, it prints the supply summed across the inverters:

```bash
bin/wattplane-query -addr localhost:5020,localhost:5021 -site
```

## How decoding works (`internal/driver/sunspec`)

1. **Scan.** Look for `0x5375 0x6E53` ("SunS") at 40000, then 0, then 50000. Walk the blocks: each starts with its ID and length L, and the next starts at `addr + 2 + L`. Stop at ID `0xFFFF`.
2. **Read.** Read each model whole, in reads of at most 125 registers.
3. **Decode.** Point offsets come from the official SunSpec JSON definitions embedded with `go:embed` (models 1, 103, 120, 124, 160, 203 and 802). No addresses are hard-coded.
   - Every SunSpec type is decoded, 32-bit values high word first.
   - Each type's "not implemented" value makes the point missing (`Implemented == false`).
   - Scale factors are applied as `raw x 10^sf`. A scale factor may come after its point, or from an enclosing group: model 160's modules use the top-level `DCW_SF`. If the scale factor itself is not implemented, the value is NaN.
   - Repeating groups are sized from their count point, a fixed count, or, for count 0, from the space left in the model. Model 160 has 4 modules of 20 registers.
   - If a device sends a shorter model than the definition, the points that don't fit are left out.

## Tests

`go test ./...`:

- **`internal/mock`** starts the mock in-process on a real TCP port and scans every scenario over Modbus. It checks:
  - the layout
  - every listed point: address, type, raw value and scaled value, 608 scenario points plus the static points
  - that nothing outside the file's lists decodes as implemented

  It also checks the exception for out-of-range reads and the HTTP switch.
- **`internal/driver/sunspec`** tests the scanner, read splitting and decoding against in-memory registers, and verifies `SiteReader` against all 8 mock scenarios over Modbus TCP.
