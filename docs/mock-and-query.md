# Mock inverter and query client

## wattplane-sim

Serves one scenario of `testdata/wattplane-sunspec-mock.yaml` over Modbus TCP. With a `replay:` block in its config file it replays a day in place of the scenarios: see [Replaying a day](#replaying-a-day).

| Flag | Default | Meaning |
|---|---|---|
| `-data` | `testdata/wattplane-sunspec-mock.yaml` | data file |
| `-scenario` | `night_discharge` | scenario served first |
| `-addr` | `:5020` | Modbus TCP listen address |
| `-unit` | `1` | unit ID it answers |
| `-cycle` | `0` (off) | step through the scenarios in order at this interval |
| `-http` | `:8020` | HTTP control address; empty turns it off |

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

### Replaying a day

With a `replay:` block in its [config file](configuration.md#replaying-a-day), `wattplane-sim` plays one day of a solar trace forward. The scenarios are frozen moments with registers worked out ahead of time; a replay has a battery that fills and drains and a load that is what the fleet really draws, and builds its registers from the state of the moment on every read.

**The trace file.** Lines starting with `#` come first and carry `source`, `date`, `clock` (the offset from UTC, such as `+10:00`), `step_seconds` and `peak_mw`. Then a header line `t_seconds,pv_fraction` and one row per step, from midnight to the end of the day. `t_seconds` counts from midnight of `date` on the trace's clock. `pv_fraction` is the array's output as a fraction of its rating, from 0 to 1. `testdata/traces/sample-day.csv` is a made-up day at a 4-second step: a half sine wave from 06:10 to 18:20 that peaks at 0.95, with two dips to half the curve, from 13:10 to 13:25 and from 14:40 to 14:50.

**The model.** It steps every 250 ms of real time. Each step covers 250 ms × `speed` of site time.

1. Sun: the mean `pv_fraction` over the step, times `pv_peak_w`.
2. Load: the base power plus the GPU draw of every live node, read from the inventory manager's `ListNodes` once a second.
3. If the sun gives more than the load, the rest charges the battery, up to `max_charge_w` and up to full. Sun the battery cannot take is not produced: the PV reported is the load plus the charge, the way an inverter holds its panels back.
4. If the sun gives less than the load, the battery makes up the difference, up to `max_discharge_w` and down to the reserve.
5. If the load still cannot be met, the site goes **dark**: the output is zero, the load is not served, and the sun charges the battery. It stays dark until the charge is above the reserve plus `restart_margin_pct`. The cluster itself keeps running; dark is a state the simulator reports.

**The registers.** The same map as the scenarios: models 1, 103, 120, 124 and 160 from wire address 40000. A point not listed here is not implemented.

| Point | What it is |
|---|---|
| Model 160 `DCW`, inputs 1 and 2 | The PV reported, split in two |
| Model 160 `DCW`, input 3 and input 4 | Battery charging, and battery discharging |
| Model 160 `Tms`, every input | The site time, in seconds since 2000-01-01 00:00:00 UTC, from the trace's `date`, `clock` and the replay's position |
| Model 103 `W` | The AC output: the load, or zero when dark |
| Model 124 `ChaState` | The charge, in percent |
| Model 124 `ChaSt` | What the battery is doing: charging, discharging, full or holding; empty when dark |
| Model 120 `WRtg`, `WHRtg`, `MaxChaRte`, `MaxDisChaRte`; model 124 `MinRsvPct`; model 1 | Fixed, from `replay.site` |

Each scale factor is picked once, when the replay starts, to keep the most decimals with which the largest value still fits, and stays fixed for the run.

**HTTP.** A replay serves one route, and none of the scenario routes.

| Route | Does |
|---|---|
| `GET /state` | the site as it is now: `site_time`, `pv_available_w`, `pv_reported_w`, `charge_pct`, `battery_w` (positive when discharging), `load_w`, `dark`, `speed`, and the trace's `#` fields under `trace` |

On the kind cluster the replay's config is the file `replay.yaml` of the ConfigMap `wattplane-sim`; the deployment starts on the scenarios. `hack/demo/check-replay.sh` switches the simulator to the replay, checks the site time's pace, the charge, the controller's readings and the `site_time` it stores, and switches back.

The scenarios do not implement `Tms`, so with them the site controller stores no `site_time`.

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
