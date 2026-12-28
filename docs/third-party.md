# Third-party software

WattPlane is licensed under the GNU Affero General Public License v3.0 (AGPL-3.0-only); see [LICENSE](../LICENSE). It bundles or links the following third-party components, which keep their own licenses.

## Bundled files

| Component | Where | License |
|---|---|---|
| SunSpec model definitions, from [sunspec/models](https://github.com/sunspec/models) | `internal/driver/sunspec/models/`, embedded in the binaries, unchanged | Apache-2.0 |
| Geist and Geist Mono fonts, the variable `woff2` files of the npm package [`geist`](https://www.npmjs.com/package/geist) 1.10.0, from [vercel/geist-font](https://github.com/vercel/geist-font) | `internal/console/static/fonts/`, embedded in `wattplane-console` and served by it, unchanged, with the license in `OFL.txt` beside them | SIL Open Font License 1.1 |

## Data

Solar trace: AEMO 4-second solar generation, from "Solar Power Dataset (4 Seconds Observations)", Monash University, Zenodo, doi:10.5281/zenodo.4656027, CC BY 4.0. One day, and runs of several days, divided by the series' peak.

The file is `testdata/traces/aemo-solar-2019-09-07.csv`, copied into the simulator's image. `testdata/traces/aemo-solar-2019-09-07-three-days.csv` holds the same rows, with lines that tell the console to replay them for three days, the second and third scaled down; its `# source` line carries the credit and says so. `hack/demo/solartrace` made it from the dataset; [mock-and-query.md](mock-and-query.md#the-real-day) says how, and what was changed: the day's clock. The eight files `testdata/traces/aemo-solar-*-days-recorded.csv` are runs of 2, 3, 5 and 7 days cut from the same recording, one row a minute, each the mean of that minute's readings; each carries the credit in its `# source` line and the dataset's page in `# source_url`.

Every trace file of `testdata/traces` that the console lists:

| File | Place | Dates | Kind | Source | Licence |
|---|---|---|---|---|---|
| `aemo-solar-2019-09-07.csv` | Australia, plant not named | 7 September 2019 | recorded | [Solar Power Dataset (4 Seconds Observations)](https://doi.org/10.5281/zenodo.4656027), AEMO, published by Monash University on Zenodo | CC BY 4.0 |
| `aemo-solar-2019-08-18-2-days-recorded.csv` | Australia, plant not named | 18 to 20 August 2019 | recorded | the same | CC BY 4.0 |
| `aemo-solar-2020-04-25-2-days-recorded.csv` | Australia, plant not named | 25 to 27 April 2020 | recorded | the same | CC BY 4.0 |
| `aemo-solar-2020-03-18-3-days-recorded.csv` | Australia, plant not named | 18 to 21 March 2020 | recorded | the same | CC BY 4.0 |
| `aemo-solar-2020-04-24-3-days-recorded.csv` | Australia, plant not named | 24 to 27 April 2020 | recorded | the same | CC BY 4.0 |
| `aemo-solar-2019-08-20-5-days-recorded.csv` | Australia, plant not named | 20 to 25 August 2019 | recorded | the same | CC BY 4.0 |
| `aemo-solar-2020-04-22-5-days-recorded.csv` | Australia, plant not named | 22 to 27 April 2020 | recorded | the same | CC BY 4.0 |
| `aemo-solar-2020-03-16-7-days-recorded.csv` | Australia, plant not named | 16 to 23 March 2020 | recorded | the same | CC BY 4.0 |
| `aemo-solar-2020-04-20-7-days-recorded.csv` | Australia, plant not named | 20 to 27 April 2020 | recorded | the same | CC BY 4.0 |
| `aemo-solar-2019-09-07-three-days.csv` | Australia, plant not named | 7 September 2019, replayed for three days | scaled | the same; days 2 and 3 are the recording at 54% and 45% | CC BY 4.0 |
| `fmi-helsinki-2017-06-22-3-days-recorded.csv` | Helsinki, Finland | 22 to 25 June 2017 | recorded | [PV production data ... from FMI's outdoor solar laboratories in Helsinki, Kuopio and Sodankylä (Finland)](https://fmi.b2share.csc.fi/records/238fk-zyw57), Finnish Meteorological Institute, version 4, doi:10.57707/fmi-b2share.c7b3ec9f19324a6497639d6d8c0cde84; Karhu, Lindfors, Wandji Nyamsi et al. 2026, [doi:10.1002/gdj3.70039](https://doi.org/10.1002/gdj3.70039) | CC BY |
| `fmi-helsinki-2016-06-16-7-days-recorded.csv` | Helsinki, Finland | 16 to 23 June 2016 | recorded | the same | CC BY |
| `fmi-helsinki-2019-03-01-3-days-recorded.csv` | Helsinki, Finland | 1 to 4 March 2019 | recorded | the same | CC BY |
| `fmi-helsinki-2018-03-06-7-days-recorded.csv` | Helsinki, Finland | 6 to 13 March 2018 | recorded | the same | CC BY |
| `fmi-helsinki-2017-12-07-3-days-recorded.csv` | Helsinki, Finland | 7 to 10 December 2017 | recorded | the same | CC BY |
| `fmi-helsinki-2016-12-19-7-days-recorded.csv` | Helsinki, Finland | 19 to 26 December 2016 | recorded | the same | CC BY |
| `pvgis-tashkent-2023-06-15-3-days-weather.csv` | Tashkent, Uzbekistan | 15 to 18 June 2023 | weather | [PVGIS](https://re.jrc.ec.europa.eu/pvg_tools/en/#HR) 5.3 hourly data, radiation database PVGIS-ERA5, European Commission, Joint Research Centre; worked out from satellite and weather records, not measured at a plant | PVGIS © European Union, 2001-2026. Reproduction is authorised, provided the source is acknowledged |
| `pvgis-tashkent-2023-06-18-7-days-weather.csv` | Tashkent, Uzbekistan | 18 to 25 June 2023 | weather | the same | the same |
| `pvgis-tashkent-2023-12-11-3-days-weather.csv` | Tashkent, Uzbekistan | 11 to 14 December 2023 | weather | the same | the same |
| `pvgis-tashkent-2023-12-08-7-days-weather.csv` | Tashkent, Uzbekistan | 8 to 15 December 2023 | weather | the same | the same |
| `pvgis-almaty-2023-06-02-3-days-weather.csv` | Almaty, Kazakhstan | 2 to 5 June 2023 | weather | the same | the same |
| `pvgis-almaty-2023-06-07-7-days-weather.csv` | Almaty, Kazakhstan | 7 to 14 June 2023 | weather | the same | the same |
| `pvgis-almaty-2023-12-04-3-days-weather.csv` | Almaty, Kazakhstan | 4 to 7 December 2023 | weather | the same | the same |
| `pvgis-almaty-2023-12-09-7-days-weather.csv` | Almaty, Kazakhstan | 9 to 16 December 2023 | weather | the same | the same |
| `pvgis-astana-2023-12-18-7-days-weather.csv` | Astana, Kazakhstan | 18 to 25 December 2023 | weather | the same | the same |

The dates of the 2020 runs may be a day or two off: see [mock-and-query.md](mock-and-query.md#the-real-day). `sample-day.csv` is a made-up day for the tests and is not listed by the console.

Measured output from Helsinki: the six files `testdata/traces/fmi-helsinki-*-days-recorded.csv`, copied into the simulator's image, and `hack/demo/solartrace/testdata/fmi-helsinki-2018-04-26-four-days.csv.gz`, four days of the dataset's own rows with its header, for the reader's tests. Each trace carries the credit and the citation in its `# source` line. What was changed: the times are moved to the clock `+02:00`, and each reading is divided by the series' peak; [mock-and-query.md](mock-and-query.md#measured-days-from-helsinki) says how.

Runs worked out from weather records: the nine files `testdata/traces/pvgis-*-days-weather.csv`, for Tashkent, Almaty and Astana, copied into the simulator's image, and `hack/demo/solartrace/testdata/pvgis-tashkent-2023.json.gz`, one answer of PVGIS as it came, for the reader's tests. PVGIS prints its terms under its own reports: "PVGIS © European Union, 2001-2026. Reproduction is authorised, provided the source is acknowledged, save where otherwise stated." Each trace carries the source and that credit in its `# source` line and PVGIS's page in `# source_url`. What was changed: the hours are moved from UTC to the place's clock, and each is divided by the year's peak; [mock-and-query.md](mock-and-query.md#runs-worked-out-from-weather-records-central-asia) says how.

Calculated clear-sky days are not shipped any more: every region has runs made from real data. The seven `testdata/traces/calculated-*.csv` files, made with [pvlib](https://github.com/pvlib/pvlib-python) 0.16.1 (BSD-3-Clause), are gone from the repository and from the simulator's image. One of them, Helsinki's 21 December at a row every 15 minutes, is kept as `internal/console/testdata/calculated-helsinki-2025-12-21.csv` for the test that a file of the kind `calculated` is still read. It is our own calculation, with no data licence; no pvlib code is in wattplane.

### Recorded days of other load

Six files `testdata/traces/load-*.csv`, copied into the simulator's image, are recorded days of a load that shares a grid connection ([grid-site.md](grid-site.md#recorded-days-of-other-load)). Each carries its source and licence in its `# source` line and the dataset's page in `# source_url`. No source's own file is in the repository.

**A public fast charging station**, the three files `load-charging-station-*.csv`: "Level 3 electric vehicle charging dataset", Distributed Electrical Systems Laboratory (DESL), EPFL, <https://github.com/DESL-EPFL/Level-3-EV-charging-dataset>, MIT licence, checked on the repository's `LICENSE` file on 18 December 2026. Its notice: "Copyright (c) 2025 Distributed Electrical Systems Laboratory (DESL), École Polytechnique Fédérale De Lausanne (EPFL)", with the MIT permission notice, which that file holds in full. What was changed: the AC charging power of the two plugs is added minute by minute, a minute in which no vehicle charges is 0 W, each minute is divided by the series' 99.9th percentile, and the times are taken as Swiss local time.

**An office building**, the three files `load-office-*.csv`: "The Building Data Genome Project 2", Miller, Kathirgamanathan, Picchetti, Arjunan, Park, Nagy, Raftery, Hobson, Shi and Meggers, Zenodo, <https://doi.org/10.5281/zenodo.3887306>, CC BY 4.0 as the record's page states, checked on 18 December 2026. The `LICENSE` file inside the record's zip is the MIT licence, "Copyright (c) 2020 Building and Urban Data Science (BUDS) Group". What was changed: one building's raw hourly electricity readings are divided by the series' 99.9th percentile, with kWh in an hour taken as kW, and the times are taken as the building's local time.

**An apartment garage**, the three files `load-apartment-garage-*.csv`: Åse Lekang Sørensen (2021). Residential electric vehicle charging datasets from apartment buildings. Mendeley Data, version 2. doi:10.17632/jbks2rcwyj.2, <https://data.mendeley.com/datasets/jbks2rcwyj/2>, CC BY 4.0 as the dataset's page states, checked on 18 December 2026. The file read is `Dataset 5_AMS data from garage Bl2.csv`, and of it only the column `AMS_kWh`, the garage's smart meter; its synthetic columns are not used. The article that describes the data is by Åse Lekang Sørensen, Karen Byskov Lindberg, Igor Sartori and Inger Andresen (Data in Brief, volume 36, 2021, doi:10.1016/j.dib.2021.107105). What was changed: each hourly reading is divided by the recorded peak, the series' 99.9th percentile, 24 kW, with kWh in an hour taken as kW; each file's note says so. The raw file is not in the repository.

## Go modules

Every module of `go.mod`, with the licence read from the module's own licence file at the version named. "Linked" says whether its code is in a WattPlane binary.

| Module | Version | License | Linked |
|---|---|---|---|
| `github.com/NVIDIA/go-nvml` | v0.13.5-0 | Apache-2.0 | yes, in `wattplane-node-agent`. It loads NVIDIA's own `libnvidia-ml.so.1` from the server at run time; that library is not in the image |
| `github.com/jackc/pgx/v5` | v5.8.0 | MIT | yes |
| `github.com/jackc/pgpassfile` | v1.0.0 | MIT | yes, through pgx |
| `github.com/jackc/pgservicefile` | v0.0.0-20240606120523-5a60cdf6a761 | MIT | yes, through pgx |
| `github.com/jackc/puddle/v2` | v2.2.2 | MIT | yes, through pgx |
| `github.com/simonvetter/modbus` | v1.6.4 | MIT | yes |
| `github.com/goburrow/serial` | v0.1.0 | MIT | yes, through modbus |
| `gopkg.in/yaml.v3` | v3.0.1 | MIT and Apache-2.0 | yes |
| `golang.org/x/crypto` | v0.47.0 | BSD-3-Clause | yes: bcrypt, in `wattplane-console` |
| `golang.org/x/net` | v0.49.0 | BSD-3-Clause | yes, through grpc |
| `golang.org/x/sync` | v0.19.0 | BSD-3-Clause | yes, through pgx |
| `golang.org/x/sys` | v0.40.0 | BSD-3-Clause | yes |
| `golang.org/x/text` | v0.33.0 | BSD-3-Clause | yes |
| `google.golang.org/grpc` | v1.80.0 | Apache-2.0 | yes |
| `google.golang.org/protobuf` | v1.36.11 | BSD-3-Clause | yes |
| `google.golang.org/genproto/googleapis/rpc` | v0.0.0-20260120221211-b8f7ae30c516 | Apache-2.0 | yes, through grpc |
| `github.com/kr/text` | v0.2.0 | MIT | no: tests of other modules only |
| `github.com/rogpeppe/go-internal` | v1.14.1 | BSD-3-Clause | no: tests of other modules only |

## In the image and beside it

| Component | Where | License |
|---|---|---|
| [Distroless](https://github.com/GoogleContainerTools/distroless) `base-debian12`, the image WattPlane's is built on | every WattPlane image | Apache-2.0 for the image's build; the Debian packages inside it (glibc, libssl, CA certificates, time zone data) keep their own, listed under `/usr/share/doc` in the image |
| [PostgreSQL](https://www.postgresql.org) 16, the image `postgres:16` | pulled by the `wattplane-server` chart unless `postgres.enabled` is `false`. Not part of WattPlane's image | PostgreSQL License |

## Programs WattPlane talks to

[evcc](https://evcc.io) is a separate program, and is not linked: WattPlane holds none of its code, builds none of it into its image, and only reads its `GET /api/state` over HTTP ([evcc.md](evcc.md)). The chart can run it from evcc's own published image, `evcc/evcc`, unchanged. evcc is under the MIT licence, but for its sponsor-only device integrations, which need a token from evcc. That is between the site and evcc.

## Used on the development cluster only

Not part of any wattplane binary or image. `deploy/kind/wattplane.yaml` and `deploy/kind/node-agent-values.yaml` pull its published image to stand in for a server's BMC.

| Component | License |
|---|---|
| [DMTF Redfish-Mockup-Server](https://github.com/DMTF/Redfish-Mockup-Server), image `dmtf/redfish-mockup-server:1.3.0`, with its `public-rackmount1` mockup | BSD-3-Clause |

## Tools

[Helm](https://helm.sh) 3 (Apache-2.0) installs the two charts, `deploy/charts/wattplane-server` and `deploy/charts/wattplane-node-agent`, and `make chart` packages them. Helm is not in any binary or image, and the charts have no dependencies: their templates are WattPlane's own.

Update this file whenever a dependency is added or removed. Do not add a dependency whose licence is not compatible with AGPL-3.0.
