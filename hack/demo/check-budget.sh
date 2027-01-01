#!/usr/bin/env bash
# A power budget from outside, in one command: make demo-budget.
#
# The other demos let WattPlane work its budget out from the site's own
# supply. Here a system outside WattPlane hands it one: "compute may use
# 2,000 W until 14:00". This replays the recorded day once for 24 site hours
# from 10:00, ten minutes of real time, with every GPU busy and the battery
# paced as hack/demo/day.sh sets it, and at 11:00 on the site's clock sets a
# budget of 2,000 W that ends at 14:00, as "wattplane-ctl budget set" does
# for any system. What the fleet draws at full power and at its lowest is
# read from the fleet, not written here. It checks:
#
#   1  within 15 seconds of real time of the budget's receipt, base power
#      plus the limits the GPUs enforce is at or under the budget
#   2  no reading taken while it was in force is over it
#   3  flexible GPUs are at their lowest limit before any firm GPU is
#      lowered, and no firm GPU is lower than a flexible one
#   4  the decisions carry the reason outside_budget, and the readings the
#      budget's id
#   5  after 14:00 the limits rise again, and the reasons are the site's own
#   6  "wattplane-ctl budget status" says the budget is met, and how long
#      that took
#
# Then, with the site held at 11:00, when the sun carries every GPU:
#
#   7  a budget of 500 W, below the fleet's lowest draw, puts every GPU at
#      its lowest limit; the status says it is below the lowest, and nothing
#      is switched off
#   8  with controller.outside_budget_required on and no budget, every GPU
#      goes to the safe limit with the reason outside_budget_missing, and a
#      budget raises them again
#   9  with every GPU held at its highest limit (controller.hold_limit), a
#      budget of 2,000 W sets the hold aside: compute is limited to 2,000 W
#      or less, and when the budget ends the GPUs are back at the held limit
#  10  a call with no token, and one with the agents' token, are refused
#
# Then it removes the settings, ends the budget and puts the scenarios back.
# Brings the cluster up if it is not. About 15 minutes. Needs docker, kind,
# kubectl and helm.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
OUT="${WATTPLANE_DEMO_OUT:-out/demo-budget}"
# The recorded day, a file in the simulator's image, its controller.battery_until
# and controller.ready_by from the one place that names them, and the site
# seconds for each real second: a day in ten minutes.
# shellcheck source=hack/demo/day.sh
source hack/demo/day.sh
TRACE=aemo-solar-2019-09-07.csv
TRACE_DATE=2019-09-07
SPEED=144
HOURS=24
START="10:00"
# The budget from outside: its watts, and the site hours it is in force.
BUDGET_W=2000
BUDGET_FROM="11:00"
BUDGET_TO="14:00"
# The longest the fleet may take to be under the budget, in real seconds.
MEET_WITHIN_S=15
# A budget below the fleet's lowest draw.
BELOW_W=500
# What every server draws without its GPUs.
NODE_BASE_W=250
WANT_GPUS=8
# Where the export is written: in the inventory manager's pod, which has
# wattplane-ctl. The image has no shell to copy it out with.
EXPORTS=/tmp/wattplane-demo-budget
ZONE="Australia/Brisbane"
BMC_POWER_URL=http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-budget l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
# wattplane-ctl in the inventory manager's pod has the budget token: the
# pod's $WATTPLANE_BUDGET_TOKEN.
CTL=("${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- /usr/local/bin/wattplane-ctl)
SIM=/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy
WORK=$(mktemp -d)

state() {
  "${KCTL[@]}" get --raw "${SIM}/state"
}
field() {
  sed -n "s/^ *\"$1\": \"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}\$/\1/p"
}
# post PATH BODY prints the simulator's answer to a POST of a JSON body.
post() {
  printf '%s' "$2" >"${WORK}/body.json"
  "${KCTL[@]}" create --raw "${SIM}$1" -f "${WORK}/body.json"
}
# sql QUERY prints one answer of Postgres, its columns apart by a space.
sql() {
  "${PSQL[@]}" -AtF' ' -c "$1"
}
# restore leaves the cluster as make kind-check left it.
restore() {
  RESTORED=1
  "${CTL[@]}" budget clear >/dev/null 2>&1 || true
  post /replay/stop '{}' >/dev/null 2>&1 || true
  "${CTL[@]}" set controller.battery_until= controller.ready_by= controller.hold_limit= \
    controller.outside_budget_required= >/dev/null || true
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
  echo "demo-budget: FAILED: $1" >&2
  state >&2 || true
  "${CTL[@]}" budget status >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-sim --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  restore
  exit 1
}
# wait_for SECONDS WHAT SQL waits up to SECONDS for SQL to give "t".
wait_for() {
  local got=""
  for _ in $(seq 1 "$1"); do
    got=$("${PSQL[@]}" -Atc "$3" 2>/dev/null || true)
    [[ "${got}" == t ]] && return 0
    sleep 1
  done
  fail "$2"
}
# utc TIMESTAMP writes a Postgres timestamp as RFC 3339 in UTC.
utc() {
  "${PSQL[@]}" -Atc "SELECT to_char('$1'::timestamptz AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
}
# seconds HH:MM prints a time of day as seconds since midnight.
seconds() {
  echo $((10#${1%%:*} * 3600 + 10#${1##*:} * 60))
}
# site_seconds prints the replayed site's time of day, in seconds since
# midnight on the site's clock. Nothing if no replay runs.
site_seconds() {
  local at
  at=$(state | field site_time)
  [[ -n "${at}" ]] || return 0
  "${PSQL[@]}" -Atc "SELECT extract(epoch FROM ('${at}'::timestamptz AT TIME ZONE '${ZONE}')::time)::int"
}
# limited_w prints what compute is limited to now: base power plus the
# limits the GPUs enforce, in watts.
LIMITED_SQL="(SELECT coalesce(sum(base_power_mw), 0) FROM nodes) + (SELECT coalesce(sum(enforced_limit_mw), 0) FROM gpus WHERE removed_at IS NULL)"
limited_w() {
  sql "SELECT ((${LIMITED_SQL}) / 1000)::bigint"
}
# first_reading STARTED prints when the controller's first good reading of
# the replay started at STARTED was stored.
first_reading() {
  local since=""
  for _ in $(seq 1 60); do
    since=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM supply_readings
      WHERE recorded_at > '$1' AND error IS NULL AND site_time IS NOT NULL
        AND (site_time AT TIME ZONE '${ZONE}')::date = '${TRACE_DATE}'
      ORDER BY id LIMIT 1")
    [[ -n "${since}" ]] && break
    sleep 2
  done
  echo "${since}"
}

verdict=0
# check WHAT SQL says OK if SQL gives "t".
check() {
  if [[ "$("${PSQL[@]}" -Atc "SELECT $2")" == t ]]; then
    echo "demo-budget: OK: $1"
  else
    echo "demo-budget: NOT AS EXPECTED: $1" >&2
    verdict=1
  fi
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
  || fail "the cluster's simulator has no ${TRACE}. Run make kind-up again"
"${CTL[@]}" budget status >/dev/null 2>&1 \
  || fail "the cluster is from before make demo-budget: its inventory manager takes no budget. Run make kind-up again"
[[ "$(state | sed -n 's/^ *"running": \([a-z]*\),\{0,1\}$/\1/p')" == false ]] \
  || fail "a replay is running. Stop it before make demo-budget"

ARMED=1
echo "== The workloads: every GPU busy"
hack/demo/usage.sh busy || fail "the all-busy workloads did not start"

echo "== Every server's BMC reports ${NODE_BASE_W} W"
for pod in $("${KCTL[@]}" -n wattplane get pods -l app=wattplane-node-agent -o name); do
  "${KCTL[@]}" -n wattplane exec "${pod}" -c redfish-mock -- \
    curl -fsS -o /dev/null -X PATCH -H 'Content-Type: application/json' \
    -d "{\"PowerWatts\": {\"Reading\": ${NODE_BASE_W}}}" "${BMC_POWER_URL}" \
    || fail "could not set the mock BMC of ${pod}"
done
wait_for 120 "the nodes' base power is not ${NODE_BASE_W} W" \
  "SELECT count(*) = 2 AND bool_and(base_power_mw = ${NODE_BASE_W} * 1000) FROM nodes"
wait_for 120 "the GPUs do not report the all-busy pods: ${WANT_GPUS} GPUs, firm and flexible ones" \
  "SELECT count(*) = ${WANT_GPUS} AND count(*) FILTER (WHERE workload_class = 1) BETWEEN 1 AND ${WANT_GPUS} - 1
   FROM gpus WHERE removed_at IS NULL AND sampled_at > now() - interval '10 seconds'"

# What the fleet draws at full power and at its lowest, from the fleet.
read -r FULL_W LOWEST_W < <(sql "SELECT
  (((SELECT sum(base_power_mw) FROM nodes) + (SELECT sum(max_limit_mw) FROM gpus WHERE removed_at IS NULL)) / 1000)::bigint,
  (((SELECT sum(base_power_mw) FROM nodes) + (SELECT sum(min_limit_mw) FROM gpus WHERE removed_at IS NULL)) / 1000)::bigint")
echo "demo-budget: the fleet draws ${FULL_W} W at full power and ${LOWEST_W} W at its lowest"
[[ "${LOWEST_W}" -lt "${BUDGET_W}" && "${BUDGET_W}" -lt "${FULL_W}" ]] \
  || fail "the budget of ${BUDGET_W} W is not between the fleet's lowest draw, ${LOWEST_W} W, and its full draw, ${FULL_W} W"
[[ "${BELOW_W}" -lt "${LOWEST_W}" ]] \
  || fail "the budget of ${BELOW_W} W is not below the fleet's lowest draw, ${LOWEST_W} W"

mkdir -p "${OUT}"

echo
echo "== The run: ${TRACE} from ${START}, ${HOURS} site hours, a budget of ${BUDGET_W} W from ${BUDGET_FROM} to ${BUDGET_TO}"
"${CTL[@]}" budget clear >/dev/null || fail "wattplane-ctl budget clear failed"
"${CTL[@]}" set "controller.battery_until=${DEMO_BATTERY_UNTIL}" "controller.ready_by=${DEMO_READY_BY}" \
  controller.hold_limit= controller.outside_budget_required=off >/dev/null
# Two ticks, so that the controller has read the settings before the run
# starts.
sleep 5

started=$(sql "SELECT now()")
answer=$(post /replay "{\"trace\": \"${TRACE}\", \"speed\": ${SPEED}, \"start\": \"${START}\"}") || fail "POST /replay failed"
grep -q '"running": *true' <<<"${answer}" || fail "POST /replay did not answer with a running replay: ${answer}"
since=$(first_reading "${started}")
[[ -n "${since}" ]] || fail "the site controller has no good reading of the run after two minutes"
end=$(sql "SELECT site_time + interval '${HOURS} hours' FROM supply_readings
  WHERE recorded_at >= '${since}' AND error IS NULL AND site_time IS NOT NULL ORDER BY id LIMIT 1")

# The budget is set when the site's clock reaches its first hour, to end at
# its last: what is left of the hours, at the replay's speed.
from_s=$(seconds "${BUDGET_FROM}")
to_s=$(seconds "${BUDGET_TO}")
now_s=""
for _ in $(seq 1 180); do
  now_s=$(site_seconds)
  [[ -n "${now_s}" && "${now_s}" -ge "${from_s}" ]] && break
  sleep 1
done
[[ -n "${now_s}" && "${now_s}" -ge "${from_s}" && "${now_s}" -lt "${to_s}" ]] \
  || fail "the site's clock did not reach ${BUDGET_FROM} in three minutes"
before_w=$(limited_w)
valid_for=$(awk -v left="$((to_s - now_s))" -v speed="${SPEED}" 'BEGIN { printf "%.1fs", left / speed }')
set_out=$("${CTL[@]}" budget set "${BUDGET_W}W" --for "${valid_for}" --source demo) || fail "wattplane-ctl budget set failed"
echo "demo-budget: ${set_out}"
BUDGET_ID=$(sed -n 's/^budget \([0-9][0-9]*\):.*/\1/p' <<<"${set_out}")
[[ -n "${BUDGET_ID}" ]] || fail "wattplane-ctl budget set did not print the budget's id: ${set_out}"
echo "demo-budget: compute was limited to ${before_w} W when the budget arrived"

# 1. The inventory manager stamps the moment base power plus the limits the
# GPUs enforce was first at or under the budget.
wait_for 45 "the budget was not met in 45 seconds" \
  "SELECT first_met_at IS NOT NULL FROM outside_budgets WHERE id = ${BUDGET_ID}"
met_s=$(sql "SELECT round(extract(epoch FROM first_met_at - received_at)::numeric, 1) FROM outside_budgets WHERE id = ${BUDGET_ID}")
met_w=$(limited_w)

# 6. What the status says while the budget is in force.
status_out=$("${CTL[@]}" budget status) || fail "wattplane-ctl budget status failed"
echo "${status_out}"

# 5. After its end the limits rise again. Fifteen seconds for the next
# decisions to reach the GPUs.
echo "demo-budget: waiting for the budget to end, ${valid_for} after it was set"
wait_for 180 "the budget did not end" \
  "SELECT now() > valid_until + interval '15 seconds' FROM outside_budgets WHERE id = ${BUDGET_ID}"
after_w=$(limited_w)
read -r after_rule after_id < <(sql "SELECT coalesce(budget_rule, '-'), coalesce(outside_budget_id::text, '-') FROM supply_readings
  WHERE error IS NULL ORDER BY id DESC LIMIT 1")

echo "demo-budget: waiting for the rest of the ${HOURS} site hours, $((HOURS * 3600 / SPEED / 60)) minutes in all"
done_=""
for i in $(seq 1 200); do
  done_=$("${PSQL[@]}" -Atc "SELECT max(site_time) >= '${end}' FROM supply_readings
    WHERE recorded_at >= '${since}' AND error IS NULL" 2>/dev/null || true)
  [[ "${done_}" == t ]] && break
  # A line every three site hours or so.
  if ((i % 16 == 0)); then
    "${PSQL[@]}" -Atc "SELECT 'demo-budget: ' || to_char(r.site_time AT TIME ZONE '${ZONE}', 'DD HH24:MI') || ' at the site, sun '
        || r.pv_mw / 1000 || ' W, charge ' || round(r.min_soc_pct::numeric, 1) || '%, load ' || r.load_mw / 1000 || ' W, budget '
        || coalesce((r.budget_mw / 1000)::text, '-') || ' W ' || coalesce(r.budget_rule, '') || ', limits '
        || (SELECT string_agg((enforced_limit_mw / 1000)::text, ' ' ORDER BY uuid) FROM gpus WHERE removed_at IS NULL)
      FROM supply_readings r WHERE r.error IS NULL ORDER BY r.id DESC LIMIT 1" 2>/dev/null || true
  fi
  sleep 5
done
[[ "${done_}" == t ]] || fail "the replay did not cover ${HOURS} site hours in 17 minutes"
until=$(sql "SELECT recorded_at FROM supply_readings
  WHERE recorded_at >= '${since}' AND error IS NULL AND site_time >= '${end}' ORDER BY id LIMIT 1")
[[ -n "${until}" ]] || fail "no good reading at or after the end of the run"
exported=$("${CTL[@]}" export -from "$(utc "${since}")" -to "$(utc "${until}")" -label budget \
  -sim-url http://wattplane-sim.wattplane:8020 -out "${EXPORTS}/budget") || fail "wattplane-ctl export failed"
echo "demo-budget: ${exported}"
post /replay/stop '{}' >/dev/null || fail "POST /replay/stop failed"

echo "== The report"
"${CTL[@]}" report -html - "${EXPORTS}/budget" >"${OUT}/report.html" || fail "wattplane-ctl report -html failed"
grep -q '</html>' "${OUT}/report.html" || fail "${OUT}/report.html is not a whole page"
"${CTL[@]}" report "${EXPORTS}/budget" >"${OUT}/budget.txt" || fail "wattplane-ctl report failed"
cat "${OUT}/budget.txt"
echo
# The budget's row of the report: "N of M" readings over it.
read -r over readings < <(sed -n "s/^  *${BUDGET_ID} (demo)  .*  \([0-9][0-9]*\) of \([0-9][0-9]*\)  .*/\1 \2/p" "${OUT}/budget.txt" | head -1)

# What the rows say of the hours the budget was in force, from the moment
# it was met to its end: the samples of each class against the GPUs' own
# lowest and highest limits.
WINDOW="s.recorded_at >= b.first_met_at AND s.recorded_at <= b.valid_until"
read -r firm_lowered flexible_off_lowest lowest_firm highest_flexible highest_total < <(sql "
  WITH w AS (
    SELECT s.gpu_uuid, s.enforced_limit_mw, g.min_limit_mw, g.max_limit_mw, coalesce(s.workload_class, 0) = 1 AS firm
    FROM gpu_samples s JOIN gpus g ON g.uuid = s.gpu_uuid, outside_budgets b
    WHERE b.id = ${BUDGET_ID} AND ${WINDOW})
  SELECT count(*) FILTER (WHERE firm AND enforced_limit_mw < max_limit_mw),
         count(*) FILTER (WHERE NOT firm AND enforced_limit_mw <> min_limit_mw),
         coalesce(min(enforced_limit_mw) FILTER (WHERE firm), 0) / 1000,
         coalesce(max(enforced_limit_mw) FILTER (WHERE NOT firm), 0) / 1000,
         (((SELECT sum(base_power_mw) FROM nodes)
           + (SELECT coalesce(sum(m), 0) FROM (SELECT max(enforced_limit_mw) AS m FROM w GROUP BY gpu_uuid) x)) / 1000)::bigint
  FROM w")
read -r tagged tagged_outside plan_over < <(sql "SELECT count(*), count(*) FILTER (WHERE budget_rule = 'outside'),
    count(*) FILTER (WHERE budget_mw > outside_budget_mw)
  FROM supply_readings WHERE outside_budget_id = ${BUDGET_ID} AND error IS NULL")
read -r decided decided_other < <(sql "SELECT count(*) FILTER (WHERE d.reason = 'outside_budget'),
    count(*) FILTER (WHERE d.reason NOT IN ('outside_budget', 'idle_release', 'idle_wake') AND r.budget_rule = 'outside')
  FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id WHERE r.outside_budget_id = ${BUDGET_ID}")
read -r raised raised_outside < <(sql "SELECT count(*) FILTER (WHERE d.new_limit_mw > d.old_limit_mw AND d.reason <> 'outside_budget'),
    count(*) FILTER (WHERE d.reason IN ('outside_budget', 'outside_budget_missing'))
  FROM decisions d, outside_budgets b
  WHERE b.id = ${BUDGET_ID} AND d.decided_at > b.valid_until AND d.decided_at <= b.valid_until + interval '60 seconds'")

check "1: compute was limited to ${met_w} W, at or under the ${BUDGET_W} W, ${met_s} seconds after the budget arrived (within ${MEET_WITHIN_S})" \
  "${met_s:-999} <= ${MEET_WITHIN_S} AND ${met_w:-999999} <= ${BUDGET_W}"
check "2: no reading in force was over the budget: ${over:-?} of ${readings:-?} in the report, and the plan was above it on ${plan_over} readings" \
  "${over:-1} = 0 AND ${readings:-0} > 0 AND ${plan_over:-1} = 0"
check "2: the highest limit each GPU enforced while it was met, with base power, comes to ${highest_total} W" \
  "${highest_total:-999999} <= ${BUDGET_W}"
check "3: flexible GPUs were at their lowest limit while firm ones were lowered (${firm_lowered} firm samples under the highest limit, ${flexible_off_lowest} flexible ones off the lowest)" \
  "${firm_lowered:-0} = 0 OR ${flexible_off_lowest:-1} = 0"
check "3: no firm GPU was lower than a flexible one: the lowest firm limit was ${lowest_firm} W, the highest flexible one ${highest_flexible} W" \
  "${lowest_firm:-0} >= ${highest_flexible:-1} AND ${lowest_firm:-0} > 0"
check "4: ${tagged} readings carry the budget's id, ${tagged_outside} of them with the rule outside" \
  "${tagged:-0} > 0 AND ${tagged_outside:-0} > 0"
check "4: ${decided} decisions carry the reason outside_budget (${decided_other} under the rule outside carry another)" \
  "${decided:-0} > 0 AND ${decided_other:-1} = 0"
check "5: after ${BUDGET_TO} compute was limited to ${after_w} W, above the ${met_w} W it was held to" \
  "${after_w:-0} > ${BUDGET_W} AND ${after_w:-0} > ${met_w:-999999}"
check "5: after ${BUDGET_TO} the readings carry no budget from outside (rule ${after_rule}), and ${raised} decisions raised a limit for the site's own reasons (${raised_outside} named the budget)" \
  "'${after_id}' = '-' AND '${after_rule}' NOT IN ('outside', 'outside_missing') AND ${raised:-0} > 0 AND ${raised_outside:-1} = 0"
if grep -Eq '^met +yes +first met [0-9.]+m?s after it was received' <<<"${status_out}"; then
  echo "demo-budget: OK: 6: budget status says: $(grep '^met ' <<<"${status_out}" | tr -s ' ')"
else
  echo "demo-budget: NOT AS EXPECTED: 6: budget status does not say that the budget is met and how long it took" >&2
  verdict=1
fi

echo
echo "== The site held at ${BUDGET_FROM}: the sun carries every GPU"
started=$(sql "SELECT now()")
answer=$(post /replay "{\"trace\": \"${TRACE}\", \"speed\": 1, \"start\": \"${BUDGET_FROM}\"}") || fail "POST /replay failed"
grep -q '"running": *true' <<<"${answer}" || fail "POST /replay did not answer with a running replay: ${answer}"
since=$(first_reading "${started}")
[[ -n "${since}" ]] || fail "the site controller has no good reading of the held site after two minutes"
wait_for 60 "with the sun over the fleet and no budget, compute is not limited to more than ${BUDGET_W} W" \
  "SELECT (${LIMITED_SQL}) > ${BUDGET_W} * 1000"

# 7. A budget below the lowest draw.
"${CTL[@]}" budget set "${BELOW_W}W" --for 90s --source demo || fail "wattplane-ctl budget set ${BELOW_W}W failed"
wait_for 45 "a budget of ${BELOW_W} W did not put every GPU at its lowest limit" \
  "SELECT count(*) = ${WANT_GPUS} AND bool_and(enforced_limit_mw = min_limit_mw) FROM gpus WHERE removed_at IS NULL"
below_out=$("${CTL[@]}" budget status) || fail "wattplane-ctl budget status failed"
echo "${below_out}"
# Nothing is switched off: every GPU still reports, on a live node, with a
# limit above zero.
check "7: a budget of ${BELOW_W} W put every GPU at its lowest limit, ${LOWEST_W} W in all, and nothing is switched off" \
  "(SELECT count(*) = ${WANT_GPUS} AND bool_and(enforced_limit_mw = min_limit_mw AND enforced_limit_mw > 0
      AND sampled_at > now() - interval '15 seconds') FROM gpus WHERE removed_at IS NULL)
   AND (${LIMITED_SQL}) = ${LOWEST_W} * 1000"
if grep -Eq '^below the lowest +yes' <<<"${below_out}" && grep -Eq '^met +no' <<<"${below_out}"; then
  echo "demo-budget: OK: 7: budget status says the budget is below the lowest and not met"
else
  echo "demo-budget: NOT AS EXPECTED: 7: budget status does not say that the budget is below the lowest" >&2
  verdict=1
fi
"${CTL[@]}" budget clear || fail "wattplane-ctl budget clear failed"
wait_for 60 "the limits did not rise after the budget of ${BELOW_W} W was cleared" \
  "SELECT (${LIMITED_SQL}) > ${BUDGET_W} * 1000"

# 8. A budget is required and there is none.
mark=$(sql "SELECT coalesce(max(id), 0) FROM decisions")
"${CTL[@]}" set controller.outside_budget_required=on >/dev/null || fail "could not set controller.outside_budget_required"
# Every GPU the controller moved enforces the limit of its newest such
# decision. A GPU that was at the safe limit already gets none.
wait_for 60 "with a budget required and none in force, the GPUs did not go to the safe limit with the reason outside_budget_missing" \
  "SELECT count(*) = ${WANT_GPUS} AND count(d.new_limit_mw) > 0
     AND bool_and(g.enforced_limit_mw = coalesce(d.new_limit_mw, g.desired_limit_mw, g.enforced_limit_mw))
   FROM gpus g LEFT JOIN LATERAL (SELECT new_limit_mw FROM decisions
     WHERE gpu_uuid = g.uuid AND id > ${mark} AND reason = 'outside_budget_missing' ORDER BY id DESC LIMIT 1) d ON true
   WHERE g.removed_at IS NULL"
safe_w=$(limited_w)
missing_rule=$(sql "SELECT coalesce(budget_rule, '-') FROM supply_readings WHERE error IS NULL ORDER BY id DESC LIMIT 1")
check "8: with a budget required and none in force, every GPU went to the safe limit with the reason outside_budget_missing: compute is limited to ${safe_w} W, the reading's rule is ${missing_rule}" \
  "'${missing_rule}' = 'outside_missing' AND ${safe_w:-999999} < ${FULL_W}"
"${CTL[@]}" budget set "${FULL_W}W" --for 90s --source demo || fail "wattplane-ctl budget set ${FULL_W}W failed"
wait_for 45 "a budget of ${FULL_W} W did not raise the limits from the safe limit" \
  "SELECT (${LIMITED_SQL}) > ${safe_w} * 1000"
check "8: a budget of ${FULL_W} W raised the limits again: compute is limited to $(limited_w) W, from ${safe_w} W" \
  "(${LIMITED_SQL}) > ${safe_w} * 1000"
"${CTL[@]}" budget clear || fail "wattplane-ctl budget clear failed"
"${CTL[@]}" set controller.outside_budget_required= >/dev/null || fail "could not remove controller.outside_budget_required"

# 9. A held limit gives way to a budget from outside. Every GPU is held at
# the highest limit any GPU accepts, which is the fleet's full draw.
HOLD_W=$(sql "SELECT max(max_limit_mw) / 1000 FROM gpus WHERE removed_at IS NULL")
"${CTL[@]}" set "controller.hold_limit=${HOLD_W}" >/dev/null || fail "could not set controller.hold_limit"
wait_for 60 "with controller.hold_limit=${HOLD_W}, the GPUs did not go to their highest limit" \
  "SELECT count(*) = ${WANT_GPUS} AND bool_and(enforced_limit_mw = max_limit_mw) FROM gpus WHERE removed_at IS NULL"
held_w=$(limited_w)
mark=$(sql "SELECT coalesce(max(id), 0) FROM decisions")
set_out=$("${CTL[@]}" budget set "${BUDGET_W}W" --for 60s --source demo) || fail "wattplane-ctl budget set ${BUDGET_W}W failed"
echo "demo-budget: ${set_out}"
HOLD_BUDGET_ID=$(sed -n 's/^budget \([0-9][0-9]*\):.*/\1/p' <<<"${set_out}")
[[ -n "${HOLD_BUDGET_ID}" ]] || fail "wattplane-ctl budget set did not print the budget's id: ${set_out}"
wait_for 45 "with a limit held, the budget of ${BUDGET_W} W was not met in 45 seconds" \
  "SELECT first_met_at IS NOT NULL FROM outside_budgets WHERE id = ${HOLD_BUDGET_ID}"
aside_w=$(limited_w)
read -r aside_rule aside_id < <(sql "SELECT coalesce(budget_rule, '-'), coalesce(outside_budget_id::text, '-') FROM supply_readings
  WHERE error IS NULL ORDER BY id DESC LIMIT 1")
read -r aside_decided aside_other < <(sql "SELECT count(*) FILTER (WHERE d.reason = 'outside_budget'), count(*) FILTER (WHERE d.reason <> 'outside_budget')
  FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id
  WHERE d.id > ${mark} AND r.outside_budget_id = ${HOLD_BUDGET_ID}")
check "9: held at ${HOLD_W} W a GPU compute was limited to ${held_w} W; with the budget in force it is limited to ${aside_w} W, at or under the ${BUDGET_W} W" \
  "${held_w:-0} > ${BUDGET_W} AND ${aside_w:-999999} <= ${BUDGET_W}"
check "9: the reading's rule is ${aside_rule}, and ${aside_decided} decisions carry the reason outside_budget (${aside_other} another)" \
  "'${aside_rule}' = 'outside' AND '${aside_id}' = '${HOLD_BUDGET_ID}' AND ${aside_decided:-0} > 0 AND ${aside_other:-1} = 0"
echo "demo-budget: waiting for the budget to end, 60 seconds after it was set"
wait_for 120 "the budget did not end" \
  "SELECT now() > valid_until FROM outside_budgets WHERE id = ${HOLD_BUDGET_ID}"
wait_for 60 "after the budget ended, the GPUs did not go back to the held limit" \
  "SELECT count(*) = ${WANT_GPUS} AND bool_and(enforced_limit_mw = max_limit_mw) FROM gpus WHERE removed_at IS NULL"
back_rule=$(sql "SELECT coalesce(budget_rule, '-') FROM supply_readings WHERE error IS NULL ORDER BY id DESC LIMIT 1")
check "9: when the budget ended every GPU went back to the held limit: compute is limited to $(limited_w) W, the reading's rule is ${back_rule}" \
  "'${back_rule}' = 'held' AND (${LIMITED_SQL}) = ${held_w} * 1000"
"${CTL[@]}" set controller.hold_limit= >/dev/null || fail "could not remove controller.hold_limit"

# 10. A call with no token, and one with the agents' token. Each is made
# from a pod of its own: wattplane-ctl takes the token from its environment.
IMAGE=$("${KCTL[@]}" -n wattplane get deployment wattplane-inventory-manager -o 'jsonpath={.spec.template.spec.containers[0].image}')
AGENT_TOKEN=$("${KCTL[@]}" -n wattplane get secret wattplane-kind-agent-token -o 'jsonpath={.data.token}' | base64 --decode)
# refused NAME [ENV] makes a budget call from a pod with the environment
# given, and says whether the inventory manager refused it.
refused() {
  local name="$1" out
  shift
  if out=$("${KCTL[@]}" -n wattplane run "demo-budget-${name}" --rm -i --quiet --restart=Never \
    --image="${IMAGE}" --image-pull-policy=IfNotPresent "$@" --command -- \
    /usr/local/bin/wattplane-ctl -inventory wattplane-inventory-manager.wattplane:9090 budget set "${BUDGET_W}W" --for 30s 2>&1); then
    echo "demo-budget: NOT AS EXPECTED: 10: a call with ${name//-/ } was taken: ${out}" >&2
    "${CTL[@]}" budget clear >/dev/null || true
    verdict=1
  elif grep -q 'Unauthenticated' <<<"${out}"; then
    echo "demo-budget: OK: 10: a call with ${name//-/ } is refused: $(grep 'Unauthenticated' <<<"${out}" | head -1)"
  else
    echo "demo-budget: NOT AS EXPECTED: 10: a call with ${name//-/ } failed, but not because the inventory manager refused it: ${out}" >&2
    verdict=1
  fi
}
refused no-token
refused the-agents-token "--env=WATTPLANE_BUDGET_TOKEN=${AGENT_TOKEN}"
check "10: no budget is in force after the refused calls" \
  "NOT EXISTS (SELECT 1 FROM outside_budgets
     WHERE id = (SELECT max(id) FROM outside_budgets) AND cleared_at IS NULL AND valid_until > now())"

echo
echo "== The settings are removed, no budget is in force and the scenarios are back"
restore

echo "demo-budget: the report is ${OUT}/report.html and ${OUT}/budget.txt; the export is in the inventory manager's pod under ${EXPORTS}"
exit "${verdict}"
