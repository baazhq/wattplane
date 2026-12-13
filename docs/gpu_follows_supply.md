# Use Case 1.1: GPU Power Follows the Supply — Implementation Plan

## Goal
Make each GPU's power limit track the off-grid site's available supply (solar output plus battery discharge while charge is above reserve), so GPUs run on whatever the site can give instead of overdrawing or shutting off.

---

## Scope & Architecture
This plan covers the **Site Controller's Supply Reader and Decision Loop**, treating the **Inventory** and **Node Agent** as external components behind clean Go interfaces. The inventory behind the interface is the inventory manager, called over gRPC (`inventory.Client`):

```text
[Inverter 1..n] ──▶ [Supply Reader] ──▶ [Decision Loop] ──▶ []Decision (per-GPU limits + reason)
                                              ▲
                                              │ ClusterSnapshot (all nodes & GPUs)
                                        [Inventory] (Mock YAML/memory now; Postgres/gRPC later)
```

- **Units**: Milliwatts (`mW`) and millijoules (`mJ`) everywhere internally (matching NVML); convert to watts only for human-readable display.

---

## Plan

### 1. Multi-Inverter Supply Reader (`internal/site/`, `internal/driver/sunspec/`)
- Support reading from **`1..n` inverters** (`[]site.Reader`) and aggregating them into a single site-level supply snapshot (`AvailableNowMW`, `PVMW`, `BatteryMW`, `LoadMW`, `RatedACMW`, `MaxDischargeMW`, `SoCPct`, `ReservePct`).
- Handle inverter connection drops with automatic reconnect and track reading freshness (`Stale` if no fresh reading arrives within `StaleAfter`, e.g., `15s`).

### 2. Cluster-Level Inventory Contract & Mock (`internal/inventory/`)
Provide **full cluster-level visibility** to the Decision loop before any budget math runs:
- **`ClusterSnapshot`**: Contains every `Node` and every individual `GPU` across the cluster.
- **`Node`**: `Name`, `Status` (`live` | `stale`), `LastSeen`, `BasePowerMW` (non-GPU draw), `GPUs []GPU`.
- **`GPU`** (aligned with the Inventory & Discovery design):
  - Identity: `UUID`, `Model`, `PCIBusID`
  - Power bounds (static): `MinLimitMW`, `MaxLimitMW`, `DefaultLimitMW`, `SafeLimitMW`
  - Power state (live): `EnforcedLimitMW`, `LimitOwner`, `PowerDrawMW`
  - Ready for later use cases: `SlowdownTempC`, `GPUTempC`, `MemTempC`, `UtilizationPct`, `EnergyMJ`, `Class`, `PodUID`, `Namespace`
- **Inventory client** (`inventory.Client`): the three calls of a tick to the inventory manager: record the supply reading, read the cluster snapshot, record the decisions. A decided limit becomes the GPU's wanted limit; the node agent sets it and reports what the GPU enforces. The loop compares a new target with the limit it last decided, not with the enforced one, so a limit an agent has not set yet is not decided again.

### 3. Decision Loop & Per-GPU Budget Calculation (`internal/decision/`, `internal/controller/`)
On each tick, the Decision loop reads `(Supply, ClusterSnapshot)` and outputs **`[]Decision`** (one decision per GPU whose limit should change, with `OldLimitMW`, `NewLimitMW`, `Reason`, and the supply inputs):
1. **Available site power**: Sum usable supply across all inverters minus any configured safety margin (`MarginMW`). If supply readings are stale, output `SafeLimitMW` (or `MinLimitMW`) for all GPUs.
2. **Account for overhead and stale nodes**:
   - Subtract every live node's `BasePowerMW`.
   - For any `stale` node, leave it out of budget math and subtract its GPUs' last `EnforcedLimitMW` (plus `BasePowerMW`) as still-drawn power.
