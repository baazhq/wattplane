# The sample charging site, number by number

The local cluster comes with a site called "Apartment garage": chargers and GPUs on one grid connection. This page shows where each of its numbers comes from and how the pages work out what they print. Every figure here can be checked by hand from the rows below.

`make kind-up FLEET=l40s` brings up a smaller fleet with sample sites of its own. This page is about the default.

## The site

| | | Where it comes from |
|---|---|---|
| Grid connection | 40 kW | Chosen. About what a three-phase supply of 100 A at 230 V carries (39.8 kW), or of 63 A at 400 V (43.6 kW) |
| Charger peak | 24 kW | Recorded: the most the garage's chargers drew together in 99.9% of its hours |
| GPUs | 32 | Simulated: 4 servers with 8 NVIDIA H100 each. Every GPU accepts a power limit from 200 to 700 W |
| Each server | 2 kW | Chosen: what a server draws for everything that is not a GPU. A round figure, not a measurement. NVIDIA rates its own 8-GPU H100 system at 10.2 kW at most, and eight GPUs at 700 W are 5.6 kW of that |

What the servers and their GPUs draw together:

```
servers              4 × 2,000 W   =  8.0 kW
GPUs at their lowest 32 × 200 W    =  6.4 kW
GPUs at full power   32 × 700 W    = 22.4 kW

lowest               8.0 + 6.4     = 14.4 kW
full power           8.0 + 22.4    = 30.4 kW
```

The chargers at their peak and the GPUs at full power would need 24 + 30.4 = 54.4 kW. The connection carries 40 kW.

## The recorded day

