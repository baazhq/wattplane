# Third-party software

wattplane is proprietary. It bundles or links the following third-party components, which keep their own licenses.

## Bundled files

| Component | Where | License |
|---|---|---|
| SunSpec model definitions, from [sunspec/models](https://github.com/sunspec/models) | `internal/driver/sunspec/models/`, embedded in the binaries, unchanged | Apache-2.0 |

## Go modules linked into the binaries

| Module | License |
|---|---|
| `github.com/simonvetter/modbus` | MIT |
| `github.com/goburrow/serial` | MIT |
| `gopkg.in/yaml.v3` | MIT and Apache-2.0 |

## Used on the development cluster only

Not part of any wattplane binary or image. `deploy/kind/wattplane.yaml` pulls its published image to stand in for a server's BMC.

| Component | License |
|---|---|
| [DMTF Redfish-Mockup-Server](https://github.com/DMTF/Redfish-Mockup-Server), image `dmtf/redfish-mockup-server:1.3.0`, with its `public-rackmount1` mockup | BSD-3-Clause |

Update this file whenever a dependency is added or removed. Do not copy code from AGPL or GPL projects.
