#!/usr/bin/env bash
# Three days in a row, in one command: make demo-days.
#
# make demo replays one sunny day and starts with full batteries, so it
# cannot show a battery that starts the night part full. This replays the
# recorded day for three site days from 14:00 with weaker sun on the second
# and third (demo-days.yaml of the ConfigMap wattplane-sim: day_scale_pct
# 100, 54, 45, 100), twice, 72 site hours each, 30 minutes of real time:
#
#   ready      the battery paced until the morning (controller.battery_until)
#              and filled for the night by the afternoon (controller.ready_by)
#   unready    the battery paced until the morning only: by day the GPUs get
#              all the sun, and the battery gets what is left over
#
# and checks:
#
#   ready      no dark time, no reading over its budget, and a lowest charge
#              above the reserve
#   unready    dark time above zero. This run shows what the rule for the day
#              changes, and that the checks of the first run can fail
#   ready      delivered more GPU energy than the best fixed limit would
#              have. That limit is not run: wattplane-sim -best-hold -days 3
#              works it out from the replay's own model, held to the same
#              floor as the plan, and a held limit with no dark time
#              delivers the limit times the GPUs times 72 hours
#
# Then it removes the settings and puts the scenarios back. Brings the
# cluster up if it is not. A little over an hour. Needs docker, kind,
# kubectl and helm.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
OUT="${WATTPLANE_DEMO_OUT:-out/demo-days}"
# The recorded day's controller.battery_until and controller.ready_by, from
# the one place that names them. Both are made for the day at 100%: a
# site's settings are made for a clear day.
# shellcheck source=hack/demo/day.sh
source hack/demo/day.sh
UNTIL="${DEMO_BATTERY_UNTIL}"
READY="${DEMO_READY_BY}"
DAYS_CONFIG=demo-days.yaml
DAYS=3
HOURS=$((DAYS * 24))
# The GPUs' lowest and highest limit, and what every server draws without
# its GPUs.
MIN_W=100
FULL_W=350
NODE_BASE_W=250
WANT_GPUS=8
# Where the exports are written: in the inventory manager's pod, which has
# wattplane-ctl. The image has no shell to copy them out with.
EXPORTS=/tmp/wattplane-demo-days
ZONE="Australia/Brisbane"
BMC_POWER_URL=http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-days l40s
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
  echo "demo-days: FAILED: $1" >&2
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
# utc TIMESTAMP writes a Postgres timestamp as RFC 3339 in UTC.
utc() {
  "${PSQL[@]}" -Atc "SELECT to_char('$1'::timestamptz AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
}
# number LABEL LINE prints the first number on the report line that starts
# with LINE.
number() {
  sed -n "s/^$2  *\([0-9][0-9.]*\).*/\1/p" "${OUT}/$1.txt" | head -1
}

