# Connect your EMS

This example is a bridge between an energy management system (EMS) and WattPlane. Every round it reads how many watts the EMS allows compute, hands WattPlane that number as a cap, and prints WattPlane's answer.

To connect your own EMS, copy `ems_bridge.py` and replace one function, `allowed_watts()`, with a read from your EMS. The rest stays.

## Run it on the simulated cluster

You need the cluster of the [quick start](../../docs/quick-start.md) and Python 3.

In one terminal, open a way to WattPlane:

```sh
kubectl -n wattplane port-forward svc/wattplane-inventory-manager 9090:9090
```

In another, from this folder:

```sh
pip install -r requirements.txt

# Make the Python client from the API's definition.
python -m grpc_tools.protoc -I ../../proto --python_out=. --grpc_python_out=. \
  wattplane/inventory/v1/budget_service.proto wattplane/inventory/v1/types.proto

# The token every call carries.
export WATTPLANE_BUDGET_TOKEN=$(kubectl -n wattplane get secret wattplane-budget-token -o jsonpath='{.data.token}' | base64 -d)

echo 20000 > allowed.txt
EMS_INTERVAL_SECONDS=10 python ems_bridge.py
```

Every round prints one line:

```
cap 20,000 W | compute draws 19,950 W | limited to 20,000 W | lowest it can go 14,400 W | met
```

Change the number while it runs, and watch the limits follow on the console's GPUs page:

```sh
echo 16000 > allowed.txt
```

The two numbers are for the quick start's default fleet, 32 H100 on four servers, with no replay running. That fleet draws 30,400 W at full power and 14,400 W at its lowest, so both caps lower it. The smaller fleet (`make kind-up FLEET=l40s`, 8 L40S on two servers) draws 3,300 W at full power and 1,300 W at its lowest, so 20000 and 16000 change nothing there: use `2500` and then `2000`.

Stop the bridge with Ctrl-C. The cap ends by itself two rounds later.

## The three calls

| Call | What it does |
|---|---|
| `SetBudget` | Hands WattPlane a cap in milliwatts, with how long it lasts or when it ends, and the sender's name |
| `GetBudgetStatus` | Says what compute draws, what it is limited to, the lowest it can go, and whether the cap is met |
| `ClearBudget` | Ends the cap in force now |

## The rules

- The lowest number wins. A cap never raises what the site's own supply allows.
- The cap is for all of compute: the servers and their GPUs together.
- A cap always ends, after 24 hours at most. Send it again to keep it. An EMS that stops sending is not obeyed forever.
- WattPlane only changes GPU limits. A cap below the lowest compute can go puts every GPU at its lowest limit, and the status says so.

[External cap](../../docs/external-cap.md) has the rest.

## Other languages

The calls are defined in [`budget_service.proto`](../../proto/wattplane/inventory/v1/budget_service.proto). The same command with another language's gRPC plugin makes a client for Go, Java, C#, Rust and others. A Go client is already in this repository, in `gen/wattplane/inventory/v1`.

## License

This example, the API's definition in `proto/` and the Go client in `gen/` are licensed under the Apache License 2.0. Under that license you may use them in your own software, open source or not. The rest of WattPlane is AGPL-3.0-only: [LICENSING.md](../../LICENSING.md) says which is which.
