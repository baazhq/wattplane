# Mock inverter and query client

## wattplane-sim

Serves one scenario of `testdata/wattplane-sunspec-mock.yaml` over Modbus TCP.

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
