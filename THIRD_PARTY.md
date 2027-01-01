# Third-party software and data

WattPlane is licensed under the GNU Affero General Public License v3.0 (AGPL-3.0-only), but for three folders, `proto/`, `gen/` and `examples/`, which are under the Apache License 2.0. [LICENSING.md](LICENSING.md) says which licence covers which folder.

WattPlane bundles, links or talks to the components below. Each keeps its own licence.

## Bundled files

| Component | Where | Licence |
|---|---|---|
| SunSpec model definitions, from [sunspec/models](https://github.com/sunspec/models) | `internal/driver/sunspec/models/`, built into the programs, unchanged | Apache-2.0 |
| Geist and Geist Mono fonts, the variable `woff2` files of the npm package [`geist`](https://www.npmjs.com/package/geist) 1.10.0, from [vercel/geist-font](https://github.com/vercel/geist-font) | `internal/console/static/fonts/`, built into `wattplane-console` and served by it, unchanged, with the licence in `OFL.txt` beside them | SIL Open Font License 1.1 |

## Go modules

Every module of `go.mod`, with the licence read from the module's own licence file at the version named. "Linked" says whether its code is in a WattPlane program.

| Module | Version | Licence | Linked |
|---|---|---|---|
| `github.com/NVIDIA/go-nvml` | v0.13.5-0 | Apache-2.0 | Yes, in `wattplane-node-agent`. It loads NVIDIA's own `libnvidia-ml.so.1` from the server at run time. That library is not in the image |
| `github.com/jackc/pgx/v5` | v5.8.0 | MIT | Yes |
| `github.com/jackc/pgpassfile` | v1.0.0 | MIT | Yes, through pgx |
| `github.com/jackc/pgservicefile` | v0.0.0-20240606120523-5a60cdf6a761 | MIT | Yes, through pgx |
| `github.com/jackc/puddle/v2` | v2.2.2 | MIT | Yes, through pgx |
| `github.com/simonvetter/modbus` | v1.6.4 | MIT | Yes |
| `github.com/goburrow/serial` | v0.1.0 | MIT | Yes, through modbus |
| `gopkg.in/yaml.v3` | v3.0.1 | MIT and Apache-2.0 | Yes |
| `golang.org/x/crypto` | v0.47.0 | BSD-3-Clause | Yes: bcrypt, in `wattplane-console` |
| `golang.org/x/net` | v0.49.0 | BSD-3-Clause | Yes, through grpc |
| `golang.org/x/sync` | v0.19.0 | BSD-3-Clause | Yes, through pgx |
| `golang.org/x/sys` | v0.40.0 | BSD-3-Clause | Yes |
| `golang.org/x/text` | v0.33.0 | BSD-3-Clause | Yes |
| `google.golang.org/grpc` | v1.80.0 | Apache-2.0 | Yes |
| `google.golang.org/protobuf` | v1.36.11 | BSD-3-Clause | Yes |
| `google.golang.org/genproto/googleapis/rpc` | v0.0.0-20260120221211-b8f7ae30c516 | Apache-2.0 | Yes, through grpc |
| `github.com/kr/text` | v0.2.0 | MIT | No: tests of other modules only |
| `github.com/rogpeppe/go-internal` | v1.14.1 | BSD-3-Clause | No: tests of other modules only |

The Go client in `gen/` imports gRPC and protobuf only.

## In the image and beside it

| Component | Where | Licence |
|---|---|---|
| [Distroless](https://github.com/GoogleContainerTools/distroless) `base-debian12`, the image WattPlane's is built on | Every WattPlane image | Apache-2.0 for the image's build. The Debian packages inside it (glibc, libssl, CA certificates, time zone data) keep their own, listed under `/usr/share/doc` in the image |
| [PostgreSQL](https://www.postgresql.org) 16, the image `postgres:16` | Pulled by the `wattplane-server` chart unless `postgres.enabled` is `false`. Not part of WattPlane's image | PostgreSQL License |

## Programs WattPlane talks to

[evcc](https://evcc.io) is a separate program, and is not linked: WattPlane holds none of its code, builds none of it into its image, and only reads its `GET /api/state` over HTTP ([docs/evcc.md](docs/evcc.md)). The chart can run it from evcc's own published image, `evcc/evcc`, unchanged. evcc is under the MIT licence, but for its sponsor-only device integrations, which need a token from evcc. That is between the site and evcc.

The NVIDIA GPU operator, with its DCGM exporter, and Kubernetes run beside WattPlane and are installed by the site. WattPlane reads the exporter's metrics over HTTP and the cluster's API, and holds none of their code.

## Recorded days

The day files in `testdata/traces/` are copied into the image. Each is made from a public dataset and carries its source and licence in its first lines. [docs/datasets.md](docs/datasets.md) says what each day is and what was changed from its source.

| Days | Source | Licence |
|---|---|---|
| `aemo-solar-*.csv` | "Solar Power Dataset (4 Seconds Observations)", AEMO, published by Monash University on Zenodo, <https://doi.org/10.5281/zenodo.4656027> | CC BY 4.0 |
| `fmi-helsinki-*.csv` | "PV production data with ancillary PV and meteorological data including solar radiation measurements from FMI's outdoor solar laboratories in Helsinki, Kuopio and Sodankylä (Finland)", Finnish Meteorological Institute, version 4, <https://fmi.b2share.csc.fi/records/238fk-zyw57>. Karhu, Lindfors, Wandji Nyamsi et al. 2026, <https://doi.org/10.1002/gdj3.70039> | CC BY |
| `pvgis-*.csv` | PVGIS 5.3 hourly data, European Commission, Joint Research Centre, <https://re.jrc.ec.europa.eu/pvg_tools/en/#HR> | "PVGIS © European Union, 2001-2026. Reproduction is authorised, provided the source is acknowledged, save where otherwise stated." |
| `load-apartment-garage-*.csv` | Åse Lekang Sørensen (2021). Residential electric vehicle charging datasets from apartment buildings. Mendeley Data, version 2, <https://data.mendeley.com/datasets/jbks2rcwyj/2> | CC BY 4.0 |
| `load-charging-station-*.csv` | "Level 3 electric vehicle charging dataset", Distributed Electrical Systems Laboratory (DESL), EPFL, <https://github.com/DESL-EPFL/Level-3-EV-charging-dataset> | MIT, with the notice below |
| `load-office-*.csv` | "The Building Data Genome Project 2", Miller, Kathirgamanathan, Picchetti, Arjunan, Park, Nagy, Raftery, Hobson, Shi and Meggers, Zenodo, <https://doi.org/10.5281/zenodo.3887306> | CC BY 4.0, as the record's page states. The `LICENSE` file inside the record's archive is the MIT licence, "Copyright (c) 2020 Building and Urban Data Science (BUDS) Group" |

Two small files of source data are kept for the tests of the tool that makes the solar days, `hack/demo/solartrace/testdata/`: four days of the Helsinki dataset's own rows, and one answer of PVGIS as it came. They are under the licences above and are not in the image.

The notice of the charging station dataset:

```
MIT License

Copyright (c) 2025 Distributed Electrical Systems Laboratory (DESL), École Polytechnique Fédérale De Lausanne (EPFL)

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## The example

`examples/ems/` needs the Python packages `grpcio` and `grpcio-tools` (Apache-2.0), which its README installs with `pip`. They are not in the repository or in the image.

## Used on the local cluster only

Not part of any WattPlane program or image. The files of `deploy/kind/` and `hack/kind-up.sh` pull these to stand in for real hardware.

| Component | Licence |
|---|---|
| [DMTF Redfish-Mockup-Server](https://github.com/DMTF/Redfish-Mockup-Server), image `dmtf/redfish-mockup-server:1.3.0`, with its `public-rackmount1` mockup: a server's BMC | BSD-3-Clause |
| [Fake GPU operator](https://github.com/run-ai/fake-gpu-operator): the GPUs, their labels and their metrics | MIT |
| [nvml-mock](https://github.com/NVIDIA/k8s-test-infra), from NVIDIA's k8s-test-infra: the NVML library the agents set limits through | Apache-2.0 |

## Tools

[Helm](https://helm.sh) 3 (Apache-2.0) installs the two charts, `deploy/charts/wattplane-server` and `deploy/charts/wattplane-node-agent`, and `make chart` packages them. Helm is not in any program or image, and the charts have no dependencies: their templates are WattPlane's own.

Update this file whenever a dependency is added or removed. Do not add a dependency whose licence is not compatible with AGPL-3.0, and none under AGPL or GPL to `proto/`, `gen/` or `examples/`.
