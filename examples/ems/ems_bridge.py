#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
# Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting
"""A bridge from an energy management system (EMS) to WattPlane.

Every round it asks the EMS how many watts compute may use, hands WattPlane
that number as a cap, and prints what WattPlane answers. To connect your own
EMS, replace allowed_watts().

README.md, beside this file, says how to run it.
"""
import os
import sys
import time

import grpc
from google.protobuf.duration_pb2 import Duration

from wattplane.inventory.v1 import budget_service_pb2 as pb
from wattplane.inventory.v1 import budget_service_pb2_grpc as rpc

ADDRESS = os.environ.get("WATTPLANE_ADDRESS", "localhost:9090")
TOKEN = os.environ.get("WATTPLANE_BUDGET_TOKEN", "")
INTERVAL = int(os.environ.get("EMS_INTERVAL_SECONDS", "60"))
SOURCE = os.environ.get("EMS_NAME", "example-ems")
FILE = os.environ.get("EMS_FILE", "allowed.txt")


def allowed_watts():
    """What the EMS allows compute right now, in watts. Replace this.

    The example reads the number from a file, so that you can change it
    while the bridge runs: echo 16000 > allowed.txt
    """
    with open(FILE, encoding="utf-8") as f:
        return int(float(f.read().strip()))


def verdict(status):
    if status.met:
        return "met"
    if status.below_lowest:
        return "below the lowest: limits alone cannot meet it"
    return "not met yet"


def one_round(wattplane, auth):
    try:
        watts = allowed_watts()
    except (OSError, ValueError) as err:
        # No number from the EMS: send nothing. The cap in force ends by
        # itself, and WattPlane goes back to the site's own limit.
        print(f"no number from the EMS: {err}", file=sys.stderr)
        return
    try:
        # The cap lasts two rounds, so one missed round does not end it.
        wattplane.SetBudget(
            pb.SetBudgetRequest(budget_mw=watts * 1000, valid_for=Duration(seconds=2 * INTERVAL), source=SOURCE),
            metadata=auth, timeout=10,
        )
        s = wattplane.GetBudgetStatus(pb.GetBudgetStatusRequest(), metadata=auth, timeout=10)
    except grpc.RpcError as err:
        print(f"WattPlane did not take the call: {err.code().name}: {err.details()}", file=sys.stderr)
        return
    print(
        f"cap {watts:,} W | compute draws {s.draw_mw // 1000:,} W | limited to {s.limit_mw // 1000:,} W"
        f" | lowest it can go {s.lowest_mw // 1000:,} W | {verdict(s)}",
        flush=True,
    )


def main():
    if not TOKEN:
        sys.exit("set WATTPLANE_BUDGET_TOKEN to the budget token of your WattPlane")
    auth = [("authorization", f"Bearer {TOKEN}")]
    # The calls are not encrypted in this version: run the bridge on the
    # cluster's own network.
    with grpc.insecure_channel(ADDRESS) as channel:
        wattplane = rpc.BudgetServiceStub(channel)
        while True:
            one_round(wattplane, auth)
            time.sleep(INTERVAL)


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        pass
