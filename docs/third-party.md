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

Update this file whenever a dependency is added or removed. Do not copy code from AGPL or GPL projects.
