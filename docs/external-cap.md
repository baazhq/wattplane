# External cap

This page is for people who connect other software to WattPlane: an energy management system (EMS), a building's load controller, or a person at a terminal. That software hands WattPlane a cap, "compute may use 20,000 W until 14:30", and WattPlane plans with the lower of the cap and what it works out itself.

The console calls it an external cap. The API and the settings call it a budget: `BudgetService`, `SetBudget`, `controller.outside_budget_required`.

## The five rules

1. **The lowest number wins.** The cap never raises anything: when the site's own power gives less, the site's own number stands.
2. **The cap is for all of compute.** It covers the servers' base power and their GPUs together.
3. **A cap always ends.** It is set for a length of time or until a moment, 24 hours at most. Software that wants it longer sends it again. Software that stops sending is not obeyed forever.
4. **WattPlane only changes GPU limits.** It switches nothing off. A cap below what the fleet draws at its lowest limits puts every GPU at its lowest limit, and the status says the cap cannot be met.
5. **Every change can be traced.** Each cap is stored, each reading taken under one carries its id and watts, and each decision it caused carries the reason `outside_budget`.

## The three calls

The inventory manager's `BudgetService` is gRPC, defined in [`budget_service.proto`](../proto/wattplane/inventory/v1/budget_service.proto).

| Call | What it does |
|---|---|
| `SetBudget(budget_mw, valid_for or valid_until, source)` | Stores a cap and puts it in force. `source` says who sent it: at most 64 characters on one line |
| `ClearBudget()` | Ends the cap in force now |
| `GetBudgetStatus()` | Says what is in force and whether compute is under it |

`SetBudget` refuses a cap below zero, one with no end or with both ends, an end that is not in the future, and an end more than 24 hours away. Zero is taken: it is a cap below the lowest, as in rule 4. The last cap received is the one in force. The one before does not come back when the new one ends.

From a terminal:

```sh
wattplane-ctl budget set 20kW --for 10m --source my-ems
wattplane-ctl budget set 20000W --until 2027-05-01T14:30:00Z
wattplane-ctl budget status          # or: --json
wattplane-ctl budget clear
```

### The token

Every call carries a token, as `authorization: Bearer <token>`, and the token names the site the cap is for:

| The cap is for | Its token |
|---|---|
| One real site | That site's cap token, shown under "External cap" on its Site page in the console. Each real site has its own, and a cap sent with it holds for that site alone |
| The simulated side | The inventory manager's `$WATTPLANE_BUDGET_TOKEN`, from a Secret ([configuration.md](configuration.md#inventory-manager)). With none set the simulated side takes no cap |

A cap token is never an agents' token, and neither is taken for the other: a GPU server cannot set a cap. A token that is no site's is refused. There is no one cap for several sites: an energy management system sends each site its own.

`wattplane-ctl budget` reads the token from its own `$WATTPLANE_BUDGET_TOKEN`, so it needs no `--site`. The site's Live page shows a cap in force as the figure "External cap", a line on the chart and the word top right, and its Site page shows who sent it and until when.

## Connect your EMS

[`examples/ems`](../examples/ems/README.md) is a working bridge from an energy management system to WattPlane, in one Python file. Every round it reads how many watts the EMS allows compute, hands WattPlane that number as a cap that ends two rounds later, and prints the status WattPlane answers with. To connect your own EMS, copy it and replace the one function that reads the number.

## What the site controller does with it

The cap reaches the site controller with its next read of the fleet, so it acts within one tick, 2 seconds as installed. On every tick it works out the site's own number as always ([settings.md](settings.md)) and takes the lower of that and the cap. The power is shared as always: firm GPUs first, and idle GPUs still give up theirs.

| When | The reading's `budget_rule` | The decisions' reason |
|---|---|---|
| The cap is the lower number | `outside` | `outside_budget` |
| The site's own number is lower or the same | The site's own rule | The site's own reason |
| A fixed cap is set and its total fits under the external cap | `held` | `held` |
| A fixed cap is set and its total is over the external cap | `outside` | `outside_budget` |
| The site's power cannot be read | As without a cap | `supply_stale` |

What wins, highest first: a site whose power cannot be read; a required cap that is missing; an external cap; a fixed cap; the site's own rules ([settings.md](settings.md#holding-one-limit)).

### A cap that is required

With `controller.outside_budget_required` set to `on`, the site runs only under an external cap. While none is in force every GPU goes to its safe limit, with the reason `outside_budget_missing`. A cap that arrives raises them again on the next tick. The setting is `off` as installed.

## The status

| Field | What it is |
|---|---|
| `budget` | The cap in force: its id, watts, source, when it was received and when it ends. Unset with none |
| `draw_mw` | What compute draws now: the servers' base power plus what the GPUs draw |
| `limit_mw` | What compute is limited to now: base power plus the limits the GPUs enforce |
| `lowest_mw` | The lowest compute can go: base power plus every GPU's lowest limit |
| `met` | Whether `limit_mw` is at or under the cap |
| `time_to_meet` | How long after its receipt the cap was first met. Unset until it is |
| `below_lowest` | The cap is below `lowest_mw`: limits alone cannot meet it |

"Met" is judged on the limits the GPUs enforce, not on what they draw at the moment: a limit is what holds.

```
budget                 20,000 W  budget 20 (from "my-ems"), until 2026-12-28T22:08:48Z (9m52s left)
compute draws          17,040 W  base power plus what the GPUs draw
compute is limited to  20,000 W  base power plus the limits the GPUs enforce
lowest it can go       14,400 W  base power plus every GPU's lowest limit
met                    yes       first met 3.3s after it was received
```

These are numbers of simulated GPUs, on the local cluster.

## In the console and the report

- The Replay page can apply an external cap between two times of the replayed day, and Running and Results show it ([console.md](console.md#replay)).
- On a real site an external cap works as on a simulated one: the lowest number wins ([live.md](live.md#the-site-types)).
- The exported report of a run has a row for each cap: when it was received and ended, how long it took to meet, the readings over it, and what firm and flexible work kept ([report.md](report.md#external-caps)).
