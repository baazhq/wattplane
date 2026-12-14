# Third-party software

wattplane is proprietary. It bundles or links the following third-party components, which keep their own licenses.

## Bundled files

| Component | Where | License |
|---|---|---|
| SunSpec model definitions, from [sunspec/models](https://github.com/sunspec/models) | `internal/driver/sunspec/models/`, embedded in the binaries, unchanged | Apache-2.0 |
| Geist and Geist Mono fonts, the variable `woff2` files of the npm package [`geist`](https://www.npmjs.com/package/geist) 1.10.0, from [vercel/geist-font](https://github.com/vercel/geist-font) | `internal/console/static/fonts/`, embedded in `wattplane-console` and served by it, unchanged, with the license in `OFL.txt` beside them | SIL Open Font License 1.1 |

## Data

Solar trace: AEMO 4-second solar generation, from "Solar Power Dataset (4 Seconds Observations)", Monash University, Zenodo, doi:10.5281/zenodo.4656027, CC BY 4.0. One day, divided by the series' peak.

The file is `testdata/traces/aemo-solar-2019-09-07.csv`, copied into the simulator's image. `hack/demo/solartrace` made it from the dataset; [mock-and-query.md](mock-and-query.md#the-real-day) says how, and what was changed: the day's clock.

## Go modules linked into the binaries

| Module | License |
|---|---|
| `github.com/simonvetter/modbus` | MIT |
| `github.com/goburrow/serial` | MIT |
| `gopkg.in/yaml.v3` | MIT and Apache-2.0 |
| `golang.org/x/crypto` (bcrypt, in `wattplane-console`) | BSD-3-Clause |

## Used on the development cluster only

Not part of any wattplane binary or image. `deploy/kind/wattplane.yaml` pulls its published image to stand in for a server's BMC.

| Component | License |
|---|---|
| [DMTF Redfish-Mockup-Server](https://github.com/DMTF/Redfish-Mockup-Server), image `dmtf/redfish-mockup-server:1.3.0`, with its `public-rackmount1` mockup | BSD-3-Clause |

Update this file whenever a dependency is added or removed. Do not copy code from AGPL or GPL projects.
