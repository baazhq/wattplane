# Security

## Reporting a problem

Use "Report a vulnerability" on the Security tab of this repository. It opens a private report that only the maintainers see. Please do not open a public issue for a security problem.

## What to know before you install

- **No TLS between the agents and the server in this version.** The node agents and the inventory manager talk in the clear, and so does the site's token. Keep them on one cluster network.
- **The console has one account.** Do not put it on the public internet. Reach it with `kubectl port-forward`, or behind access control of your own.
- **The node agent runs as root on each GPU server.** The driver lets only root change a GPU's power limit.
- **WattPlane changes GPU power limits and nothing else.** It does not command a battery, an inverter, a charger or a breaker, and it is not a safety device. Your site's own equipment stays in charge of electrical safety.
- **It starts by changing nothing.** On real GPUs the agents start in Recommend only, and removing them puts every GPU back to its default limit. [docs/install.md](docs/install.md) has the first-run check.