The charger load is not made up. It is the smart meter of one garage of a housing cooperative in Trondheim, Norway, read once an hour from January 2019 to January 2020: Åse Lekang Sørensen (2021), *Residential electric vehicle charging datasets from apartment buildings*, Mendeley Data, version 2, [doi:10.17632/jbks2rcwyj.2](https://data.mendeley.com/datasets/jbks2rcwyj/2), CC BY 4.0.

- The meter is the garage's, not one charger's: the source describes its readings as the charging of the whole garage added together. The dataset's charging reports list 22 users and 2,243 charging sessions for this garage.
- By the dataset's own count, which takes each car to charge at 3.6 kW, never more than 8 cars charged in the same hour.
- A reading is the energy of one hour in kWh, which is also the average power of that hour in kW.
- The highest hour of the whole recording is 28.95 kWh. The day files keep each reading as a share of 24 kW, the level the garage was at or under in 99.9% of its hours.

The site's charger peak is the same 24 kW, so a day of this garage is replayed at its real size. The Replay page says so under the chart: "The recorded site peaks at 24 kW, the same as this site. Shown at its real size." On a site with another charger peak the day is resized, and the line says by how much.

## What is left for the GPUs

On every tick, two seconds apart, the site controller reads what the chargers draw and works out what is left:

```
left for the GPUs = grid connection − chargers − servers
```

It is never more than the 22.4 kW the GPUs take at full power. The plan then hands it out: every GPU gets its lowest limit, firm GPUs are raised to their highest limit first, and flexible GPUs share the rest ([settings.md](settings.md#firm-and-flexible)).

The busiest day of the recording is Tuesday 8 October 2019. These are its 24 readings, and what each leaves. The last two columns are for the all-busy sample workloads, 16 firm GPUs and 16 flexible ones.

| Hour | Chargers, kW | Left for the GPUs, kW | A firm GPU, W | A flexible GPU, W |
|---|---|---|---|---|
| 00:00 | 10.25 | 21.75 | 700 | 659 |
| 01:00 | 10.45 | 21.55 | 700 | 646 |
| 02:00 | 12.40 | 19.60 | 700 | 524 |
| 03:00 | 10.75 | 21.25 | 700 | 628 |
| 04:00 | 10.65 | 21.35 | 700 | 634 |
| 05:00 | 10.70 | 21.30 | 700 | 631 |
| 06:00 | 9.00 | 22.40 | 700 | 700 |
| 07:00 | 6.95 | 22.40 | 700 | 700 |
| 08:00 | 7.35 | 22.40 | 700 | 700 |
| 09:00 | 7.30 | 22.40 | 700 | 700 |
| 10:00 | 7.15 | 22.40 | 700 | 700 |
| 11:00 | 7.10 | 22.40 | 700 | 700 |
| 12:00 | 9.00 | 22.40 | 700 | 700 |
| 13:00 | 6.75 | 22.40 | 700 | 700 |
| 14:00 | 4.30 | 22.40 | 700 | 700 |
| 15:00 | 6.80 | 22.40 | 700 | 700 |
| 16:00 | 10.75 | 21.25 | 700 | 628 |
| 17:00 | 17.00 | 15.00 | 700 | 237 |
| 18:00 | 13.75 | 18.25 | 700 | 440 |
| 19:00 | 12.95 | 19.05 | 700 | 490 |
| 20:00 | 10.90 | 21.10 | 700 | 618 |
| 21:00 | 6.90 | 22.40 | 700 | 700 |
| 22:00 | 6.85 | 22.40 | 700 | 700 |
| 23:00 | 7.35 | 22.40 | 700 | 700 |
| **The day** | **223.35 kWh** | **512.65 kWh** | | |

The worst hour is 17:00:

```
left for the GPUs    40 − 17.0 − 8.0          = 15.0 kW
every GPU at lowest  32 × 200 W               =  6.4 kW
firm GPUs to 700 W   16 × (700 − 200) W       =  8.0 kW
left for flexible    15.0 − 6.4 − 8.0         =  0.6 kW
each flexible GPU    200 W + 600 W ÷ 16       =  237 W
```

The GPUs are held below full power whenever the chargers draw more than 40 − 30.4 = 9.6 kW. On this day that is 11 of the 24 hours.

## One fixed cap, for comparison

Without something that follows the chargers, a site picks one limit for every GPU and keeps it. To be safe at any hour it has to fit at charger peak:

```
(40,000 − 24,000 − 8,000) W ÷ 32 = 250 W for each GPU
```

A day at that cap gives the GPUs 32 × 250 W × 24 h = 192 kWh. The other way to stay safe is fewer servers: 40 − 24 = 16 kW carries two of the four at full power, at 7.6 kW each.

## Following the chargers

| | GPU energy in a day | Of full power |
|---|---|---|
| Full power all day, if the connection carried it | 32 × 700 W × 24 h = 537.6 kWh | 100% |
| Fixed cap of 250 W | 192 kWh | 36% |
| Following the chargers, busiest day | 512.65 kWh | 95% |
| Following the chargers, typical weekday | 537.6 kWh | 100% |

On the busiest day of the recording the GPUs can still take 2.7 times what the fixed cap gives. On the typical weekday, Friday 7 June 2019, the chargers never pass 8.15 kW, so the GPUs are never held back.

Over the whole recording, 9,458 hours with a reading:

- the chargers are above 9.6 kW in 904 of those hours, about one hour in ten. In every other hour the GPUs run at full power.
- following the chargers, the GPUs can take 98.5% of the energy of full power. The fixed cap gives 36%.
- in 5 hours the chargers are above 25.6 kW, which leaves less than the 14.4 kW the servers and GPUs draw at their lowest. WattPlane changes GPU power limits and nothing else, so in such an hour the site is over its connection.

These three come from the dataset itself, which is not in the repository. With a copy of its file they are printed by:

```sh
go run ./hack/demo/loadtrace room -source apartment-garage \
  -file "Dataset 5_AMS data from garage Bl2.csv" \
  -limit-w 40000 -base-w 8000 -gpus 32 -min-w 200 -max-w 700
```

All of the above is what the connection leaves for the GPUs. It counts every GPU as busy all the time.

## What the pages print

**Replay**, before a replay starts, with the busiest day chosen:

| On the page | Value | How |
|---|---|---|
| Highest charger load | 17 kW | The highest of the 24 readings |
| Charger energy | 223.35 kWh, printed to one decimal | The 24 readings added up |
| Over the limit at full power | 11 h | The hours in which chargers + 30.4 kW is above 40 kW |
| Under "Fixed cap" | "These GPUs accept 200 to 700 W. 250 W fits under the grid connection at charger peak." | The sum of the section above |

**Results**, after a replay:

| On the page | How |
|---|---|
| GPU energy | What the GPUs drew, added up over the replay. "Of full power" divides it by 537.6 kWh for a day |
| Spare capacity used | What the servers and GPUs drew, divided by what the chargers left of the connection: 40 kW × 24 h − 223.35 kWh = 736.65 kWh on the busiest day |
| Overshoots | The times the chargers, the servers and the limits the GPUs enforce were together above 40 kW |

Three things to know when reading them:

- **GPU energy depends on the work.** With the all-busy sample workloads (`hack/demo/usage.sh busy`) it comes out close to the 512.65 kWh above. With the mixed sample workloads it is lower: in the simulation a GPU with no work draws 70 W, whatever its limit is.
- **A limit is lowered after the reading that shows the rise.** So when the chargers step up in an hour in which the GPUs are held back, the limits are above what is left for a few seconds, and the page counts an overshoot. The headline is "Limit held" when the longest of them is 10 seconds or less.
- **An overshoot is counted on the limits, not on the draw.** The chart shows what was drawn.
