<p align="center">
  <a href="https://baaz.dev/wattplane">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/img/logo-dark.svg">
      <img src="docs/img/logo-light.svg" alt="WattPlane" width="250">
    </picture>
  </a>
</p>

<p align="center">
  <b>More work from every kWh.</b><br>
  WattPlane decides how much power your GPUs get, and which GPUs get it, wherever they run.
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-3366FF" alt="License: AGPL-3.0"></a>
  <a href="https://github.com/baazhq/wattplane/releases"><img src="https://img.shields.io/github/v/release/baazhq/wattplane?color=3366FF" alt="Latest release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/baazhq/wattplane?color=3366FF" alt="Go version"></a>
</p>

<p align="center">
  <a href="docs/quick-start.md"><b>Quick start</b></a>
  &nbsp;&nbsp;&nbsp;&nbsp;
  <a href="docs/install.md"><b>Install on your GPUs</b></a>
  &nbsp;&nbsp;&nbsp;&nbsp;
  <a href="docs/README.md"><b>Docs</b></a>
  &nbsp;&nbsp;&nbsp;&nbsp;
  <a href="https://baaz.dev/wattplane"><b>Website</b></a>
</p>

<p align="center">
  <img src="docs/img/results.png" alt="The WattPlane console: the result of a day of GPU compute at an EV charging site" width="880">
</p>

WattPlane is open-source power management for NVIDIA GPUs on Kubernetes. It is built for distributed compute at energy sites, where solar panels, a battery, EV chargers or a grid connection decide how much power the GPUs may use. It works the same way under the fixed limit of a data center rack, a room or a venue.

Outside a large data center, power is the first constraint, not the last. WattPlane takes the limit the place gives and turns it into a power limit for every GPU. It reads the power side of your site, and it writes one thing: GPU power limits.

## Where GPUs run

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/where-gpus-run-dark.svg">
    <img src="docs/img/where-gpus-run-light.svg" alt="Five kinds of place. The limit is fixed in a data center rack, a room or closet and a temporary venue. The limit moves through the day at an EV charging site and at a solar and battery site." width="880">
  </picture>
</p>

A cap set once by hand is too low for most of a day that moves, or too high for part of it. WattPlane follows the limit instead. [Concepts](docs/concepts.md) explains the five places in a page.

## Distributed compute at energy sites

GPUs can go where the power already is: a site with solar panels and a battery, an EV charging site, or any site with room left on its grid connection. That is distributed compute: many sites, each with its own power limit, in place of one large data center. At each of them the power moves through the day.

WattPlane runs at each site, beside that site's GPUs, and keeps them inside what the site can give at that moment.

## What it does

### It follows the site

The limit moves with the power the site has. WattPlane plans again every 2 seconds, lowers GPU limits at once and raises them more slowly.

<p align="center">
  <img src="docs/img/follows-the-site.png" alt="A day at an EV charging site while it is replayed: the GPUs take what the chargers leave of the grid connection" width="880">
</p>

### Firm work keeps full power

One label on a pod says which work must not slow down, such as AI inference that serves users. Flexible work, such as fine-tuning or batch jobs, gives way first. With one setting on, idle GPUs hand their power to GPUs that are working.

<p align="center">
  <img src="docs/img/firm-work-first.png" alt="The GPUs at a busy hour: the ones with firm work are at full power and the ones with flexible work are lowered. Beside them, the events of the day." width="880">
</p>

### It changes nothing until you say so

On real GPUs the agents start in Recommend only. They show the limit WattPlane wants for each GPU and set nothing. One page turns limits on, and when you stop you can put every GPU back to its default.

<p align="center">
  <img src="docs/img/set-limits.png" alt="The page that turns limits on: the servers and GPUs, their limit range, what happens if WattPlane stops, and how to undo" width="720">
</p>

## Also built in

<table>
  <tr>
    <td width="33%" valign="top"><b>Fails safe</b><br>If the site's readings go missing or limits stop arriving, every GPU drops to a safe limit by itself.</td>
    <td width="33%" valign="top"><b>Knows the fleet</b><br>Every GPU server reports its GPUs, their limit range, their work and their draw.</td>
    <td width="33%" valign="top"><b>Compares with a fixed cap</b><br>Replay the same day with one fixed cap on every GPU, and set the two replays side by side.</td>
  </tr>
  <tr>
    <td valign="top"><b>Energy by workload</b><br>Energy, GPU-hours and idle hours for each workload.</td>
    <td valign="top"><b>Replays your own site</b><br>Upload a CSV of your own readings and see how your GPUs would have run that day.</td>
    <td valign="top"><b>Shows its work</b><br>Every limit is stored with the reason for it.</td>
  </tr>
</table>

## How it works

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/how-it-works-dark.svg">
    <img src="docs/img/how-it-works-light.svg" alt="How WattPlane works: it reads the power side of your site, or takes a cap from your energy management system, and sets a power limit for every GPU through a node agent on each server. Firm work keeps full power and flexible work slows first." width="880">
  </picture>
</p>

