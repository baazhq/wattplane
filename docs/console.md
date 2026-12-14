# Web console

`wattplane-console` serves WattPlane's pages: sign-in, an overview and the GPUs of the site. It is one program in the same image as the others. It keeps nothing of its own: it reads the fleet from the inventory manager and asks the site controller and the simulator how they are.

This is the first part of the console. Replaying a day from a page, the result of a replay and the site's settings come in later steps; their places in the sidebar open a page that says so.

## On the kind cluster

`make kind-up` starts the console with everything else. Then:

```sh
make console
```

forwards local port 8090 to it, prints `http://localhost:8090` and runs until Ctrl-C. `WATTPLANE_CONSOLE_PORT` picks another local port.

The development cluster has one account, in the Secret `wattplane-console` of `deploy/kind/wattplane.yaml`:

| | |
|---|---|
| Email | `admin@example.com` |
| Password | `wattplane-dev` |

That account is for the kind cluster only. `hack/demo/check-console.sh` signs in with it and checks the pages against the cluster; the `kind` workflow runs it.

## The pages

| Path | Page |
|---|---|
| `/sign-in` | Sign in |
| `/` | Overview. Until a replay has finished it says that there is none yet |
| `/gpus` | Every server and GPU the inventory manager lists: the GPU's model and range of limits, the pod on it as `namespace/name`, the pod's class and the limit the GPU enforces now. The numbers reload every 5 seconds |
| `/replay`, `/settings` | Not built yet |

On every page the sidebar shows how many GPUs on how many servers are listed, and "Controller running" while the site controller answers its `/healthz`, "Controller not answering" when it does not.

On the GPUs page:

- A GPU with no pod reads "No work" and counts as flexible. A pod without the label `wattplane.baaz.dev/class: firm` is flexible too.
- The line above the table reads "No replay running. Every GPU is at full power." only when both are true. Otherwise it says how many GPUs enforce a limit below their highest. A replay is running when the simulator was started on one: it then serves `GET /state`.
- A server whose agent has stopped reporting stays in the table, marked "not reporting".
- "Lowest in the last replay" shows a dash until the console keeps the result of a replay.

The site is called "Site" until it can be given a name.

## Sign-in

There is one account and no sign-up. The email and a bcrypt hash of the password come from a Secret, never from the ConfigMap.

- A sign-in lasts 12 hours. The session is a signed cookie, `HttpOnly` and `SameSite=Lax`, and `Secure` when the browser came over HTTPS (directly, or through a proxy that sets `X-Forwarded-Proto: https`).
- Every page and every call needs a session, except sign-in, `/healthz` and the files under `/static/`. A browser without one is sent to sign-in.
- Every form carries a token tied to its session. The sign-in form carries one tied to the browser it was sent to.
- After five failed sign-ins inside a minute from one address, that address is refused for the rest of the minute, with the right password too.
- "Sign out" ends the session: its cookie is refused from then on, until the console restarts or the cookie expires, whichever is first.

To make the hash of a new password:

```sh
echo 'the new password' | wattplane-console -hash-password
```

The password must be at least 8 characters; bcrypt takes no more than 72 bytes.

The cookies are signed with `$WATTPLANE_CONSOLE_SESSION_KEY`, at least 32 characters. Changing it signs everybody out. Without it the console makes a key when it starts, so a restart signs everybody out.

## Nothing from outside

The pages load nothing from another origin, and say so to the browser with a `Content-Security-Policy`. The Geist and Geist Mono fonts are served by the console from `/static/fonts/`, with their license beside them.

## Configuration

[configuration.md](configuration.md#console) lists the config file's keys.
