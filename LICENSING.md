# Licensing

WattPlane is licensed under the GNU Affero General Public License v3.0 (AGPL-3.0-only). That is the license of every file in this repository but for the three folders below. Its text is in [LICENSE](LICENSE).

Three folders are licensed under the Apache License 2.0. They are what software that talks to WattPlane is built from, and under that license you may use them in your own software, open source or not.

| Folder | What it holds | License |
| --- | --- | --- |
| `proto/` | The definition of WattPlane's API | Apache-2.0 |
| `gen/` | The Go client made from that definition | Apache-2.0 |
| `examples/` | Examples that call the API, such as the bridge from an energy management system | Apache-2.0 |
| Everything else | WattPlane itself | AGPL-3.0-only |

Each of the three folders holds the text of the Apache License 2.0 as its own `LICENSE` file, and each source file in them names its license in its first lines.

Third-party components keep their own licenses. [THIRD_PARTY.md](THIRD_PARTY.md) lists them.
