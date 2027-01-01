#!/usr/bin/env bash
# Idle GPUs give up their power, in one command: make demo-usage.
#
# The other demos keep every GPU busy, so they cannot show what a GPU that
# does no work costs the others. This runs the mixed workloads
# (deploy/kind/demo-workloads-mixed.yaml, their use changed through the
# site's day by hack/demo/usage.sh) and replays three recorded days, "Three
# typical days", from 14:00, twice, 72 site hours each, 30 minutes of real
# time:
#
#   off    controller.idle_release off: a GPU keeps its class's share of
#          the power whether it works or not
#   on     controller.idle_release on: a GPU that has done no work for 30
#          site minutes goes to its lowest limit, and working GPUs get the
#          power it held
#
# Everything else is the same in both. It writes a report that sets the two
# side by side, and checks:
#
#   both   no reading over its budget
#   on     the GPU of the pod "reserved", which never works, sits at the
#          lowest limit from its release to the end of the run, and so
#          does the GPU with no pod
#   on     working GPUs got more energy than with it off. No number is
#          asked of the gain
#   both   "reserved" is listed with about 72 idle GPU-hours, less the
#          hours the site was dark
#
# An idle GPU draws its idle power whatever its limit, so releasing it
# saves no energy on that GPU. The gain is more work from the same site
# power.
#
# Then it removes the settings, puts the scenarios back and runs the
# all-busy workloads again. Brings the cluster up if it is not. A little
# over an hour. Needs docker, kind, kubectl and helm.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
OUT="${WATTPLANE_DEMO_OUT:-out/demo-usage}"
# The three recorded days, a file in the simulator's image, and the site
# seconds for each real second: a day in ten minutes.
TRACE=aemo-solar-2020-03-18-3-days-recorded.csv
TRACE_DATE=2020-03-18
SPEED=144
DAYS=3
HOURS=$((DAYS * 24))
# The run's controller.battery_until and controller.ready_by, by the rule
# of hack/demo/day.sh on the trace's first day: its sun first carries the
# fleet's full draw of 3,300 W, 33% of the array, at 07:28 and last at
# 16:39.
UNTIL="07:30"
READY="14:30"
# How long a GPU does no work before it is released, in site minutes. The
# setting counts real time, so it is stored at the replay's speed.
IDLE_SITE_MINUTES=30
# The GPUs' lowest limit, and what every server draws without its GPUs.
MIN_W=100
NODE_BASE_W=250
WANT_GPUS=8
# Where the exports are written: in the inventory manager's pod, which has
# wattplane-ctl. The image has no shell to copy them out with.
EXPORTS=/tmp/wattplane-demo-usage
ZONE="Australia/Brisbane"
BMC_POWER_URL=http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-usage l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
CTL=("${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- /usr/local/bin/wattplane-ctl)
SIM=/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy
WORK=$(mktemp -d)
USAGE_PID=""

state() {
  "${KCTL[@]}" get --raw "${SIM}/state"
}
# post PATH BODY prints the simulator's answer to a POST of a JSON body.
post() {
  printf '%s' "$2" >"${WORK}/body.json"
  "${KCTL[@]}" create --raw "${SIM}$1" -f "${WORK}/body.json"
}
# restore leaves the cluster as make kind-check left it.
restore() {
  RESTORED=1
  if [[ -n "${USAGE_PID}" ]]; then
    kill "${USAGE_PID}" 2>/dev/null || true
    wait "${USAGE_PID}" 2>/dev/null || true
    USAGE_PID=""
  fi
  post /replay/stop '{}' >/dev/null 2>&1 || true
  "${CTL[@]}" set controller.battery_until= controller.ready_by= controller.hold_limit= \
    controller.idle_release= controller.idle_after= >/dev/null || true
  hack/demo/usage.sh busy || true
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
  rm -rf "${WORK}"
  exit "${status}"
}
trap on_exit EXIT
fail() {
  echo "demo-usage: FAILED: $1" >&2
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
# idle_kwh LABEL prints what the GPUs drew while idle, from the report's
# line of idle GPU-hours.
idle_kwh() {
  sed -n 's/^idle GPU-hours  *[0-9.]*  *the GPUs drew \([0-9.]*\) kWh.*/\1/p' "${OUT}/$1.txt" | head -1
}
# idle_hours LABEL WORKLOAD prints the workload's idle GPU-hours: the last
# number of its row in the report's list.
idle_hours() {
  awk -v w="$2" '$1 == w { print $NF; exit }' "${OUT}/$1.txt"
}
# calc EXPRESSION prints a number worked out by Postgres, to two places.
calc() {
  "${PSQL[@]}" -Atc "SELECT round(($1)::numeric, 2)"
}

# run LABEL SETTING... replays the three days once with the settings given,
# and exports the run under LABEL. It leaves the run's span in Postgres's
# real time in RUN_SINCE and RUN_UNTIL, and in RUN_SET the time just
# before its settings were stored: the controller may act on a setting in
# the seconds before the run's first reading.
RUN_SET=""
RUN_SINCE=""
RUN_UNTIL=""
run() {
  local label="$1" started answer since end done_ until exported
  shift
  echo
  echo "== Run ${label}: $*"
  RUN_SET=$("${PSQL[@]}" -Atc "SELECT now()")
  "${CTL[@]}" set "$@" >/dev/null
  # Two ticks, so that the controller has read the settings before the
  # run starts.
  sleep 5

  started=$("${PSQL[@]}" -Atc "SELECT now()")
  answer=$(post /replay "{\"trace\": \"${TRACE}\", \"speed\": ${SPEED}}") || fail "${label}: POST /replay failed"
  grep -q '"running": *true' <<<"${answer}" || fail "${label}: POST /replay did not answer with a running replay: ${answer}"

  # The run is counted from the controller's first good reading of it:
  # one taken after the start, with a site time of the trace's days.
  since=""
  for _ in $(seq 1 60); do
    since=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM supply_readings
      WHERE recorded_at > '${started}' AND error IS NULL AND site_time IS NOT NULL
        AND (site_time AT TIME ZONE '${ZONE}')::date = '${TRACE_DATE}'
      ORDER BY id LIMIT 1")
    [[ -n "${since}" ]] && break
    sleep 2
  done
  [[ -n "${since}" ]] || fail "${label}: the site controller has no good reading of the run after two minutes"
  end=$("${PSQL[@]}" -Atc "SELECT site_time + interval '${HOURS} hours' FROM supply_readings
    WHERE recorded_at >= '${since}' AND error IS NULL AND site_time IS NOT NULL ORDER BY id LIMIT 1")
  echo "demo-usage: ${label}: started; waiting for ${HOURS} site hours, $((HOURS * 3600 / SPEED / 60)) minutes from now"

  done_=""
  for i in $(seq 1 $((DAYS * 150))); do
    done_=$("${PSQL[@]}" -Atc "SELECT max(site_time) >= '${end}' FROM supply_readings
      WHERE recorded_at >= '${since}' AND error IS NULL" 2>/dev/null || true)
    [[ "${done_}" == t ]] && break
    # A line every three site hours or so.
    if ((i % 16 == 0)); then
      "${PSQL[@]}" -Atc "SELECT 'demo-usage: ${label}: ' || to_char(r.site_time AT TIME ZONE '${ZONE}', 'DD HH24:MI') || ' at the site, sun '
          || r.pv_mw / 1000 || ' W, charge ' || round(r.min_soc_pct::numeric, 1) || '%, load ' || r.load_mw / 1000 || ' W, budget '
          || coalesce((r.budget_mw / 1000)::text, '-') || ' W ' || coalesce(r.budget_rule, '') || ', limits '
          || (SELECT string_agg((enforced_limit_mw / 1000)::text, ' ' ORDER BY uuid) FROM gpus WHERE removed_at IS NULL)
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
  echo "demo-usage: ${exported}"
  post /replay/stop '{}' >/dev/null || fail "${label}: POST /replay/stop failed"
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
# The whole answer is read before it is searched: grep -q stops reading at
# the first match, and kubectl then fails on a closed pipe.
traces=$("${KCTL[@]}" get --raw "${SIM}/traces") || fail "the simulator does not answer GET /traces"
grep -q "${TRACE}" <<<"${traces}" \
  || fail "the cluster is from before make demo-usage: its simulator has no ${TRACE}. Run make kind-up again"
[[ "$(state | sed -n 's/^ *"running": \([a-z]*\),\{0,1\}$/\1/p')" == false ]] \
  || fail "a replay is running. Stop it before make demo-usage"
# The controller's tick, in seconds. A GPU is not released in less than two
# of them, however fast the replay.
POLL_S=$("${KCTL[@]}" -n wattplane get configmap wattplane-controller -o 'jsonpath={.data.controller\.yaml}' \
  | sed -n 's/^ *poll_interval: *\([0-9.]*\)s.*/\1/p' | head -1)
POLL_S="${POLL_S:-2}"
IDLE_AFTER="$(awk -v m="${IDLE_SITE_MINUTES}" -v s="${SPEED}" -v p="${POLL_S}" \
  'BEGIN { a = m * 60 / s; if (a < 2 * p) a = 2 * p; printf "%.1fs", a }')"

ARMED=1
echo "== The workloads: seven mixed pods, one GPU with none, their use following the site's day"
hack/demo/usage.sh mixed || fail "the mixed workloads did not start"
hack/demo/usage.sh run >"${WORK}/usage.log" 2>&1 &
USAGE_PID=$!

echo "== Every server's BMC reports ${NODE_BASE_W} W"
for pod in $("${KCTL[@]}" -n wattplane get pods -l app=wattplane-node-agent -o name); do
  "${KCTL[@]}" -n wattplane exec "${pod}" -c redfish-mock -- \
    curl -fsS -o /dev/null -X PATCH -H 'Content-Type: application/json' \
    -d "{\"PowerWatts\": {\"Reading\": ${NODE_BASE_W}}}" "${BMC_POWER_URL}" \
    || fail "could not set the mock BMC of ${pod}"
done
wait_for "the nodes' base power is not ${NODE_BASE_W} W" \
  "SELECT count(*) = 2 AND bool_and(base_power_mw = ${NODE_BASE_W} * 1000) FROM nodes"
wait_for "the GPUs do not report the mixed pods: seven with a pod, four of them firm, and one with none" \
  "SELECT count(*) = ${WANT_GPUS} AND count(*) FILTER (WHERE coalesce(pod_name, '') <> '') = 7 AND count(*) FILTER (WHERE workload_class = 1) = 4
   FROM gpus WHERE removed_at IS NULL AND sampled_at > now() - interval '10 seconds'"

mkdir -p "${OUT}"

same=("controller.battery_until=${UNTIL}" "controller.ready_by=${READY}" controller.hold_limit=
  "controller.idle_after=${IDLE_AFTER}")
run off "${same[@]}" controller.idle_release=off
OFF_SINCE="${RUN_SINCE}"
OFF_UNTIL="${RUN_UNTIL}"
run on "${same[@]}" controller.idle_release=on
ON_SET="${RUN_SET}"
ON_SINCE="${RUN_SINCE}"
ON_UNTIL="${RUN_UNTIL}"

# What the GPUs that gave up their power enforced afterwards, read before
# anything is put back. "reserved" never works and one GPU has no pod: each
# is released once, and from ten seconds after that, time for the limit to
# reach the GPU, to the end of the run it enforces its lowest limit.
released_sql() {
  cat <<SQL
WITH rel AS (
  SELECT gpu_uuid, min(decided_at) AS at FROM decisions
  WHERE reason = 'idle_release' AND decided_at >= '$1' AND decided_at <= '$2' GROUP BY gpu_uuid)
SELECT count(DISTINCT s.gpu_uuid),
       count(*) FILTER (WHERE s.enforced_limit_mw <> ${MIN_W} * 1000)
FROM gpu_samples s JOIN rel ON rel.gpu_uuid = s.gpu_uuid
WHERE s.recorded_at > rel.at + interval '10 seconds' AND s.recorded_at <= '$2'
  AND coalesce(s.pod_name, '') IN ('reserved', '')
SQL
}
read -r held_gpus held_off_lowest < <("${PSQL[@]}" -AtF' ' -c "$(released_sql "${ON_SET}" "${ON_UNTIL}")")
released_off=$("${PSQL[@]}" -Atc "SELECT count(*) FROM decisions
  WHERE reason IN ('idle_release', 'idle_wake') AND decided_at >= '${OFF_SINCE}' AND decided_at <= '${OFF_UNTIL}'")
released_on=$("${PSQL[@]}" -Atc "SELECT count(*) FROM decisions
  WHERE reason = 'idle_release' AND decided_at >= '${ON_SINCE}' AND decided_at <= '${ON_UNTIL}'")

echo
echo "== The settings are removed, the scenarios are back and every GPU is busy again"
restore

echo "== The reports"
"${CTL[@]}" report -html - "${EXPORTS}/off" "${EXPORTS}/on" >"${OUT}/report.html" \
  || fail "wattplane-ctl report -html failed"
grep -q '</html>' "${OUT}/report.html" || fail "${OUT}/report.html is not a whole page"
for label in off on; do
  "${CTL[@]}" report "${EXPORTS}/${label}" >"${OUT}/${label}.txt" || fail "wattplane-ctl report ${label} failed"
  echo
  cat "${OUT}/${label}.txt"
done
echo

declare -A kwh idle_e working idle_h dark over reserved
for label in off on; do
  kwh[${label}]=$(number "${label}" "GPU energy delivered, kWh")
  idle_e[${label}]=$(idle_kwh "${label}")
  idle_h[${label}]=$(number "${label}" "idle GPU-hours")
  dark[${label}]=$(number "${label}" "dark time, site hours")
  over[${label}]=$(number "${label}" "readings over budget")
  reserved[${label}]=$(idle_hours "${label}" demo/reserved)
  [[ -n "${kwh[${label}]}" && -n "${idle_e[${label}]}" && -n "${idle_h[${label}]}" && -n "${dark[${label}]}" \
    && -n "${over[${label}]}" && -n "${reserved[${label}]}" ]] \
    || fail "${OUT}/${label}.txt lacks a number of the comparison"
  # What the working GPUs got: all GPU energy less what GPUs drew while
  # idle.
  working[${label}]=$(calc "${kwh[${label}]} - ${idle_e[${label}]}")
done
wake=$(number on "longest wake, site minutes")
gain=$(calc "(${working[on]} / nullif(${working[off]}, 0) - 1) * 100")

# The report that sets the two runs side by side.
{
  echo "make demo-usage: ${TRACE}, ${HOURS} site hours from 14:00, mixed workloads"
  echo
  printf '%-44s %12s %12s\n' "" "release off" "release on"
  printf '%-44s %12s %12s\n' "energy to working GPUs, kWh" "${working[off]}" "${working[on]}"
  printf '%-44s %12s %12s\n' "energy GPUs drew while idle, kWh" "${idle_e[off]}" "${idle_e[on]}"
  printf '%-44s %12s %12s\n' "GPU energy delivered, kWh" "${kwh[off]}" "${kwh[on]}"
  printf '%-44s %12s %12s\n' "idle GPU-hours" "${idle_h[off]}" "${idle_h[on]}"
  printf '%-44s %12s %12s\n' "hours without power" "${dark[off]}" "${dark[on]}"
  printf '%-44s %12s %12s\n' "readings over budget" "${over[off]}" "${over[on]}"
  printf '%-44s %12s %12s\n' "longest wake, site minutes" "-" "${wake:--}"
  echo
  echo "Working GPUs got ${gain}% more energy with release on."
  echo "An idle GPU draws its idle power whatever its limit: releasing it saves no"
  echo "energy on that GPU. The gain is the power it held, handed to working GPUs."
  echo "The longest wake is the longest time a released GPU took from its first"
  echo "work to the limit it was raised to, its class's share at that moment."
  for label in off on; do
    echo
    echo "Idle GPU-hours by workload, release ${label}:"
    sed -n '/^energy by workload/,/^idle GPU-hours/p' "${OUT}/${label}.txt" | awk 'NR > 1 && !/^idle GPU-hours/ { printf "  %-28s %8s\n", $1 == "no" ? "no workload" : $1, $NF }'
  done
} >"${OUT}/usage.txt"
cat "${OUT}/usage.txt"
echo

verdict=0
check() {
  if [[ "$("${PSQL[@]}" -Atc "SELECT $2")" == t ]]; then
    echo "demo-usage: OK: $1"
  else
    echo "demo-usage: NOT AS EXPECTED: $1" >&2
    verdict=1
  fi
}
for label in off on; do
  check "${label}: no reading over its budget (${over[${label}]} readings)" "${over[${label}]:-1} = 0"
  check "${label}: reserved is idle for ${reserved[${label}]} GPU-hours, about the ${HOURS} site hours less the ${dark[${label}]} dark ones" \
    "abs(${reserved[${label}]:-0} - (${HOURS} - ${dark[${label}]:-0})) <= 1.5"
done
check "off: no GPU was released or woken (${released_off} such decisions)" "${released_off:-1} = 0"
check "on: GPUs were released (${released_on} times)" "${released_on:-0} > 0"
check "on: reserved's GPU and the GPU with no pod, ${held_gpus} GPUs, sat at ${MIN_W} W from their release to the end (${held_off_lowest} samples at another limit)" \
  "${held_gpus:-0} = 2 AND ${held_off_lowest:-1} = 0"
check "on: working GPUs got more energy than with release off: ${working[on]} kWh against ${working[off]} kWh" \
  "${working[on]:-0} > ${working[off]:-0}"
echo "demo-usage: the comparison is ${OUT}/usage.txt and the report ${OUT}/report.html; the exports are in the inventory manager's pod under ${EXPORTS}"
exit "${verdict}"