A solar + battery site is read through [evcc](https://evcc.io), a separate open-source program that reads inverters and batteries of many makers. WattPlane asks evcc for the site's numbers and writes nothing to it.

WattPlane never commands a battery, an inverter, a charger or the grid connection. Your site's own equipment and software stay in charge of electrical safety. [Architecture](docs/architecture.md) has the parts and how they talk.

## Integrate with your EMS

If your site has an energy management system (EMS), it stays in charge of the site. It tells WattPlane how many watts compute may use and until when. WattPlane shares them among the GPUs, firm work first, and answers with what compute draws, the lowest it can go and whether the cap is met.

```python
# Give WattPlane the watts your EMS allows compute, for the next two minutes.
wattplane.SetBudget(
    pb.SetBudgetRequest(budget_mw=watts * 1000, valid_for=Duration(seconds=120), source="my-ems"),
    metadata=[("authorization", f"Bearer {token}")],
)
```

The API is three gRPC calls: set a cap, read the status, clear the cap. A cap always ends, so an EMS that stops sending is not obeyed forever. [`examples/ems`](examples/ems/README.md) is a working bridge to copy, and [External cap](docs/external-cap.md) has the rules.

## Get started

### In simulation, on a laptop

You need Docker, kind, kubectl and helm. No GPU and no inverter.

```sh
make kind-up     # a local cluster with 32 simulated GPUs
make console     # prints the address and the sign-in
```

Open the site "Apartment garage", pick a recorded day and press "Start replay". [Quick start](docs/quick-start.md) has the rest, and [the sample charging site, number by number](docs/charging-site-numbers.md) shows how every number on the page is worked out.

### On your GPUs

You need a Kubernetes cluster whose GPU servers are run by the NVIDIA GPU operator, with its DCGM exporter, and Helm.

```sh
helm install wattplane oci://registry-1.docker.io/baazhq/wattplane-server \
  --namespace wattplane --create-namespace \
  --set console.email=you@example.com \
  --set console.password='<a password>'
```

Make a site in the console, choose "Add your GPU servers" and run the command it shows. WattPlane then reads your GPUs and, once you turn it on, sets their limits.

A site is simulated or real, and you choose which when you make it. A simulated site replays a recorded day, so you can see how your GPUs would run before anything is wired. A real site follows the place's power as it is now: a rack, a room or a venue on the limit you type, and a solar + battery site through evcc. An EV charging site is replayed from recorded days only. Every page says which kind of site is open.

[Install](docs/install.md) has every step and the first-run check. [Run a real site](docs/live.md) and [Connect evcc](docs/evcc.md) come after it.

The agents and the server talk without TLS in this version. Keep them on one cluster network.

## Docs

| Page | What it covers |
| --- | --- |
| [Quick start](docs/quick-start.md) | From a clone to a first replay, on a laptop |
| [Concepts](docs/concepts.md) | The five places, the limit, firm and flexible work |
| [A site with a fixed limit](docs/rack-room-venue.md) | A rack, a room or a venue |
| [EV charging site](docs/ev-charging.md) | GPUs and chargers on one grid connection, replayed from recorded days, and [the sample site, number by number](docs/charging-site-numbers.md) |
| [Solar + battery site](docs/solar-battery.md) | GPUs on the sun by day and the battery by night |
| [Run a real site](docs/live.md) | A real rack, room, venue or solar + battery site, and what the Live page says |
| [Connect evcc](docs/evcc.md) | The separate program a real solar + battery site is read through |
| [External cap](docs/external-cap.md) | A cap from your EMS or other software: the rules and the three calls |
| [Console](docs/console.md) | Every page, and what its numbers mean |
| [Install](docs/install.md) | Real GPUs: the two charts and the first-run check |
| [Reports](docs/report.md) | Exporting a run, and reading its numbers |
| [Datasets](docs/datasets.md) | Where the recorded days come from |
| [Architecture](docs/architecture.md) | The parts, and how they talk |
| [Configuration](docs/configuration.md), [Settings](docs/settings.md), [Simulator](docs/simulator.md) | Reference |

## When you don't need this

If you can add battery or firm power cheaply and quickly, do that first. WattPlane is for sites where that is blocked or not enough.

## Built by BaaZ

WattPlane is built by [BaaZ](https://baaz.dev). We are GPU infrastructure engineers, and our work is distributed GPU compute at energy sites: bring-up, networking, scheduling and operations. If you want GPUs running at your site with WattPlane fitted to it, talk to us at [baaz.dev](https://baaz.dev).

To send a change, see [CONTRIBUTING.md](CONTRIBUTING.md). To report a security problem, see [SECURITY.md](SECURITY.md).

## License

WattPlane is licensed under the GNU Affero General Public License v3.0 (AGPL-3.0-only). See [LICENSE](LICENSE).

The API's definition in `proto/`, the Go client in `gen/` and the examples in `examples/` are licensed under the Apache License 2.0, so that software that talks to WattPlane can use them, open source or not. See [LICENSING.md](LICENSING.md).

Third-party components keep their own licenses; see [THIRD_PARTY.md](THIRD_PARTY.md).
