# Quick start

This page takes you from a clone of the repository to a first replay in the console, on a laptop. It is for anyone who wants to see WattPlane work before installing it on real GPUs. Everything here is simulated: the site's power and the GPUs.

## What you need

- Docker, [kind](https://kind.sigs.k8s.io), kubectl and helm. Go is not needed: the image is built inside Docker.
- Docker with 4 GB of memory and 2 CPUs. The memory is measured: the cluster's containers hold 2.5 GB at the most, while it starts, and 1 GB is added for Docker's own programs. The 2 CPUs are chosen, since Kubernetes asks for 2. `make kind-up` reads what Docker has before it creates anything, and stops with less.

## Bring it up

```sh
git clone https://github.com/baazhq/wattplane
cd wattplane
make kind-up      # about 6 minutes
make console
```

`make kind-up` creates a local cluster with 32 simulated H100 GPUs on four servers, installs WattPlane on it, and starts sample workloads: some firm work, some flexible work. It ends with:

```
kind-up: OK: the cluster is up with the h100 fleet, the site, the node agents and the sample workloads.
```

`make console` prints the console's address, `http://localhost:8090`, and the sign-in: `admin@example.com` with the password `wattplane-dev`. That password is the local cluster's only. Leave the command running and open the address.

## A first replay: an EV charging site

Two sample sites are there. Their sizes are chosen.

1. On Sites, open **Apartment garage**: a grid connection of 40 kW shared with chargers that peak at 24 kW.
2. On Replay, choose **The busiest day** under "Apartment garage". The chart shows the charger load of that day, recorded at a garage's meter.
3. Leave "One day replays in" at 10 min and press **Start replay**.

The Running page shows the day go by: the charger load rises in the evening, and the GPUs' limits fall to keep the total under the grid connection. Firm work keeps its power longest.

When the replay ends, **Results** opens. Its headline says whether the limit held. The four figures say how much energy the GPUs got as a share of full power, how much of the spare capacity was used, and how many overshoots there were. [console.md](console.md#results) explains each number.

## The same day with a fixed cap

A fixed cap is the other way to stay under a limit: every GPU at one low limit, all day.

1. Go back to Replay and choose the same day.
2. Open **Options**, switch on **Fixed cap**, and type the cap the page says fits: 250 W.
3. Press **Start replay** and wait for Results.
4. Press **Compare**. The two replays stand side by side, and the note under "GPU energy" says which got more, and by how much.

## A Solar + battery site

Open **Rooftop** from the site box at the top of the side menu: 120 kW of solar, a 50 kW inverter and a 320 kWh battery, with no grid. Choose a day under "Australia" and start a replay. It starts at 14:00 with a full battery and runs to 14:00 the next day.

Results says whether the site had power all night, how low the battery went, and how the GPU energy compares with the best fixed cap ([solar-battery.md](solar-battery.md)).

## Other fleets, and no sample sites

```sh
make kind-up FLEET=l40s   # 8 L40S GPUs on two servers. Docker needs 3 GB and 2 CPUs
make kind-up SERVERS=2    # the same GPU model on that many servers, from 1 to 8
make kind-up SEED=0       # no sample sites: the first site is yours to make
```

A cluster that is up keeps its fleet. Run `make kind-down` before choosing another.

## Take it down

```sh
make kind-down
```

It removes the cluster and everything on it.

## Where to go next

- [concepts.md](concepts.md): the words used on every page.
- [console.md](console.md): each page of the console.
- [install.md](install.md): WattPlane on your own cluster and GPUs.