# run LABEL SETTING... replays the three days once with the settings given,
# and exports the run under LABEL. It leaves the run's span in Postgres's
# real time in RUN_SINCE and RUN_UNTIL.
RUN_SINCE=""
RUN_UNTIL=""
run() {
  local label="$1" restarted since end done_ until exported
  shift
  echo
  echo "== Run ${label}: $*"
  "${CTL[@]}" set "$@" >/dev/null
  # Two ticks, so that the controller has read the settings before the
  # run starts.
  sleep 5

  restarted=$("${PSQL[@]}" -Atc "SELECT now()")
  sim_config "${DAYS_CONFIG}"
  # A simulator already on this config is not restarted by the patch.
  "${KCTL[@]}" -n wattplane rollout restart deployment/wattplane-sim >/dev/null
  "${KCTL[@]}" -n wattplane rollout status deployment/wattplane-sim --timeout 3m >/dev/null

  # The run is counted from the controller's first good reading of the new
  # run: one taken after the restart, in the first hour from 14:00, where
  # the site's clock went back. The simulator of the run before keeps
  # answering until the new one is ready, and its clock is days on.
  since=""
  for _ in $(seq 1 60); do
    since=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM (
        SELECT id, recorded_at, site_time, lag(site_time) OVER (ORDER BY id) AS before
        FROM supply_readings WHERE error IS NULL AND site_time IS NOT NULL) r
      WHERE recorded_at > '${restarted}'
        AND (site_time AT TIME ZONE '${ZONE}')::time BETWEEN '14:00' AND '15:00'
        AND (before IS NULL OR site_time < before)
      ORDER BY id LIMIT 1")
    [[ -n "${since}" ]] && break
    sleep 2
  done
  [[ -n "${since}" ]] || fail "${label}: the site controller has no good reading of the restarted run after two minutes"
  end=$("${PSQL[@]}" -Atc "SELECT site_time + interval '${HOURS} hours' FROM supply_readings
    WHERE recorded_at >= '${since}' AND error IS NULL AND site_time IS NOT NULL ORDER BY id LIMIT 1")
  echo "demo-days: ${label}: started; waiting for ${HOURS} site hours, until $("${PSQL[@]}" -Atc "SELECT to_char('${end}'::timestamptz AT TIME ZONE '${ZONE}', 'HH24:MI \"on\" YYYY-MM-DD')") at the site, $((HOURS * 10 / 24)) minutes from now"

  done_=""
  for i in $(seq 1 $((DAYS * 150))); do
    done_=$("${PSQL[@]}" -Atc "SELECT max(site_time) >= '${end}' FROM supply_readings
      WHERE recorded_at >= '${since}' AND error IS NULL" 2>/dev/null || true)
    [[ "${done_}" == t ]] && break
    # A line every three site hours or so.
    if ((i % 16 == 0)); then
      "${PSQL[@]}" -Atc "SELECT 'demo-days: ${label}: ' || to_char(r.site_time AT TIME ZONE '${ZONE}', 'DD HH24:MI') || ' at the site, sun '
          || r.pv_mw / 1000 || ' W, charge ' || round(r.min_soc_pct::numeric, 1) || '%, load ' || r.load_mw / 1000 || ' W, budget '
          || coalesce((r.budget_mw / 1000)::text, '-') || ' W ' || coalesce(r.budget_rule, '')
          || CASE WHEN r.load_mw = 0 AND i.battery_state = 2 THEN ', DARK' ELSE '' END
        FROM supply_readings r LEFT JOIN inverter_readings i ON i.supply_reading_id = r.id
        WHERE r.error IS NULL ORDER BY r.id DESC LIMIT 1" 2>/dev/null || true
    fi
    sleep 5
  done
  [[ "${done_}" == t ]] || fail "${label}: the replay did not cover ${HOURS} site hours in $((DAYS * 150 * 5 / 60)) minutes"

  # Both runs are exported over the same span: it ends at the first good
  # reading at or after the site hours, not at whenever the export ran.
  until=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM supply_readings
    WHERE recorded_at >= '${since}' AND error IS NULL AND site_time >= '${end}' ORDER BY id LIMIT 1")
  [[ -n "${until}" ]] || fail "${label}: no good reading at or after the end of the run"
  exported=$("${CTL[@]}" export -from "$(utc "${since}")" -to "$(utc "${until}")" -label "${label}" \
    -sim-url http://wattplane-sim.wattplane:8020 -out "${EXPORTS}/${label}") || fail "${label}: wattplane-ctl export failed"
  echo "demo-days: ${exported}"
  RUN_SINCE="${since}"
  RUN_UNTIL="${until}"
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
"${KCTL[@]}" -n wattplane get configmap wattplane-sim -o "jsonpath={.data.demo-days\.yaml}" | grep -q day_scale_pct \
  || fail "the cluster is from before make demo-days: its simulator has no ${DAYS_CONFIG}. Run make kind-up again"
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

mkdir -p "${OUT}"

# The highest fixed limit that keeps this site up through the three days,
# from the simulator's model of them: no run is needed to find it.
level=$("${KCTL[@]}" -n wattplane exec deployment/wattplane-sim -- /usr/local/bin/wattplane-sim \
  "-config=/etc/wattplane/config/${DAYS_CONFIG}" -best-hold -gpus "${WANT_GPUS}" -base-w "$((2 * NODE_BASE_W))" \
  -min-w "${MIN_W}" -max-w "${FULL_W}" -margin-pct "${MARGIN_PCT}" -days "${DAYS}") \
  || fail "wattplane-sim -best-hold found no fixed limit that keeps the site up for ${DAYS} days"
[[ "${level}" =~ ^[0-9]+$ ]] || fail "wattplane-sim -best-hold printed \"${level}\", not a limit in watts"
echo "demo-days: the highest fixed limit that keeps the site up through the ${DAYS} days, with the charge ${MARGIN_PCT} points or more above the reserve, is ${level} W for each GPU"

run ready "controller.battery_until=${UNTIL}" "controller.ready_by=${READY}" controller.hold_limit=
read -r lowest_ready reserve_ready above_ready < <("${PSQL[@]}" -AtF' ' -c "SELECT round(min(min_soc_pct)::numeric, 2),
    round(max(max_reserve_pct)::numeric, 2), min(min_soc_pct) > max(max_reserve_pct)
  FROM supply_readings WHERE recorded_at >= '${RUN_SINCE}' AND recorded_at <= '${RUN_UNTIL}' AND error IS NULL")
read -r saving needs < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*) FILTER (WHERE budget_rule = 'night_saving'), count(night_need_wh)
  FROM supply_readings WHERE recorded_at >= '${RUN_SINCE}' AND recorded_at <= '${RUN_UNTIL}' AND error IS NULL")
run unready "controller.battery_until=${UNTIL}" controller.ready_by= controller.hold_limit=

echo
echo "== The settings are removed and the scenarios are back"
restore

echo "== The reports"
"${CTL[@]}" report -html - "${EXPORTS}/ready" "${EXPORTS}/unready" >"${OUT}/report.html" \
  || fail "wattplane-ctl report -html failed"
grep -q '</html>' "${OUT}/report.html" || fail "${OUT}/report.html is not a whole page"
for label in ready unready; do
  "${CTL[@]}" report "${EXPORTS}/${label}" >"${OUT}/${label}.txt" || fail "wattplane-ctl report ${label} failed"
  echo
  cat "${OUT}/${label}.txt"
done
echo

verdict=0
check() {
  if [[ "$("${PSQL[@]}" -Atc "SELECT $2")" == t ]]; then
    echo "demo-days: OK: $1"
  else
    echo "demo-days: NOT AS EXPECTED: $1" >&2
    verdict=1
  fi
}
dark_ready=$(number ready "dark time, site hours")
dark_unready=$(number unready "dark time, site hours")
over_ready=$(number ready "readings over budget")
kwh_ready=$(number ready "GPU energy delivered, kWh")
kwh_unready=$(number unready "GPU energy delivered, kWh")
# A held limit with no dark time delivers the limit to every GPU for every
# hour.
kwh_fixed=$("${PSQL[@]}" -Atc "SELECT round(${level} * ${WANT_GPUS} * ${HOURS} / 1000.0, 2)")
check "ready: no dark time in ${HOURS} site hours (${dark_ready} site hours)" "${dark_ready:-1} = 0"
check "ready: no reading over its budget (${over_ready} readings)" "${over_ready:-1} = 0"
check "ready: the lowest charge, ${lowest_ready}%, is above the reserve of ${reserve_ready}%" "'${above_ready}' = 't'"
check "ready: the rule for the day was at work: ${saving} readings under night_saving, ${needs} with a night need" \
  "${saving:-0} > 0 AND ${needs:-0} > 0"
check "unready, with no controller.ready_by: dark for ${dark_unready} site hours" "${dark_unready:-0} > 0"
check "over the ${DAYS} days, ready delivered more GPU energy than every GPU held at ${level} W, the best fixed limit, would have: ${kwh_ready} kWh against ${kwh_fixed} kWh" \
  "${kwh_fixed:-0} < ${kwh_ready:-0}"
echo "demo-days: GPU energy delivered: ready ${kwh_ready} kWh, unready ${kwh_unready} kWh, the best fixed limit ${kwh_fixed} kWh (calculated)"
echo "demo-days: the report is ${OUT}/report.html; the exports are in the inventory manager's pod under ${EXPORTS}"
exit "${verdict}"
