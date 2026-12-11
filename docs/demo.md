# One use case, end to end, on a laptop

This runs "GPU power follows the supply" and "safe floor when readings stop" on a local Kubernetes cluster. Only the power supply is simulated, by a mock inverter. The GPUs, their labels and their metrics come from the fake GPU operator, and limits are set through NVML (NVIDIA's nvml-mock), as on a real site.

You need Docker, kind, kubectl and helm. Go is not needed: the image is built inside Docker.

## 1. Bring it up

```sh
make kind-up      # about 6 minutes
```

It creates a cluster with two GPU nodes of four L40S each, deploys Postgres, the inventory manager, the mock inverter, the site controller and the node agents, and then runs the whole use case once as a check. It ends with:

```
kind-up: OK: limits follow the supply and the settings, and fall to the safe limit, set through NVML
```

The steps below do the same by hand. Set these first:

```sh
K="kubectl --context kind-wattplane -n wattplane"
PSQL="$K exec deploy/postgres -- psql -U wattplane -d wattplane"
CTL="$K exec deploy/wattplane-inventory-manager -- wattplane-ctl"
SIM="$K exec deploy/wattplane-sim -- wattplane-ctl"
gpus() { $PSQL -c "SELECT n.name AS node, g.gpu_index, g.model, g.power_draw_mw, g.desired_limit_mw, g.enforced_limit_mw FROM gpus g JOIN nodes n ON n.id = g.node_id ORDER BY 1, 2"; }
```

## 2. See the inventory

```sh
gpus
```

Eight GPUs, found by the agents from the node labels and the DCGM exporter. The mock inverter starts on `midday_surplus`, strong sun, so every GPU is at its highest limit: `enforced_limit_mw` equals the top of the L40S range.

## 3. Take the supply away

```sh
$SIM scenario at_reserve
sleep 5; gpus
```

The battery is at its reserve and there is no sun. Within about 4 seconds every GPU is at its lowest limit. `desired_limit_mw` is what the controller decided, `enforced_limit_mw` is what the GPU reports after the agent set it.

Why it happened, from Postgres:

```sh
$PSQL -c "SELECT d.decided_at, d.node_name, d.old_limit_mw, d.new_limit_mw, d.reason, r.available_now_mw FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id ORDER BY d.id DESC LIMIT 8"
```

Each decision points at the supply reading that caused it. And on the GPUs themselves:

```sh
kubectl --context kind-wattplane -n nvml-mock exec ds/nvml-mock -- nvidia-smi --query-gpu=index,power.limit --format=csv
```

## 4. Bring it back

```sh
$SIM scenario midday_surplus
sleep 5; gpus
```

`$SIM scenario` with no name lists the eight scenarios. On this small cluster every scenario but `at_reserve` supplies more than the GPUs can use, so step 5 is how to see a limit in between.

## 5. Change a setting while everything runs

```sh
$CTL settings
$CTL set controller.margin=7800
sleep 5; gpus
```

With 7800 W held back, 2200 W of the inverter's 10 kW are left: 400 W for the two nodes and 225 W for each GPU, if the L40S range is 100 W to 350 W. Nothing was restarted. The controller logs the change:

```sh
$K logs deploy/wattplane-controller --tail 12
```

## 6. Stop the controller: the safe floor

```sh
$CTL set gpu.safe_limit=150
$K scale deploy/wattplane-controller --replicas=0
sleep 20; gpus
$K logs ds/wattplane-node-agent --tail 6
```

Nothing renews the limits now. They run out after 15 seconds, and every agent brings its GPUs down to the safe limit by itself: `enforced_limit_mw` is 150000, while `desired_limit_mw` still shows the last decision.

```sh
$K scale deploy/wattplane-controller --replicas=1
sleep 10; gpus
```

The controller is back and the GPUs return to 225 W.

The same floor holds when the inverter stops answering (`$K scale deploy/wattplane-sim --replicas=0`): after 15 seconds without a reading the controller itself decides the safe limit for every GPU, with the reason `supply_stale`.

## 7. Clean up

```sh
$CTL set controller.margin= gpu.safe_limit=     # back to the defaults
make kind-down                                  # delete the cluster
```

## Recommend mode

The agents on this cluster set limits themselves. To see them only recommend, with a row per recommendation for a console to show:

```sh
$CTL set agent.limit_mode=recommend
$SIM scenario at_reserve
sleep 6
$PSQL -c "SELECT node_name, gpu_uuid, current_limit_mw, recommended_limit_mw, status FROM recommendations ORDER BY id DESC LIMIT 8"
$CTL set agent.limit_mode=
```
