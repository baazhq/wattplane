#!/usr/bin/env bash
# A recorded day of other load on a shared connection, in one command:
# make demo-grid-days.
#
# make demo-grid plays a connection with nothing else on it. Here the
# simulator's meter plays a recorded day: the typical weekday of apartment
# charging, scaled to a peak of 4,000 W, on a connection that may carry
# 6,000 W. What is left for the servers and their GPUs moves with the
# other load, and WattPlane changes nothing but the GPUs' limits. Every
# GPU is busy. One run of the day's 24 site hours from 00:00, ten minutes
# of real time. It checks:
#
#   1  when the other load rises, the servers and the limits the GPUs
#      enforce are back at or under what is left within 15 seconds of real
#      time
#   2  the readings over the limit are counted and each spell is listed
#      with its length. It does not ask for none: a limit is lowered after
#      the reading that shows the rise. It asks that each spell ends
#      within the time of check 1
#   3  on every step down the flexible GPUs are lowered before the firm
#      ones: no firm GPU is lowered while a flexible one is above its
#      lowest limit
#   4  when the other load falls, limits rise
#   5  a budget from outside of 1,500 W from 10:00 to 12:00 on the site's
#      clock, lower than what the connection leaves, still wins: it is
#      met, and the plan is never above it while it is in force
#
# The day is the file load-apartment-garage-*-typical-weekday.csv of
# the simulator's traces. WATTPLANE_DEMO_LOAD_TRACE names another recorded
# day of other load to run the same checks on.
#
# Then it puts the settings back as they were. Brings the cluster up if it
# is not. About 15 minutes. Needs docker, kind, kubectl and helm.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
OUT="${WATTPLANE_DEMO_OUT:-out/demo-grid-days}"
TRACE="${WATTPLANE_DEMO_LOAD_TRACE:-}"
# The connection limit and the other load at its peak.
LIMIT_W=6000
PEAK_W=4000
# The site seconds for each real second, and the run's site hours from
# the day's first reading.
SPEED=144
START="00:00"
HOURS=24
# How long, in real seconds, compute may stay over what is left.
WITHIN_S=15
# The budget from outside: its watts, and the site hours it is in force.
BUDGET_W=1500
BUDGET_FROM="10:00"
BUDGET_TO="12:00"
# What every server draws without its GPUs.
NODE_BASE_W=250
WANT_GPUS=8
# Where the export is written: in the inventory manager's pod, which has
# wattplane-ctl. The image has no shell to copy it out with.
EXPORTS=/tmp/wattplane-demo-grid-days
BMC_POWER_URL=http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-grid-days l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
CTL=("${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- /usr/local/bin/wattplane-ctl)
SIM=/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy
WORK=$(mktemp -d)
# What was stored before the first change, to put back at the end. Empty
# until it is read.
BEFORE=""
state() {
  "${KCTL[@]}" get --raw "${SIM}/state"
}
field() {
  sed -n "s/^ *\"$1\": \"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}\$/\1/p" | head -1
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
# stored KEY prints the value stored for a setting, nothing if none is.
stored() {
  "${PSQL[@]}" -Atc "SELECT value FROM settings WHERE key = '$1'"
}
# restore stops what runs and puts the settings back as they were.
restore() {
  RESTORED=1
  "${CTL[@]}" budget clear >/dev/null 2>&1 || true
  post /replay/stop '{}' >/dev/null 2>&1 || true
  "${CTL[@]}" set controller.battery_until= controller.ready_by= controller.hold_limit= \
    controller.outside_budget_required= >/dev/null || true
  if [[ -n "${BEFORE}" ]]; then
    # shellcheck disable=SC2086 # one KEY=VALUE a word
    "${CTL[@]}" set ${BEFORE} >/dev/null || true
  fi
}
cleanup() {
  rm -rf "${WORK}"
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
  cleanup
  exit "${status}"
}
trap on_exit EXIT
fail() {
  echo "demo-grid-days: FAILED: $1" >&2
  state >&2 || true
  "${PSQL[@]}" -c "SELECT id, site_time, other_load_mw, connection_limit_mw, available_now_mw, budget_mw, budget_rule
    FROM supply_readings ORDER BY id DESC LIMIT 5" >&2 || true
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
# midnight on the site's clock. Nothing if no replay runs. The simulator
# gives the time on the trace's clock: 2019-03-05T10:00:00+01:00.
site_seconds() {
  local at
  at=$(state | field site_time)
  [[ -n "${at}" ]] || return 0
  seconds "${at:11:5}"
}
# limited_w prints what compute is limited to now: base power plus the
# limits the GPUs enforce, in watts.
LIMITED_SQL="(SELECT coalesce(sum(base_power_mw), 0) FROM nodes) + (SELECT coalesce(sum(enforced_limit_mw), 0) FROM gpus WHERE removed_at IS NULL)"
limited_w() {
  sql "SELECT ((${LIMITED_SQL}) / 1000)::bigint"
}
# The newest good reading, when it is a meter's.
LAST_METER="FROM supply_readings WHERE error IS NULL ORDER BY id DESC LIMIT 1"
# first_meter_reading STARTED prints when the controller's first reading of
# a meter after STARTED was stored.
first_meter_reading() {
  local since=""
  for _ in $(seq 1 60); do
    since=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM supply_readings
      WHERE recorded_at > '$1' AND error IS NULL AND other_load_mw IS NOT NULL ORDER BY id LIMIT 1")
    [[ -n "${since}" ]] && break
    sleep 2
  done
  echo "${since}"
}

verdict=0
ok() {
  echo "demo-grid-days: OK: $1"
}
bad() {
  echo "demo-grid-days: NOT AS EXPECTED: $1" >&2
  verdict=1
}
# check WHAT SQL says OK if SQL gives "t".
check() {
  if [[ "$("${PSQL[@]}" -Atc "SELECT $2")" == t ]]; then
    ok "$1"
  else
    bad "$1"
  fi
}



echo "== The cluster"
if ! kind get clusters 2>/dev/null | grep -qx "${CLUSTER}" \
  || ! "${KCTL[@]}" -n wattplane get deployment wattplane-sim >/dev/null 2>&1; then
  hack/kind-up.sh bare
fi
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-inventory-manager --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-controller --timeout 3m >/dev/null
# The whole answer is read before it is searched.
settings=$("${CTL[@]}" settings) || fail "wattplane-ctl settings failed"
grep -q '^site\.other_load_peak ' <<<"${settings}" \
  || fail "the cluster is from before make demo-grid: its inventory manager has no site.other_load_peak. Run make kind-up again"
[[ "$(state | sed -n 's/^ *"running": \([a-z]*\),\{0,1\}$/\1/p' | head -1)" == false ]] \
  || fail "a replay is running. Stop it before make demo-grid-days"
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'")" == 0 ]] \
  || fail "a run started from the console is going. Stop it before make demo-grid-days"

# The day: the simulator's list is read whole, then searched.
traces=$("${KCTL[@]}" get --raw "${SIM}/traces") || fail "the simulator does not list its traces"
if [[ -z "${TRACE}" ]]; then
  TRACE=$(grep -o '"load-apartment-garage-[^"]*-typical-weekday\.csv"' <<<"${traces}" | head -1 | tr -d '"')
  [[ -n "${TRACE}" ]] || fail "the simulator has no load-apartment-garage-*-typical-weekday.csv. Another recorded day: WATTPLANE_DEMO_LOAD_TRACE=load-charging-station-2023-06-26-typical-weekday.csv make demo-grid-days"
fi
grep -q "\"${TRACE}\"" <<<"${traces}" || fail "the simulator has no trace ${TRACE}. A cluster from before it was added needs make kind-up again"
echo "demo-grid-days: the day is ${TRACE}"

# What is stored of the site now, as KEY=VALUE words for wattplane-ctl set.
BEFORE="site.kind=$(stored site.kind) site.place=$(stored site.place) site.connection_limit=$(stored site.connection_limit) site.other_load_peak=$(stored site.other_load_peak)"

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

# What the fleet draws at full power and at its lowest: from the fleet.
read -r FULL_W LOWEST_W LOW_GPU_W < <(sql "SELECT
  (((SELECT sum(base_power_mw) FROM nodes) + sum(max_limit_mw)) / 1000)::bigint,
  (((SELECT sum(base_power_mw) FROM nodes) + sum(min_limit_mw)) / 1000)::bigint,
  min(min_limit_mw) / 1000
  FROM gpus WHERE removed_at IS NULL")
echo "demo-grid-days: the fleet draws ${FULL_W} W at full power and ${LOWEST_W} W at its lowest; the connection leaves from $((LIMIT_W - PEAK_W)) W to ${LIMIT_W} W"
[[ "${LOWEST_W}" -lt "${BUDGET_W}" && "${BUDGET_W}" -lt "$((LIMIT_W - PEAK_W))" ]] \
  || fail "the budget of ${BUDGET_W} W is not between the fleet's lowest draw, ${LOWEST_W} W, and the least the connection leaves, $((LIMIT_W - PEAK_W)) W"

mkdir -p "${OUT}"

echo
# A recorded day is a share of its recording's peak at each reading, and a
# typical day stays well under that peak. The check needs the day itself
# to reach PEAK_W, so that the other load cuts into what the fleet draws:
# the peak the simulator scales by is raised until the day's highest
# reading is PEAK_W.
SCALE_W="${PEAK_W}"
if [[ -r "testdata/traces/${TRACE}" ]]; then
  SCALE_W=$(awk -F, -v peak="${PEAK_W}" '!/^#/ && $2 + 0 > top { top = $2 + 0 } END { if (top > 0 && top < 1) printf "%d", peak / top; else print peak }' "testdata/traces/${TRACE}")
fi
echo "== The run: ${TRACE} with its highest reading at ${PEAK_W} W (a peak of ${SCALE_W} W) on a connection of ${LIMIT_W} W, ${HOURS} site hours from ${START}"
"${CTL[@]}" budget clear >/dev/null || fail "wattplane-ctl budget clear failed"
# The GPUs start at their lowest limit: on the solar site that the
# simulator plays between replays they are at their highest.
"${CTL[@]}" set site.kind=grid site.place=shared "site.connection_limit=${LIMIT_W}" "site.other_load_peak=${SCALE_W}" \
  controller.battery_until= controller.ready_by= "controller.hold_limit=${LOW_GPU_W}" \
  controller.outside_budget_required=off >/dev/null || fail "could not store the grid site's settings"
wait_for 60 "with controller.hold_limit=${LOW_GPU_W}, the GPUs did not go to their lowest limit" \
  "SELECT count(*) = ${WANT_GPUS} AND bool_and(enforced_limit_mw = min_limit_mw) FROM gpus WHERE removed_at IS NULL"

started=$(sql "SELECT now()")
answer=$(post /replay "{\"kind\": \"grid\", \"trace\": \"${TRACE}\", \"speed\": ${SPEED}, \"start\": \"${START}\", \"site\": {\"connection_limit_w\": ${LIMIT_W}, \"other_load_peak_w\": ${SCALE_W}}}") \
  || fail "POST /replay of ${TRACE} on a grid connection failed"
grep -q '"running": *true' <<<"${answer}" || fail "POST /replay did not answer with a running replay: ${answer}"
since=$(first_meter_reading "${started}")
[[ -n "${since}" ]] || fail "the site controller has no reading of the meter after two minutes"
"${CTL[@]}" set controller.hold_limit= >/dev/null || fail "could not remove controller.hold_limit"
end=$(sql "SELECT site_time + interval '${HOURS} hours' FROM supply_readings
  WHERE recorded_at >= '${since}' AND error IS NULL AND site_time IS NOT NULL ORDER BY id LIMIT 1")
shown=$(state)
echo "demo-grid-days: the simulator says: kind $(field kind <<<"${shown}"), connection limit $(field connection_limit_w <<<"${shown}") W, other load $(field other_load_w <<<"${shown}") W, left for compute $(field left_for_compute_w <<<"${shown}") W"

# 5. The budget is set when the site's clock reaches its first hour, to end
# at its last: what is left of the hours, at the replay's speed.
from_s=$(seconds "${BUDGET_FROM}")
to_s=$(seconds "${BUDGET_TO}")
echo "demo-grid-days: waiting for ${BUDGET_FROM} at the site, $((from_s / SPEED / 60)) minutes"
now_s=""
for _ in $(seq 1 400); do
  now_s=$(site_seconds)
  [[ -n "${now_s}" && "${now_s}" -ge "${from_s}" ]] && break
  sleep 1
done
[[ -n "${now_s}" && "${now_s}" -ge "${from_s}" && "${now_s}" -lt "${to_s}" ]] \
  || fail "the site's clock did not reach ${BUDGET_FROM}"
valid_for=$(awk -v left="$((to_s - now_s))" -v speed="${SPEED}" 'BEGIN { printf "%.1fs", left / speed }')
set_out=$("${CTL[@]}" budget set "${BUDGET_W}W" --for "${valid_for}" --source demo) || fail "wattplane-ctl budget set failed"
echo "demo-grid-days: ${set_out}"
BUDGET_ID=$(sed -n 's/^budget \([0-9][0-9]*\):.*/\1/p' <<<"${set_out}")
[[ -n "${BUDGET_ID}" ]] || fail "wattplane-ctl budget set did not print the budget's id: ${set_out}"
wait_for 45 "the budget was not met in 45 seconds" \
  "SELECT first_met_at IS NOT NULL FROM outside_budgets WHERE id = ${BUDGET_ID}"
met_w=$(limited_w)
read -r met_left met_rule < <(sql "SELECT available_now_mw / 1000, coalesce(budget_rule, '-') ${LAST_METER}")

echo "demo-grid-days: waiting for the rest of the ${HOURS} site hours, $((HOURS * 3600 / SPEED / 60)) minutes in all"
done_=""
for i in $(seq 1 180); do
  done_=$("${PSQL[@]}" -Atc "SELECT max(site_time) >= '${end}' FROM supply_readings
    WHERE recorded_at >= '${since}' AND error IS NULL" 2>/dev/null || true)
  [[ "${done_}" == t ]] && break
  # A line every two site hours or so.
  if ((i % 10 == 0)); then
    echo "demo-grid-days: $(state | field site_time) at the site, other load $(sql "SELECT coalesce((other_load_mw / 1000)::text, '-') ${LAST_METER}") W, limits $(sql "SELECT string_agg((enforced_limit_mw / 1000)::text, ' ' ORDER BY uuid) FROM gpus WHERE removed_at IS NULL")" || true
  fi
  sleep 5
done
[[ "${done_}" == t ]] || fail "the replay did not cover ${HOURS} site hours in fifteen minutes"
until=$(sql "SELECT recorded_at FROM supply_readings
  WHERE recorded_at >= '${since}' AND error IS NULL AND site_time >= '${end}' ORDER BY id LIMIT 1")
[[ -n "${until}" ]] || fail "no good reading at or after the end of the run"
exported=$("${CTL[@]}" export -from "$(utc "${since}")" -to "$(utc "${until}")" -label grid-days \
  -sim-url http://wattplane-sim.wattplane:8020 -out "${EXPORTS}/grid-days") || fail "wattplane-ctl export failed"
echo "demo-grid-days: ${exported}"
post /replay/stop '{}' >/dev/null || fail "POST /replay/stop failed"

echo "== The report"
"${CTL[@]}" report -html - "${EXPORTS}/grid-days" >"${OUT}/report.html" || fail "wattplane-ctl report -html failed"
grep -q '</html>' "${OUT}/report.html" || fail "${OUT}/report.html is not a whole page"
"${CTL[@]}" report "${EXPORTS}/grid-days" >"${OUT}/grid-days.txt" || fail "wattplane-ctl report failed"
cat "${OUT}/grid-days.txt"
echo
read -r over_limit limit_readings < <(sed -n 's/^readings over the connection limit  *\([0-9][0-9]*\)  *of \([0-9][0-9]*\) with a limit.*/\1 \2/p' "${OUT}/grid-days.txt" | head -1)
report_spells=$(grep -c '^  over from ' "${OUT}/grid-days.txt" || true)

# The run's readings, each with what compute was limited to when it was
# stored: the servers' base power and the limit every GPU last reported
# that it enforces. A reading is over when that is above what is left.
READINGS="
  SELECT r.id, r.recorded_at, r.site_time, r.other_load_mw, r.available_now_mw,
    (SELECT coalesce(sum(base_power_mw), 0) FROM nodes)
      + (SELECT coalesce(sum(s.enforced_limit_mw), 0) FROM gpus g
         CROSS JOIN LATERAL (SELECT enforced_limit_mw FROM gpu_samples
           WHERE gpu_uuid = g.uuid AND recorded_at <= r.recorded_at ORDER BY recorded_at DESC LIMIT 1) s
         WHERE g.removed_at IS NULL) AS limited_mw
  FROM supply_readings r
  WHERE r.recorded_at >= '${since}' AND r.recorded_at <= '${until}' AND r.error IS NULL AND r.other_load_mw IS NOT NULL"
# The spells over the limit: each run of readings over it, from its first
# reading to the first reading after it that is not over, in real time.
SPELLS="
  WITH r AS (SELECT *, limited_mw > available_now_mw AS over FROM (${READINGS}) x),
  m AS (SELECT *, over AND NOT coalesce(lag(over) OVER (ORDER BY id), false) AS starts FROM r),
  n AS (SELECT *, sum(starts::int) OVER (ORDER BY id) AS spell FROM m)
  SELECT spell, min(recorded_at) AS started, min(site_time) AS site_started, count(*) AS readings,
    max(limited_mw - available_now_mw) / 1000 AS most_over_w,
    extract(epoch FROM coalesce((SELECT min(a.recorded_at) FROM r a WHERE NOT a.over AND a.recorded_at > max(n.recorded_at)), max(n.recorded_at)) - min(n.recorded_at)) AS real_s
  FROM n WHERE over GROUP BY spell"

read -r readings over spells longest_s < <(sql "SELECT
  (SELECT count(*) FROM (${READINGS}) x),
  (SELECT count(*) FROM (${READINGS}) x WHERE limited_mw > available_now_mw),
  (SELECT count(*) FROM (${SPELLS}) s),
  (SELECT coalesce(round(max(real_s)::numeric, 1), 0) FROM (${SPELLS}) s)")
# Rises of the other load that asked for less than the GPUs were limited
# to, and the decisions that answered them.
read -r rises lowerings < <(sql "SELECT
  (SELECT count(*) FROM (SELECT other_load_mw > lag(other_load_mw) OVER (ORDER BY id) AS rose, limited_mw > available_now_mw AS over FROM (${READINGS}) x) y WHERE rose AND over),
  (SELECT count(*) FROM decisions d WHERE d.decided_at >= '${since}' AND d.decided_at <= '${until}' AND d.new_limit_mw < d.old_limit_mw AND d.reason <> 'outside_budget')")
# Firm GPUs lowered while a flexible one was wanted above its lowest
# limit: for each decision that lowers a firm GPU, the flexible GPUs
# whose last decision up to the same reading leaves them above it.
read -r firm_lowerings firm_first < <(sql "
  WITH d AS (SELECT d.id, d.gpu_uuid, d.old_limit_mw, d.new_limit_mw, d.supply_reading_id, g.workload_class = 1 AS firm
    FROM decisions d JOIN gpus g ON g.uuid = d.gpu_uuid
    WHERE d.decided_at >= '${since}' AND d.decided_at <= '${until}' AND g.removed_at IS NULL),
  firm AS (SELECT * FROM d WHERE firm AND new_limit_mw < old_limit_mw)
  SELECT (SELECT count(*) FROM firm),
    (SELECT count(*) FROM firm f WHERE EXISTS (
      SELECT 1 FROM gpus g CROSS JOIN LATERAL (SELECT new_limit_mw FROM d x
        WHERE x.gpu_uuid = g.uuid AND x.supply_reading_id <= f.supply_reading_id ORDER BY x.id DESC LIMIT 1) last
      WHERE g.removed_at IS NULL AND g.workload_class IS DISTINCT FROM 1 AND last.new_limit_mw > g.min_limit_mw))")
# Limits raised on a reading at which the other load was lower than at the
# reading before it.
read -r falls raised < <(sql "
  WITH y AS (SELECT id, other_load_mw < lag(other_load_mw) OVER (ORDER BY id) AS fell FROM (${READINGS}) x)
  SELECT (SELECT count(*) FROM y WHERE fell),
    (SELECT count(*) FROM decisions d JOIN y ON y.id = d.supply_reading_id
       WHERE y.fell AND d.new_limit_mw > d.old_limit_mw AND d.reason <> 'outside_budget')")
read -r plan_over budget_readings < <(sql "SELECT
  count(*) FILTER (WHERE budget_mw > outside_budget_mw), count(*)
  FROM supply_readings WHERE outside_budget_id = ${BUDGET_ID} AND error IS NULL")

check "1: the other load rose above what the GPUs' limits left at ${rises} readings, and the limits were lowered ${lowerings} times" \
  "${rises:-0} > 0 AND ${lowerings:-0} > 0"
check "1: compute was back at or under what is left within ${WITHIN_S} s every time: the longest took ${longest_s} s" \
  "${longest_s:-999} <= ${WITHIN_S}"
echo "demo-grid-days: ${over} of ${readings} readings were over what was left, in ${spells} spells:"
"${PSQL[@]}" -Atc "SELECT '  over from ' || to_char(site_started AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS') || ' UTC: ' || round(real_s::numeric, 1) || ' s, '
  || readings || ' readings, at most ' || most_over_w || ' W over' FROM (${SPELLS}) s ORDER BY spell"
check "2: the report counts the readings over the limit and lists each spell: ${over_limit:-?} of ${limit_readings:-?} readings, ${report_spells} spells listed" \
  "${limit_readings:-0} > 0 AND (${over_limit:-0} = 0) = (${report_spells:-0} = 0)"
check "2: each of the ${spells} spells ended within ${WITHIN_S} s" \
  "(SELECT count(*) FROM (${SPELLS}) s WHERE real_s > ${WITHIN_S}) = 0"
check "3: the flexible GPUs were lowered first: ${firm_lowerings} decisions lowered a firm GPU, ${firm_first} of them while a flexible GPU was above its lowest limit" \
  "${firm_first:-1} = 0 AND ${lowerings:-0} > 0"
check "4: when the other load fell, limits rose: it fell at ${falls} readings, and ${raised} decisions on those readings raised a limit" \
  "${falls:-0} > 0 AND ${raised:-0} > 0"
check "5: with the budget of ${BUDGET_W} W in force and ${met_left} W left on the connection, compute was limited to ${met_w} W by the rule ${met_rule}" \
  "${met_w:-999999} <= ${BUDGET_W} AND ${met_left:-0} > ${BUDGET_W} AND '${met_rule}' = 'outside'"
check "5: the plan was never above the budget while it was in force: ${plan_over} of ${budget_readings} readings" \
  "${budget_readings:-0} > 0 AND ${plan_over:-1} = 0"

restore
echo
if [[ "${verdict}" != 0 ]]; then
  echo "demo-grid-days: FAILED. The report is in ${OUT}/report.html" >&2
  exit 1
fi
echo "demo-grid-days: PASSED. The report is in ${OUT}/report.html"
