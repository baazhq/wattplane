# A power budget from outside

The numbers of the kind cluster on this page are those of the `l40s` fleet: `make kind-up FLEET=l40s`.

WattPlane works its budget out from the site's own supply: the sun, the battery and the inverter's rating. A system outside WattPlane can hand it one more number: "compute may use 2,000 W until 14:30". WattPlane then plans with the lower of the two, and reports back what it did.

The other system can be anything that knows a limit WattPlane cannot see: a site energy manager, a building's load controller, a person at a terminal. WattPlane does not ask why.

## The five rules

1. **The lowest number wins.** The budget from outside is a cap on top of the site's own budget. It never raises anything: when the site's own supply gives less, the site's own number stands.
2. **The budget is for all of compute.** It covers the servers' base power and their GPUs together, the same total the site's own budget covers.
3. **A budget always ends.** It is set for a length of time or until a moment, 24 hours at most. A system that wants it longer sends it again. A system that stops sending is not obeyed forever.
4. **WattPlane only changes GPU limits.** It switches nothing off. A budget below what the fleet draws at its lowest limits puts every GPU at its lowest limit, and the status says the budget cannot be met.
5. **Every change can be traced.** Each budget is stored, each reading taken under one carries its id and watts, and each decision it caused carries the reason `outside_budget`.

## Setting a budget

The inventory manager's `BudgetService` (gRPC, [`budget_service.proto`](../proto/wattplane/inventory/v1/budget_service.proto)) has three calls:

