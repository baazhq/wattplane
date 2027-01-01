# Connect evcc

This page says how a real Solar + battery site is read through evcc. It is for a person who connects such a site.

[evcc](https://evcc.io) is a separate open-source program that reads inverters, batteries and chargers of many makers and answers with one state for the site. A real "Solar + battery" site ([live.md](live.md)) takes every moving number from it: the solar power, the battery's power and its charge.

**One evcc for each site.** An evcc reads one site's devices, so every real Solar + battery site has an evcc of its own. Its address is stored with the site as `site.evcc_url`: it is typed in "evcc address" on New site, and can be changed on the site's Site page. "Check" beside the field reads the address once and stores nothing.

WattPlane only reads evcc: one `GET /api/state` on every tick of the site, at the site's address. It writes nothing to evcc, and nothing of evcc is part of WattPlane ([third-party.md](../THIRD_PARTY.md#programs-wattplane-talks-to)). The inverter and the battery are added in evcc by a person, never in WattPlane.

WattPlane is checked against evcc 0.321.1. The chart runs that release, and it is raised only after `make demo-live` passes on a newer one, its stopped-inverter step included: the rule for a stopped inverter rests on how this release behaves.

## Point WattPlane at an evcc that runs

Type the address where the site's evcc answers, as the site controller reaches it, into "evcc address" on New site. Nothing else is needed.

The chart can give New site an address to offer, so that it need not be typed:

```sh
helm upgrade wattplane oci://registry-1.docker.io/baazhq/wattplane-server \
  --namespace wattplane --reuse-values \
  --set evcc.url=http://192.168.1.20:7070 \
  --set evcc.link=http://192.168.1.20:7070
```

`evcc.url` becomes the console's `evcc_url`, the address New site offers ([configuration.md](configuration.md#console)). A site keeps the address it was made with: a change of `evcc.url` changes no site. `evcc.link` is the address a person's browser opens for evcc's own pages: it becomes the console's `evcc_link` and the button "Open evcc". The two differ when the cluster reaches evcc by another address than a browser does. `GET /api/state` needs no sign-in in evcc.

## Or let the chart run evcc

```sh
helm upgrade wattplane oci://registry-1.docker.io/baazhq/wattplane-server \
  --namespace wattplane --reuse-values \
  --set evcc.enabled=true
```

The chart then runs evcc itself: a Deployment of the image `evcc/evcc:0.321.1`, as evcc publishes it, a volume claim of 1 GiB for `/root/.evcc`, where evcc keeps its database, and the Service `<release>-evcc` on port 7070. New site offers that Service's address. It serves one site: a second real Solar + battery site needs an evcc of its own. WattPlane builds and pushes no evcc image.

To open evcc's own pages, forward its port:

```sh
kubectl -n wattplane port-forward service/wattplane-evcc 7070:7070
```

and open `http://localhost:7070`. Set `evcc.link` to an address your browser reaches, so that "Open evcc" leads there.

`evcc.url` together with `evcc.enabled` fails the install: New site offers one address.

evcc in the cluster reaches an inverter over the network only. With a USB data cable, evcc's own docs say to install evcc on a Linux machine directly. That machine's address is then the site's "evcc address".

## Add the inverter and the battery

Add them in evcc, in its own pages or in its `evcc.yaml` file, as evcc's docs describe for your devices. On evcc's site the inverter is the solar meter and the battery the battery meter. WattPlane has no page for it and makes no call that adds a device.

The chart's own evcc starts with a file that holds the interval and nothing else, so the devices are added in evcc's pages and kept on its volume.

On New site, the box "Inverter and battery" says what WattPlane reads of evcc: "Not answering" when nothing answers at the address, "Not found yet" until evcc has both, then "Connected" with "Solar now", "Battery now" and, when evcc knows it, "Battery size". When evcc gives no size for the battery, New site asks for it. The site can be made whatever the box says: it reads nothing, and its GPUs stay at their safe limit once limits are set, until evcc answers.

Connect the inverter over the local network or a cable. The stopped inverter was tested on such a connection only, not on one that goes through the maker's cloud.

## The interval

Set evcc's interval to 10 s. It is the top-level `interval:` of `evcc.yaml`:

```yaml
interval: 10s
```

The chart's own evcc gets this from `evcc.interval`, `10s` as installed. evcc logs a warning for an interval below 30 s; at 10 s it ran without a fault in the tests.

evcc's interval must not be longer than `controller.supply_stale_after`, 15 s as installed: every reading would then be too old, and Live says "evcc refreshes every 30 s. WattPlane needs 15 s or less."

## When the inverter stops answering

evcc gives no sign of an inverter that stops answering. It keeps answering itself, goes on with its last numbers for about a quarter of a minute, and then reports no solar power and no battery power, with the battery's charge as it last was.

So WattPlane has a rule of its own: a reading with solar power at 0 or below and battery power at 0 or below fails, with the word `evcc_stale` ([settings.md](settings.md#a-real-solar-site)). A site with no grid that is running has one of the two above 0: the sun or the battery carries it. Once the last good reading is older than `controller.supply_stale_after`, every GPU goes to its safe limit and Live says "evcc has no reading from the inverter."

It shows after about half a minute: evcc's quarter of a minute, in which the limits still follow its last numbers, then the 15 s of `controller.supply_stale_after`.

**The one case it does not catch.** A battery that evcc reads through a device of its own, apart from the inverter, and that stops answering by day while the solar meter goes on. The solar power is above 0, so the reading passes, and the battery's charge stands still at its last value. The rule catches it once the sun is down.

## Not supported

- **A solar site that can also draw from the grid or from a generator.** At night its solar power is 0 and its battery may give nothing, which reads like a stopped inverter: every GPU would go to its safe limit.
- **An EV charging site as a real site.** evcc cannot say when a charger stops answering ([live.md](live.md#the-site-types)).
- evcc's sponsor-only device integrations need a token from evcc. That is between the site and evcc.

## What WattPlane reads

| From evcc's state | What for |
|---|---|
| `pvPower` | The solar power |
| `battery.power` | The battery's power: above 0 it gives, below 0 it takes |
| `battery.soc` | The battery's charge |
| `battery.devices[].capacity` | The battery's size, when every entry has one |
| `interval` | How often evcc refreshes |
| `fatal` | A device evcc could not start |

Nothing else is read. evcc's `homePower`, `minSoc` and `battery.capacity` are not used. [settings.md](settings.md#a-real-solar-site) has each word a failed read begins with, and [live.md](live.md#what-live-says-when-a-number-is-missing) what Live says for it.