3. **Proportional per-GPU distribution**:
   - Compute `gpuPoolMW = max(0, availMW - totalBaseMW - staleDrawnMW)`.
   - If `gpuPoolMW <= sum(MinLimitMW)`, floor every live GPU at `MinLimitMW`.
   - If `gpuPoolMW >= sum(MaxLimitMW)`, cap every live GPU at `MaxLimitMW`.
   - Otherwise, give every live GPU its `MinLimitMW` first, compute leftover `headroom = gpuPoolMW - sum(MinLimitMW)`, and hand it out by workload class: first to the **firm** GPUs up to their `MaxLimitMW`, then what is still left to the **flexible** GPUs. Within a class the split is proportional to each GPU's flexible range ($\text{flex}_i = \text{MaxLimitMW}_i - \text{MinLimitMW}_i$, $\text{flexTotal} = \sum \text{flex}_i$ over the class):
     $$\text{target}_i = \text{MinLimitMW}_i + \text{headroom} \times \frac{\text{flex}_i}{\text{flexTotal}}$$
   - Every target is rounded **down** to a whole watt, so the limits together never pass the pool.
   - **Concrete example**: With a `3000 W` (`3,000,000 mW`) GPU pool across `gpu-a` (`[600 W, 2400 W]`, `flex = 1800 W`, 75%) and `gpu-b` (`[600 W, 1200 W]`, `flex = 600 W`, 25%) of one class, leftover `headroom = 1800 W` splits 75%/25%: `gpu-a` gets `1950 W` and `gpu-b` gets `1050 W`. Both reach 75% of their range and hit max at the same time without wasting watts. [settings.md](settings.md#firm-and-flexible) has an example with both classes.
4. **Hysteresis & clamping**:
   - Clamp every target to `[MinLimitMW, MaxLimitMW]`.
   - Apply **decreases immediately** to prevent overdraw; gate **increases** by `MinRaiseMW` and `RaiseCooldown`. A raise that brings a GPU to its `MaxLimitMW` is not held back for being small.
   - Firm GPUs are raised first: while a firm GPU is still below its `MaxLimitMW` after the tick, no flexible GPU is raised.
   - Output `[]Decision` to the inventory/enforcer sink and log each change.

### 4. Controller CLI & Verification (`cmd/wattplane-controller/`)
- **Unit tests**: Multi-inverter aggregation, stale-inverter and stale-node fallback, proportional per-GPU allocation across heterogeneous clusters, and hysteresis.
- **Closed-loop tests & manual run**: Wire `wattplane-sim` (1 or more instances) → `Supply Reader` → `Decision Loop` → inventory manager, switch scenarios over HTTP (`midday_surplus` → `cloud_dip` → `at_reserve`), and inspect live per-GPU `Decision` outputs via `/status` and logs.

### 5. Manual Testing (Mock Inverters & Mock Cluster)

Build all binaries:

```bash
make build
```

1. **Terminal 1 & 2 — Start one or two mock inverters** (separate ports are only needed when running both on `localhost`; on a real site each inverter has its own IP on port `502`):

```bash
bin/wattplane-sim -scenario midday_surplus -addr :5020 -http :8020
```

```bash
bin/wattplane-sim -scenario night_discharge -addr :5021 -http :8021
```

2. **Query the aggregated readings** (Optional):
```
# Single inverter
bin/wattplane-query -addr localhost:5020 -site

# Two inverters aggregated
bin/wattplane-query -addr localhost:5020,localhost:5021 -site
bin/wattplane-query -addr localhost:5020,localhost:5021 -site -json -watch 2s
```

3. **Terminal 3 — Start the Site Controller** (reading both inverters; it needs an inventory manager with nodes in it, see [the demo](demo.md) for the whole system on a local cluster):

```bash
bin/wattplane-controller -addrs localhost:5020,localhost:5021 -inventory localhost:9090
```

4. **Terminal 4 — Inspect live status and switch inverter scenarios**:

```bash
curl -s localhost:8080/status
```

```bash
curl -X POST localhost:8020/scenario/at_reserve
curl -X POST localhost:8021/scenario/at_reserve
```

```bash
curl -s localhost:8080/status
```

---

## Decision Inputs Across Phases (Phase 1 vs. Later)

Mapping of the Inventory & Discovery fields to the Decision loop across all WattPlane use cases:

### Phase 1 — Fields That Feed the Decision Loop

| Use Case | Decision Impact | Inventory / Live Fields Needed | Status |
|---|---|---|---|
| **1.1 Supply following** | Total GPU budget split per GPU | **Supply**: `AvailableNowMW`, `Stale`<br>**Node**: `Status` (`live`/`stale`), `BasePowerMW`<br>**GPU**: `UUID`, `MinLimitMW`, `MaxLimitMW`, `EnforcedLimitMW`, `LimitOwner`, `PowerDrawMW` | Done (`internal/decision`, `internal/inventory`) |
| **1.2 Spare solar** | Step limits up slowly when battery is full/curtailed to probe spare PV | Same as 1.1 + inverter curtailment state + supply response after each step | Next in Phase 1 |
| **1.3 Efficient cap** | Cap each GPU at its model/workload sweet spot (`EfficientLimitMW`) | **GPU**: `Model`, `Driver/CUDA`, `MIG enabled`<br>**Workload**: `wattplane.io/workload` (`training`/`inference`/`other`), `PodResources`<br>**Live**: `UtilizationPct`, `PowerDrawMW` | Next in Phase 1 |
| **1.4 Breaker ceiling** | Hard cap under site feed/breaker | **Site**: `FeedLimitMW`<br>**Live**: total `PowerDrawMW` + `BasePowerMW` | Next in Phase 1 |
| **2.1 Battery step-down (limits)** | Ramp limits down before cutoff; cut `low` priority before `high` | **Site**: `ReservePct`, `CutoffPct`<br>**Supply**: `SoCPct`, `BatteryMW`<br>**Workload**: `wattplane.io/priority` (`high`/`normal`/`low`) | Next in Phase 1 |
| **2.2 Safe floor** | Drop to `SafeLimitMW` when readings stop | **Live ages**: supply age (`15s`), node heartbeat age (`5s`)<br>**GPU**: `SafeLimitMW` | Done (supply stale + node stale) |
| **2.3 Thermal cap** | Lower a hot GPU's limit early before hardware throttling | **Thermal**: `SlowdownTempC`<br>**Live**: `GPUTempC`, `MemTempC`, `ClockEventReasons` | Next in Phase 1 |
| **3.1 (GPU) & 3.2 (Audit)** | Track GPU energy & log every decision + inputs | **Live**: `EnergyMJ` (handling driver-reload resets)<br>**Decision**: `OldLimitMW`, `NewLimitMW`, `Reason`, inputs | `Decision` struct done; `EnergyMJ` field present |

### Later Stage (Fleet / Kubernetes / Health Module)

- **1.5 Power moves to busy GPUs (Fleet)**: Uses `Pod-to-GPU / MIG map`, `UtilizationPct`, and `PowerDrawMW` to shift idle GPUs' headroom to busy GPUs.
- **2.1 Checkpoint/Drain & 2.4 Move Replicas (Kubernetes)**: Uses `WorkloadType`, `OwnerKind` (`Job`, `Deployment`), `Namespace`, and replica count to trigger node drain or move inference replicas.
- **3.1 Energy per job/tenant/token (Kubernetes)**: Uses `PodUID`, `Namespace`, tenant label, MIG slice layout, and `EnergyMJ` at pod start/end (`assignments`).
- **4.1–4.5 Health Module**: Uses `XID errors`, `ECC / row-remap` counts, `PCIe link` state/max gen & width, and unexpected `ClockEventReasons` to flag or drain failing GPUs (not used in power math).

### Context-Only Fields (Never Used in Decision Math)

- **Node**: `Name`, `Labels`, `Kernel`, `ContainerRuntime`, `CPU model/cores`, `Total memory` — mapping and debugging only.
- **GPU**: `PCIBusID`, `MemorySize` — identification only.
- **Non-GPU draw (`BasePowerMW`)**: Read by each node agent from its server's BMC over Redfish, less what the node's GPUs draw; a fixed per-node value where no BMC is read. See [Node agent: base power](node-agent.md#base-power).
