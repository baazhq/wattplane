# The demo's day, for the scripts beside this file to source: the one place
# that names it.
#
# DEMO_DAY is the replay config of the recorded day, a file of the ConfigMap
# wattplane-sim (deploy/kind/wattplane.yaml).
#
# DEMO_BATTERY_UNTIL is that day's controller.battery_until: the quarter
# hour after its sun first carries the fleet's full draw of 3,300 W. The sun
# passes 33% of the 10,000 W array at 07:23:08, as
# "go run ./hack/demo/solartrace convert -date 2019-09-07" prints.
#
# DEMO_READY_BY is that day's controller.ready_by: two hours before its sun
# last carries the fleet's full draw, rounded down to a quarter hour. The
# sun is last at or above 33% at 16:44:20, as the same command prints.
#
# shellcheck shell=bash disable=SC2034
DEMO_DAY=demo-day.yaml
DEMO_BATTERY_UNTIL="07:30"
DEMO_READY_BY="14:30"