| Call | What it does |
|---|---|
| `SetBudget(budget_mw, valid_for or valid_until, source)` | Stores a budget and puts it in force. `source` is free text, at most 64 characters on one line, that says who sent it |
| `ClearBudget()` | Ends the budget in force now |
| `GetBudgetStatus()` | Says what is in force and whether compute is under it, see [The status](#the-status) |

`SetBudget` refuses a budget below zero, one with no end or with both ends, an end that is not in the future, and an end more than 24 hours away. Zero is taken: it is a budget below the lowest, see rule 4.

The last budget received is the one in force. A new one takes the place of the one before, which does not come back when the new one ends.

From a terminal:

```sh
wattplane-ctl budget set 2000W --for 10m --source demo
wattplane-ctl budget set 2.5kW --until 2026-05-01T14:30:00Z
wattplane-ctl budget status
wattplane-ctl budget status --json
wattplane-ctl budget clear
```

### The budget token

Every `BudgetService` call must carry the budget token, as `authorization: Bearer <token>`. It is `$WATTPLANE_BUDGET_TOKEN` of the inventory manager, from a Secret ([configuration.md](configuration.md#inventory-manager)). It is never the agents' token: the inventory manager does not start if the two are the same, and a call that carries the agents' token is refused. An inventory manager with no budget token takes no budget at all.

`wattplane-ctl budget` reads the token from its own `$WATTPLANE_BUDGET_TOKEN`. On the kind cluster the inventory manager's pod has it:

```sh
kubectl -n wattplane exec deploy/wattplane-inventory-manager -- wattplane-ctl budget set 2000W --for 2m --source demo
```

The connection is not encrypted yet, the token included, like every other call. TLS comes before any real site.

## What the controller does with it

The budget in force reaches the site controller with every cluster snapshot, so it acts on the tick after the budget is received, 2 seconds by default.

On every tick the controller works out the site's own budget as before, by whichever rule applies ([settings.md](settings.md)), and then takes the lower of that and the budget from outside. The power is shared as always, firm GPUs first ([Firm and flexible](settings.md#firm-and-flexible)), and idle GPUs still give up their power ([Idle GPUs](settings.md#idle-gpus)).

| When | The reading's `budget_rule` | The decisions' reason |
|---|---|---|
| The budget from outside is the lower number | `outside` | `outside_budget` |
| The site's own budget is lower or the same | the site's own rule | the site's own reason |
| A limit is held (`controller.hold_limit`) and its total fits under the budget | `held` | `held` |
| A limit is held and its total is over the budget | `outside` | `outside_budget` |
| The supply cannot be seen | as before | `supply_stale` |

Decisions made because a GPU is idle keep their own reasons, `idle_release` and `idle_wake`, under any rule. A supply that cannot be seen still sends every GPU to its safe limit.

**A held limit gives way.** A held limit is one limit on every GPU whatever the site's supply is, for comparison runs. Its total is the base power of every live node plus the held limit of every GPU, each fitted into the GPU's range. While that total is at or under the budget less `controller.margin`, the limit is held. While it is over, the hold is set aside and the normal plan runs under the budget, on the lower of the budget and the site's own figure. When the budget ends, or the held total fits again, the hold comes back. What wins, highest first: a supply that cannot be seen; a required budget that is missing; a budget from outside; a held limit; the site's own rules ([settings.md](settings.md#holding-one-limit)).

Every reading taken while a budget is in force has its id and watts in `outside_budget_id` and `outside_budget_mw`, whichever number won ([database.md](database.md#supply_readings)).

The controller logs each change of state once: a budget received, met, below the lowest, ended, and missing. Its `/status` has the budget in force under `outside_budget`.

### A budget that is required

With `controller.outside_budget_required` set to `on`, the site runs only under a budget from outside. While none is in force, every GPU goes to its safe limit, with the reason `outside_budget_missing`, and the reading's rule is `outside_missing`. A budget that arrives raises them again on the next tick. The setting is `off` by default: with no budget, limits follow the site's own supply.

## The status

`GetBudgetStatus`, and `wattplane-ctl budget status`, answer:

| Field | What it is |
|---|---|
| `budget` | The budget in force: its id, watts, source, when it was received and when it ends. Unset with none |
| `draw_mw` | What compute draws now: the nodes' base power plus what the GPUs draw |
| `limit_mw` | What compute is limited to now: base power plus the limits the GPUs enforce |
| `lowest_mw` | The lowest compute can go: base power plus every GPU's lowest limit, over the live nodes |
| `met` | Whether `limit_mw` is at or under the budget |
| `time_to_meet` | How long after its receipt the budget was first met. Unset until it is |
| `below_lowest` | The budget is below `lowest_mw`: it cannot be met with limits alone |

"Met" is judged on the limits the GPUs enforce, not on what they draw at the moment: a GPU may draw less than its limit and then more a second later, and a limit is what holds. The inventory manager stamps the first time a budget is met when an agent's report shows it, so `time_to_meet` is real time on one clock.

```
budget                 2,000 W  budget 12 (demo), until 2026-05-01T09:02:00Z (1m48s left)
compute draws          1,996 W  base power plus what the GPUs draw
compute is limited to  2,000 W  base power plus the limits the GPUs enforce
lowest it can go       1,300 W  base power plus every GPU's lowest limit
met                    yes      first met 3.9s after it was received
```

## In the report and the console

- A report of a run that had a budget from outside has a row for each: when it was received and ended, how long it took to meet, the readings over it and what firm and flexible work kept ([report.md](report.md#budgets-from-outside)).
- The console's Replay page can apply a budget between two times of the replayed day, as "External cap", and the Running and Results pages show it ([console.md](console.md#an-external-cap)).

## Try it

```sh
make demo-budget    # about 15 minutes; brings the cluster up first if it is not
```

It replays the recorded day with every GPU busy, sets a budget of 2,000 W from 11:00 to 14:00 on the site's clock, and checks what this page says ([demo.md](demo.md#a-budget-from-outside)).

## Not built

- A site with no inverter, where the budget from outside is the only number. Today the site's own supply must be readable: without it every GPU goes to its safe limit.
- A schedule of budgets, or budget traces to replay. One budget is in force at a time, and the sender renews it.
- An HTTP or JSON front. The call is gRPC.
- The formats of grid signals, prices, and deadlines for work.
- Switching GPUs or servers off to get below the lowest draw.
- Tokens made in the console. The budget token is one value from a Secret.
- Real GPUs. Everything here runs on the local cluster with fake GPUs and the simulator.
