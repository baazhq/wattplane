#!/usr/bin/env bash
# The demo, in one command: make demo.
#
# Brings the kind cluster up if it is not (hack/kind-up.sh check), makes the eight
# fake GPUs busy with four firm and four flexible pods, sets every mock BMC
# to 250 W, and then replays one recorded day of sun three times, 24 site
# hours each, 10 minutes of real time:
#
#   following    the battery paced until the morning (controller.battery_until)
#                and filled for the night by the afternoon (controller.ready_by)
#   fixed-full   every GPU held at 350 W (controller.hold_limit)
#   fixed-safe   every GPU held at the highest fixed limit that keeps the
#                site up through the day, as wattplane-sim -best-hold works
#                it out from the replay's own model. It is held to the same
#                floor as the plan: the reserve plus the controller's reserve
#                margin (reserve_margin_pct of its config)
#
# Each run restarts the simulator, so each starts at 14:00 with a full
# battery, and is exported under its name. At the end the settings are
# removed, out/demo/report.html is written from the three exports, and the
# three reports are printed and checked:
#
#   following    no dark time, no reading over its budget, a lowest charge at or above the reserve plus
#                the reserve margin, and a charge of 99% or more again
#                before the 24 site hours are over
#   fixed-full   dark time above zero
#   fixed-safe   no dark time, and less GPU energy than following
#
# It takes a little over 30 minutes on a cluster that is up. Watch it from a
# second terminal with make demo-watch. Needs docker, kind, kubectl and helm.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
OUT="${WATTPLANE_DEMO_OUT:-out/demo}"
# The recorded day and its controller.battery_until, from the one place
# that names them.
# shellcheck source=hack/demo/day.sh
source hack/demo/day.sh
DAY="${DEMO_DAY}"
UNTIL="${DEMO_BATTERY_UNTIL}"
READY="${DEMO_READY_BY}"
# The GPUs' lowest and highest limit, and what every server draws without
# its GPUs.
MIN_W=100
FULL_W=350
NODE_BASE_W=250
WANT_GPUS=8
# Where the exports are written: in the inventory manager's pod, which has
# wattplane-ctl. The image has no shell to copy them out with.
EXPORTS=/tmp/wattplane-demo
ZONE="Australia/Brisbane"
BMC_POWER_URL=http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet demo l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
CTL=("${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- /usr/local/bin/wattplane-ctl)

sim_config() {
  "${KCTL[@]}" -n wattplane patch deployment wattplane-sim --type=json -p \
    "[{\"op\": \"replace\", \"path\": \"/spec/template/spec/containers/0/args\", \"value\": [\"-config=/etc/wattplane/config/$1\"]}]" >/dev/null
}
state() {
  "${KCTL[@]}" get --raw /api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy/state
}
# restore leaves the cluster as make kind-check left it.
restore() {
  RESTORED=1
  "${CTL[@]}" set controller.battery_until= controller.ready_by= controller.hold_limit= >/dev/null || true
  sim_config sim.yaml || true
  "${KCTL[@]}" -n wattplane rollout status deployment/wattplane-sim --timeout 3m >/dev/null || true
  "${KCTL[@]}" -n wattplane exec deployment/wattplane-sim -- \
    /usr/local/bin/wattplane-ctl scenario midday_surplus >/dev/null || true
}
# ARMED is set when the check starts to change the cluster. From then on
# what it changed is put back however it ends: a step that stops the
# check without a word of its own leaves nothing behind for the next one.
ARMED=""
RESTORED=""
on_exit() {
  local status=$?
  if [[ -n "${ARMED}" && -z "${RESTORED}" ]]; then
    restore
  fi
  exit "${status}"
}
trap on_exit EXIT
fail() {
  echo "demo: FAILED: $1" >&2
  state >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-sim --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  restore
  exit 1
}
# wait_for WHAT SQL waits up to two minutes for SQL to give "t".
wait_for() {
  local got=""
  for _ in $(seq 1 60); do
    got=$("${PSQL[@]}" -Atc "$2" 2>/dev/null || true)
    [[ "${got}" == t ]] && return 0
    sleep 2
  done
  fail "$1"
}

# run LABEL SETTING... replays the day once with the settings given, and
# exports it under LABEL. It leaves the run's span in Postgres's real time
# in RUN_SINCE and RUN_UNTIL.
RUN_SINCE=""
RUN_UNTIL=""
run() {
  local label="$1" restarted since end done_ until exported
  shift
  echo
  echo "== Run ${label}: $*"
  "${CTL[@]}" set "$@" >/dev/null
  # Two ticks, so that the controller has read the settings before the
  # day starts.
  sleep 5

  restarted=$("${PSQL[@]}" -Atc "SELECT now()")
  sim_config "${DAY}"
  # A simulator already on this config is not restarted by the patch.
  "${KCTL[@]}" -n wattplane rollout restart deployment/wattplane-sim >/dev/null
  "${KCTL[@]}" -n wattplane rollout status deployment/wattplane-sim --timeout 3m >/dev/null

  # The run is counted from the controller's first good reading of the new
  # day: one taken after the restart, in the first hour from 14:00, where
  # the site's clock went back. The simulator of the run before keeps
  # answering until the new one is ready, and its clock is a day or more on,
  # so a reading of it is never taken for the start. After a simulator
  # that replayed nothing the reading before has no site time: make
  # demo-grid comes here from a day of charger load of an earlier date.
  since=""
  for _ in $(seq 1 60); do
    since=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM (
        SELECT id, recorded_at, site_time, lag(site_time) OVER (ORDER BY id) AS before
        FROM supply_readings WHERE error IS NULL) r
      WHERE recorded_at > '${restarted}' AND site_time IS NOT NULL
        AND (site_time AT TIME ZONE '${ZONE}')::time BETWEEN '14:00' AND '15:00'
        AND (before IS NULL OR site_time < before)
      ORDER BY id LIMIT 1")
    [[ -n "${since}" ]] && break
    sleep 2
  done
  [[ -n "${since}" ]] || fail "${label}: the site controller has no good reading of the restarted day after two minutes"
  end=$("${PSQL[@]}" -Atc "SELECT site_time + interval '24 hours' FROM supply_readings
    WHERE recorded_at >= '${since}' AND error IS NULL AND site_time IS NOT NULL ORDER BY id LIMIT 1")
  echo "demo: ${label}: started; waiting for 24 site hours, until $("${PSQL[@]}" -Atc "SELECT to_char('${end}'::timestamptz AT TIME ZONE '${ZONE}', 'HH24:MI \"on\" YYYY-MM-DD')") at the site, 10 minutes from now"

  done_=""
  for i in $(seq 1 150); do
    done_=$("${PSQL[@]}" -Atc "SELECT max(site_time) >= '${end}' FROM supply_readings
      WHERE recorded_at >= '${since}' AND error IS NULL" 2>/dev/null || true)
    [[ "${done_}" == t ]] && break
    # A line every site hour and a half or so.
    if ((i % 8 == 0)); then
      "${PSQL[@]}" -Atc "SELECT 'demo: ${label}: ' || to_char(r.site_time AT TIME ZONE '${ZONE}', 'HH24:MI') || ' at the site, sun '
          || r.pv_mw / 1000 || ' W, charge ' || round(r.min_soc_pct::numeric, 1) || '%, load ' || r.load_mw / 1000 || ' W'
          || CASE WHEN r.load_mw = 0 AND i.battery_state = 2 THEN ', DARK' ELSE '' END
        FROM supply_readings r LEFT JOIN inverter_readings i ON i.supply_reading_id = r.id
        WHERE r.error IS NULL ORDER BY r.id DESC LIMIT 1" 2>/dev/null || true
    fi
    sleep 5
  done
  [[ "${done_}" == t ]] || fail "${label}: the replay did not cover 24 site hours in 12 minutes"

  # Every run is exported over the same span: it ends at the first good
  # reading at or after the 24 site hours, not at whenever the export ran.
  until=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM supply_readings
    WHERE recorded_at >= '${since}' AND error IS NULL AND site_time >= '${end}' ORDER BY id LIMIT 1")
  [[ -n "${until}" ]] || fail "${label}: no good reading at or after the end of the run"
  exported=$("${CTL[@]}" export -from "$(utc "${since}")" -to "$(utc "${until}")" -label "${label}" \
    -sim-url http://wattplane-sim.wattplane:8020 -out "${EXPORTS}/${label}") || fail "${label}: wattplane-ctl export failed"
  echo "demo: ${exported}"
  RUN_SINCE="${since}"
  RUN_UNTIL="${until}"
}
# utc TIMESTAMP writes a Postgres timestamp as RFC 3339 in UTC.
utc() {
  "${PSQL[@]}" -Atc "SELECT to_char('$1'::timestamptz AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
}
# number LABEL LINE prints the first number on the report line that starts
# with LINE.
number() {
  sed -n "s/^$2  *\([0-9][0-9.]*\).*/\1/p" "${OUT}/$1.txt" | head -1
}

echo "== The cluster"
if ! kind get clusters 2>/dev/null | grep -qx "${CLUSTER}" \
  || ! "${KCTL[@]}" -n wattplane get deployment wattplane-sim >/dev/null 2>&1; then
  hack/kind-up.sh check
fi
# The site may be up with no node agents: make kind-up starts none.
hack/kind-up.sh agents >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-inventory-manager --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-controller --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane get configmap wattplane-sim -o "jsonpath={.data.demo-day\.yaml}" | grep -q trace \
  || fail "the cluster is from before the demo: its simulator has no ${DAY}. Run make kind-up again"
# The points of charge above the reserve that the controller's plan leaves
# in the battery, from its config. The best fixed limit is held to the same
# floor.
MARGIN_PCT=$("${KCTL[@]}" -n wattplane get configmap wattplane-controller -o 'jsonpath={.data.controller\.yaml}' \
  | sed -n 's/^ *reserve_margin_pct: *\([0-9.]*\).*/\1/p')
MARGIN_PCT="${MARGIN_PCT:-0}"

ARMED=1
echo "== The workloads: four firm pods and four flexible ones, one GPU each"
# The mixed sample pods of make kind-up hold the GPUs: the all-busy set
# takes their place.
"${KCTL[@]}" -n demo delete pod --ignore-not-found --wait=true \
  -l wattplane.baaz.dev/demo-set=mixed >/dev/null 2>&1 || true
"${KCTL[@]}" apply -f deploy/kind/demo-workloads.yaml >/dev/null
"${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 3m >/dev/null \
  || fail "the demo pods are not all running"

echo "== Every server's BMC reports ${NODE_BASE_W} W"
for pod in $("${KCTL[@]}" -n wattplane get pods -l app=wattplane-node-agent -o name); do
  "${KCTL[@]}" -n wattplane exec "${pod}" -c redfish-mock -- \
    curl -fsS -o /dev/null -X PATCH -H 'Content-Type: application/json' \
    -d "{\"PowerWatts\": {\"Reading\": ${NODE_BASE_W}}}" "${BMC_POWER_URL}" \
    || fail "could not set the mock BMC of ${pod}"
done
wait_for "the nodes' base power is not ${NODE_BASE_W} W" \
  "SELECT count(*) = 2 AND bool_and(base_power_mw = ${NODE_BASE_W} * 1000) FROM nodes"
wait_for "the GPUs are not all busy, four firm and four flexible" \
  "SELECT count(*) = ${WANT_GPUS} AND count(*) FILTER (WHERE workload_class = 1) = 4
     AND count(*) FILTER (WHERE workload_class = 2) = 4 AND bool_and(utilization_pct = 100)
   FROM gpus WHERE removed_at IS NULL AND sampled_at > now() - interval '10 seconds'"
"${PSQL[@]}" -c "SELECT n.name AS node, n.base_power_mw / 1000 AS base_w, g.gpu_index, g.pod_name,
    CASE g.workload_class WHEN 1 THEN 'firm' WHEN 2 THEN 'flexible' END AS class
  FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 3"

mkdir -p "${OUT}"

# The highest fixed limit that keeps this site up through this day, from
# the simulator's model of it: no run is needed to find it.
level=$("${KCTL[@]}" -n wattplane exec deployment/wattplane-sim -- /usr/local/bin/wattplane-sim \
  "-config=/etc/wattplane/config/${DAY}" -best-hold -gpus "${WANT_GPUS}" -base-w "$((2 * NODE_BASE_W))" \
  -min-w "${MIN_W}" -max-w "${FULL_W}" -margin-pct "${MARGIN_PCT}") || fail "wattplane-sim -best-hold found no fixed limit that keeps the site up"
[[ "${level}" =~ ^[0-9]+$ ]] || fail "wattplane-sim -best-hold printed \"${level}\", not a limit in watts"
echo "demo: the highest fixed limit that keeps the site up through the day, with the charge ${MARGIN_PCT} points or more above the reserve, is ${level} W for each GPU"

run following "controller.battery_until=${UNTIL}" "controller.ready_by=${READY}" controller.hold_limit=
# The battery of the run that follows the supply: its lowest charge against
# the floor of the plan, and when it was full again after the night.
FOLLOWING="recorded_at >= '${RUN_SINCE}' AND recorded_at <= '${RUN_UNTIL}' AND error IS NULL"
read -r lowest_following floor_following above_following < <("${PSQL[@]}" -AtF' ' -c "SELECT round(min(min_soc_pct)::numeric, 2),
    round((max(max_reserve_pct) + ${MARGIN_PCT})::numeric, 2), min(min_soc_pct) >= max(max_reserve_pct) + ${MARGIN_PCT}
  FROM supply_readings WHERE ${FOLLOWING}")
full_following=$("${PSQL[@]}" -Atc "SELECT to_char(min(site_time) AT TIME ZONE '${ZONE}', 'HH24:MI')
  FROM supply_readings WHERE ${FOLLOWING} AND min_soc_pct >= 99
    AND id > (SELECT id FROM supply_readings WHERE ${FOLLOWING} ORDER BY min_soc_pct, id LIMIT 1)")
run fixed-full controller.battery_until= controller.ready_by= "controller.hold_limit=${FULL_W}"
run fixed-safe controller.battery_until= controller.ready_by= "controller.hold_limit=${level}"

echo
echo "== The settings are removed and the scenarios are back"
restore

echo "== The report"
"${CTL[@]}" report -html - "${EXPORTS}/following" "${EXPORTS}/fixed-full" "${EXPORTS}/fixed-safe" >"${OUT}/report.html" \
  || fail "wattplane-ctl report -html failed"
grep -q '</html>' "${OUT}/report.html" || fail "${OUT}/report.html is not a whole page"
for label in following fixed-full fixed-safe; do
  "${CTL[@]}" report "${EXPORTS}/${label}" >"${OUT}/${label}.txt" || fail "wattplane-ctl report ${label} failed"
  echo
  cat "${OUT}/${label}.txt"
done
echo

verdict=0
check() {
  if [[ "$("${PSQL[@]}" -Atc "SELECT $2")" == t ]]; then
    echo "demo: OK: $1"
  else
    echo "demo: NOT AS EXPECTED: $1" >&2
    verdict=1
  fi
}
dark_following=$(number following "dark time, site hours")
dark_full=$(number fixed-full "dark time, site hours")
dark_safe=$(number fixed-safe "dark time, site hours")
kwh_following=$(number following "GPU energy delivered, kWh")
kwh_full=$(number fixed-full "GPU energy delivered, kWh")
kwh_safe=$(number fixed-safe "GPU energy delivered, kWh")
check "following: no dark time (${dark_following} site hours)" "${dark_following:-1} = 0"
over_following=$(number following "readings over budget")
check "following: no reading over its budget (${over_following} readings)" "${over_following:-1} = 0"
check "following: the lowest charge, ${lowest_following}%, is at or above the reserve plus the margin, ${floor_following}%" \
  "'${above_following}' = 't'"
check "following: the charge is 99% or more again before the 24 site hours are over, at ${full_following:-no time} the next day" \
  "'${full_following}' <> ''"
check "fixed-full, every GPU at ${FULL_W} W: dark for ${dark_full} site hours" "${dark_full:-0} > 0"
check "fixed-safe, every GPU at ${level} W, the highest fixed limit that keeps the site up: no dark time (${dark_safe} site hours)" "${dark_safe:-1} = 0"
check "over the day, following delivered more GPU energy than fixed-safe: ${kwh_following} kWh against ${kwh_safe} kWh" \
  "${kwh_safe:-0} < ${kwh_following:-0}"
echo "demo: GPU energy delivered: following ${kwh_following} kWh, fixed-full ${kwh_full} kWh, fixed-safe ${kwh_safe} kWh"
echo "demo: the report is ${OUT}/report.html; the exports are in the inventory manager's pod under ${EXPORTS}"
exit "${verdict}"
