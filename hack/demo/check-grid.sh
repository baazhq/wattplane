#!/usr/bin/env bash
# A site on a grid connection, in one command: make demo-grid.
#
# The other demos play a site with solar panels and a battery. Here the
# site's power comes through one connection with a limit, "everything on
# this connection may draw 3,000 W together", and the simulator serves a
# meter in place of an inverter. The day it plays has nothing else on the
# connection: the other load is 0 W from start to end. Every GPU is busy.
# What the fleet draws at full power and at its lowest is read from the
# fleet, not written here. It checks:
#
#   1  with a connection limit of 3,000 W, below the fleet's full draw, no
#      reading is over the limit, every firm GPU is at its highest limit
#      and the flexible GPUs share the rest
#   2  the same with a budget from outside of 2,000 W from 09:00 to 12:00
#      on the site's clock: the budget is met, no reading is over it, and
#      the limits rise again after 12:00
#
# Checks 1 and 2 are one run of nine site hours from 06:00, four minutes of
# real time. The GPUs start it at their lowest limit, so that the run does
# not open with the limits they had on the solar site before it. Then,
# with the site's clock at the speed of a real one:
#
#   3  with a connection limit of 5,000 W, above the fleet's full draw,
#      every GPU is at its highest limit
#   4  with no connection limit stored, every GPU goes to its safe limit
#      with the reason connection_limit_missing, the site controller's log
#      says why once, and the console's Replay page says why
#
# Then, from the console alone, over HTTP the way a browser would:
#
#   6  the Site page stores a grid connection of 3 kW and a charger peak
#      of 1 kW for the EV charging site, the Replay page lists the days of
#      charger load, a run of the typical weekday with an external cap of
#      2,000 W from 09:00 to 12:00 starts and runs to its end, and the
#      Results page shows it with the numbers the run was kept with: its
#      overshoots, each back under the limit within 10 seconds, "Limit
#      held"
#
# And last, because it takes longest:
#
#   5  the site is switched back to solar and battery, with the connection
#      limit still stored, and make demo passes as before. Set
#      WATTPLANE_DEMO_GRID_SOLAR=skip to leave this one out.
#
# Then it puts the settings back as they were. Brings the cluster up if it
# is not. About 15 minutes, and the time of make demo after that. Needs
# docker, kind, kubectl, helm and curl.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
OUT="${WATTPLANE_DEMO_OUT:-out/demo-grid}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18095}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
# The connection limit of checks 1 and 2, and the one of check 3.
LIMIT_W=3000
ROOMY_W=5000
# The site seconds for each real second, the time of day the run starts at
# and its site hours.
SPEED=144
START="06:00"
HOURS=9
# The budget from outside: its watts, and the site hours it is in force.
BUDGET_W=2000
BUDGET_FROM="09:00"
BUDGET_TO="12:00"
# The time of day the site is held at for checks 3 and 4.
HELD_AT="12:00"
# The speed of the run started from the console: a day in five minutes.
CONSOLE_SPEED=288
# The charger peak of that run, in kW, and the day it replays.
CONSOLE_PEAK_KW=1
CONSOLE_DAY="load-apartment-garage-2019-06-07-typical-weekday.csv"
# What every server draws without its GPUs.
NODE_BASE_W=250
WANT_GPUS=8
# Where the export is written: in the inventory manager's pod, which has
# wattplane-ctl. The image has no shell to copy it out with.
EXPORTS=/tmp/wattplane-demo-grid
# The day with nothing else on the connection is on a UTC clock.
ZONE="UTC"
BMC_POWER_URL=http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-grid l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
CTL=("${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- /usr/local/bin/wattplane-ctl)
SIM=/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy
WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARD_PID=""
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
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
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
  echo "demo-grid: FAILED: $1" >&2
  state >&2 || true
  "${PSQL[@]}" -c "SELECT id, site_time, other_load_mw, connection_limit_mw, available_now_mw, budget_mw, budget_rule
    FROM supply_readings ORDER BY id DESC LIMIT 5" >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-sim --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-console --tail 20 >&2 || true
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
# play SPEED START LIMIT_W starts a replay of the day with nothing else on
# the connection. LIMIT_W empty: the site has no connection limit.
play() {
  local site="\"other_load_peak_w\": 0" answer
  [[ -n "$3" ]] && site="\"connection_limit_w\": $3, ${site}"
  answer=$(post /replay "{\"kind\": \"grid\", \"speed\": $1, \"start\": \"$2\", \"site\": {${site}}}") \
    || fail "POST /replay of a grid day failed. A cluster from before make demo-grid has a simulator that plays none: run make kind-up again"
  grep -q '"running": *true' <<<"${answer}" || fail "POST /replay did not answer with a running replay: ${answer}"
  [[ "$(field kind <<<"${answer}")" == grid ]] || fail "POST /replay did not answer with a grid replay: ${answer}"
}

verdict=0
ok() {
  echo "demo-grid: OK: $1"
}
bad() {
  echo "demo-grid: NOT AS EXPECTED: $1" >&2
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

# The console, as a browser has it.
forward() {
  curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && return 0
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  "${KCTL[@]}" -n wattplane port-forward service/wattplane-console "${PORT}:8090" >"${WORK}/forward.log" 2>&1 &
  FORWARD_PID=$!
  for _ in $(seq 1 30); do
    curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && return 0
    sleep 1
  done
  cat "${WORK}/forward.log" >&2
  fail "the console does not answer /healthz through the forwarded port"
}
# status METHOD PATH [curl arguments] prints the HTTP status of a request
# made with the cookies of this check, and leaves the body in ${WORK}/body
# and the headers in ${WORK}/headers.
status() {
  local method="$1" path="$2"
  shift 2
  forward
  curl -sS -o "${WORK}/body" -D "${WORK}/headers" -w '%{http_code}' \
    -b "${JAR}" -c "${JAR}" -X "${method}" "$@" "${BASE}${path}"
}
location() {
  tr -d '\r' <"${WORK}/headers" | awk 'tolower($1) == "location:" {print $2}'
}
# token prints the token of the form on the page in ${WORK}/body.
token() {
  grep -o 'name="token" value="[^"]*"' "${WORK}/body" | head -1 | sed 's/.*value="//; s/"$//'
}
# text prints the page in ${WORK}/body without its tags.
text() {
  sed 's/<[^>]*>/ /g' "${WORK}/body" | tr -s ' \n\r\t' ' '
}
# says WHAT is true if the page in ${WORK}/body has the words.
says() {
  local page
  page=$(text)
  [[ "${page}" == *"$1"* ]]
}
# main_says WHAT is true if the page's own part has the words: the page in
# ${WORK}/body without its side menu, whose list of sites names each
# other site with its type.
main_says() {
  local page
  page=$(tr '\n' ' ' <"${WORK}/body" | sed 's/.*<main[^>]*>//; s/<\/main>.*//' | sed "s/<[^>]*>/ /g" | tr -s ' ')
  [[ "${page}" == *"$1"* ]]
}
# exact CARD prints the exact number of a card of the result.
exact() {
  grep -o "data-card=\"$1\" data-exact=\"[^\"]*\"" "${WORK}/body" | head -1 | sed 's/.*data-exact="//; s/"$//'
}
# sign_in signs this check in to the console, unless it is signed in.
sign_in() {
  local code
  code=$(status GET /sites)
  [[ "${code}" == 200 ]] && return 0
  status GET /sign-in >/dev/null
  code=$(status POST /sign-in --data-urlencode "token=$(token)" \
    --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
  [[ "${code}" == 303 && "$(location)" == /sites ]] || fail "sign-in: status ${code} to \"$(location)\", want 303 to /sites"
}
last_run() {
  sql "SELECT $1 FROM replay_runs ORDER BY id DESC LIMIT 1"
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
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m >/dev/null
# The whole answer is read before it is searched.
settings=$("${CTL[@]}" settings) || fail "wattplane-ctl settings failed"
grep -q '^site\.connection_limit ' <<<"${settings}" \
  || fail "the cluster is from before make demo-grid: its inventory manager has no site.connection_limit. Run make kind-up again"
[[ "$(state | sed -n 's/^ *"running": \([a-z]*\),\{0,1\}$/\1/p' | head -1)" == false ]] \
  || fail "a replay is running. Stop it before make demo-grid"
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'")" == 0 ]] \
  || fail "a run started from the console is going. Stop it before make demo-grid"

# A new cluster has no site until the console is first visited: it makes
# its sites then. So the console is visited before the site is read.
sign_in
code=$(status GET /sites)
[[ "${code}" == 200 ]] || fail "GET /sites: status ${code}, want 200"

# What is stored of the site now, as KEY=VALUE words for wattplane-ctl set.
# The site's name is put back by the console: a name can hold a space.
NAME_BEFORE=$(stored site.name)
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

# What the fleet draws at full power and at its lowest, what it draws with
# every firm GPU at its highest limit and every flexible one at its lowest,
# and how many GPUs are flexible: from the fleet.
read -r FULL_W LOWEST_W FIRM_FULL_W FLEXIBLE LOW_GPU_W < <(sql "SELECT
  (((SELECT sum(base_power_mw) FROM nodes) + sum(max_limit_mw)) / 1000)::bigint,
  (((SELECT sum(base_power_mw) FROM nodes) + sum(min_limit_mw)) / 1000)::bigint,
  (((SELECT sum(base_power_mw) FROM nodes) + sum(CASE WHEN workload_class = 1 THEN max_limit_mw ELSE min_limit_mw END)) / 1000)::bigint,
  count(*) FILTER (WHERE workload_class IS DISTINCT FROM 1),
  min(min_limit_mw) / 1000
  FROM gpus WHERE removed_at IS NULL")
echo "demo-grid: the fleet draws ${FULL_W} W at full power, ${LOWEST_W} W at its lowest, and ${FIRM_FULL_W} W with its firm GPUs at their highest limit and its ${FLEXIBLE} flexible ones at their lowest"
[[ "${FIRM_FULL_W}" -lt "${LIMIT_W}" && "${LIMIT_W}" -lt "${FULL_W}" ]] \
  || fail "the connection limit of ${LIMIT_W} W is not between ${FIRM_FULL_W} W, the firm GPUs at their highest limit, and the fleet's full draw, ${FULL_W} W"
[[ "${LOWEST_W}" -lt "${BUDGET_W}" && "${BUDGET_W}" -lt "${LIMIT_W}" ]] \
  || fail "the budget of ${BUDGET_W} W is not between the fleet's lowest draw, ${LOWEST_W} W, and the connection limit, ${LIMIT_W} W"
[[ "${ROOMY_W}" -gt "${FULL_W}" ]] \
  || fail "the connection limit of ${ROOMY_W} W is not above the fleet's full draw, ${FULL_W} W"

mkdir -p "${OUT}"

echo
echo "== The run: a connection limit of ${LIMIT_W} W, ${HOURS} site hours from ${START}, a budget of ${BUDGET_W} W from ${BUDGET_FROM} to ${BUDGET_TO}"
"${CTL[@]}" budget clear >/dev/null || fail "wattplane-ctl budget clear failed"
# The GPUs start at their lowest limit: on the solar site that the
# simulator plays between replays they are at their highest, over this
# connection's limit.
"${CTL[@]}" set site.kind=grid site.place=shared "site.connection_limit=${LIMIT_W}" site.other_load_peak=0 \
  controller.battery_until= controller.ready_by= "controller.hold_limit=${LOW_GPU_W}" \
  controller.outside_budget_required=off >/dev/null || fail "could not store the grid site's settings"
wait_for 60 "with controller.hold_limit=${LOW_GPU_W}, the GPUs did not go to their lowest limit" \
  "SELECT count(*) = ${WANT_GPUS} AND bool_and(enforced_limit_mw = min_limit_mw) FROM gpus WHERE removed_at IS NULL"

started=$(sql "SELECT now()")
play "${SPEED}" "${START}" "${LIMIT_W}"
since=$(first_meter_reading "${started}")
[[ -n "${since}" ]] || fail "the site controller has no reading of the meter after two minutes"
"${CTL[@]}" set controller.hold_limit= >/dev/null || fail "could not remove controller.hold_limit"
end=$(sql "SELECT site_time + interval '${HOURS} hours' FROM supply_readings
  WHERE recorded_at >= '${since}' AND error IS NULL AND site_time IS NOT NULL ORDER BY id LIMIT 1")
shown=$(state)
echo "demo-grid: the simulator says: kind $(field kind <<<"${shown}"), connection limit $(field connection_limit_w <<<"${shown}") W, other load $(field other_load_w <<<"${shown}") W, left for compute $(field left_for_compute_w <<<"${shown}") W"

# 1. The limits settle: every firm GPU at its highest, and the flexible
# ones on what the limit leaves. A flexible GPU may be a few watts short
# of its share: a raise smaller than controller.min_raise is not made.
SLACK_W=$((FLEXIBLE * 5))
wait_for 60 "with a connection limit of ${LIMIT_W} W, the firm GPUs are not at their highest limit with the flexible ones on the rest" \
  "SELECT (SELECT bool_and(enforced_limit_mw = max_limit_mw) FROM gpus WHERE removed_at IS NULL AND workload_class = 1)
     AND (${LIMITED_SQL}) BETWEEN (${LIMIT_W} - ${SLACK_W}) * 1000 AND ${LIMIT_W} * 1000"
settled=$(sql "SELECT now()")
settled_w=$(limited_w)
read -r flexible_low flexible_high < <(sql "SELECT min(enforced_limit_mw) / 1000, max(enforced_limit_mw) / 1000
  FROM gpus WHERE removed_at IS NULL AND workload_class IS DISTINCT FROM 1")
read -r meter_rule meter_other meter_limit meter_left < <(sql "SELECT coalesce(budget_rule, '-'), coalesce(other_load_mw / 1000, -1),
  coalesce(connection_limit_mw / 1000, -1), available_now_mw / 1000 ${LAST_METER}")

# 2. The budget is set when the site's clock reaches its first hour, to end
# at its last: what is left of the hours, at the replay's speed.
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
valid_for=$(awk -v left="$((to_s - now_s))" -v speed="${SPEED}" 'BEGIN { printf "%.1fs", left / speed }')
set_out=$("${CTL[@]}" budget set "${BUDGET_W}W" --for "${valid_for}" --source demo) || fail "wattplane-ctl budget set failed"
echo "demo-grid: ${set_out}"
BUDGET_ID=$(sed -n 's/^budget \([0-9][0-9]*\):.*/\1/p' <<<"${set_out}")
[[ -n "${BUDGET_ID}" ]] || fail "wattplane-ctl budget set did not print the budget's id: ${set_out}"
wait_for 45 "the budget was not met in 45 seconds" \
  "SELECT first_met_at IS NOT NULL FROM outside_budgets WHERE id = ${BUDGET_ID}"
met_w=$(limited_w)
status_out=$("${CTL[@]}" budget status) || fail "wattplane-ctl budget status failed"
echo "${status_out}"

echo "demo-grid: waiting for the budget to end, ${valid_for} after it was set"
wait_for 180 "the budget did not end" \
  "SELECT now() > valid_until + interval '15 seconds' FROM outside_budgets WHERE id = ${BUDGET_ID}"
after_w=$(limited_w)
after_rule=$(sql "SELECT coalesce(budget_rule, '-') ${LAST_METER}")

echo "demo-grid: waiting for the rest of the ${HOURS} site hours, $((HOURS * 3600 / SPEED / 60)) minutes in all"
done_=""
for i in $(seq 1 120); do
  done_=$("${PSQL[@]}" -Atc "SELECT max(site_time) >= '${end}' FROM supply_readings
    WHERE recorded_at >= '${since}' AND error IS NULL" 2>/dev/null || true)
  [[ "${done_}" == t ]] && break
  # A line every two site hours or so.
  if ((i % 10 == 0)); then
    "${PSQL[@]}" -Atc "SELECT 'demo-grid: ' || to_char(r.site_time AT TIME ZONE '${ZONE}', 'HH24:MI') || ' at the site, connection limit '
        || coalesce((r.connection_limit_mw / 1000)::text, '-') || ' W, other load ' || coalesce((r.other_load_mw / 1000)::text, '-')
        || ' W, budget ' || coalesce((r.budget_mw / 1000)::text, '-') || ' W ' || coalesce(r.budget_rule, '') || ', limits '
        || (SELECT string_agg((enforced_limit_mw / 1000)::text, ' ' ORDER BY uuid) FROM gpus WHERE removed_at IS NULL)
      FROM supply_readings r WHERE r.error IS NULL ORDER BY r.id DESC LIMIT 1" 2>/dev/null || true
  fi
  sleep 5
done
[[ "${done_}" == t ]] || fail "the replay did not cover ${HOURS} site hours in ten minutes"
until=$(sql "SELECT recorded_at FROM supply_readings
  WHERE recorded_at >= '${since}' AND error IS NULL AND site_time >= '${end}' ORDER BY id LIMIT 1")
[[ -n "${until}" ]] || fail "no good reading at or after the end of the run"
exported=$("${CTL[@]}" export -from "$(utc "${since}")" -to "$(utc "${until}")" -label grid \
  -sim-url http://wattplane-sim.wattplane:8020 -out "${EXPORTS}/grid") || fail "wattplane-ctl export failed"
echo "demo-grid: ${exported}"
post /replay/stop '{}' >/dev/null || fail "POST /replay/stop failed"

echo "== The report"
"${CTL[@]}" report -html - "${EXPORTS}/grid" >"${OUT}/report.html" || fail "wattplane-ctl report -html failed"
grep -q '</html>' "${OUT}/report.html" || fail "${OUT}/report.html is not a whole page"
"${CTL[@]}" report "${EXPORTS}/grid" >"${OUT}/grid.txt" || fail "wattplane-ctl report failed"
cat "${OUT}/grid.txt"
echo
# "readings over the connection limit  N  of M with a limit", and the
# budget's row: "N of M" readings over it.
read -r over_limit limit_readings < <(sed -n 's/^readings over the connection limit  *\([0-9][0-9]*\)  *of \([0-9][0-9]*\) with a limit.*/\1 \2/p' "${OUT}/grid.txt" | head -1)
read -r over readings < <(sed -n "s/^  *${BUDGET_ID} (demo)  .*  \([0-9][0-9]*\) of \([0-9][0-9]*\)  .*/\1 \2/p" "${OUT}/grid.txt" | head -1)
dark_lines=$(grep -c '^dark time' "${OUT}/grid.txt" || true)

# What the rows say of the time between the limits settling and the budget:
# the samples of each class against the GPUs' own limits, and the readings.
read -r firm_lowered flexible_at_edge highest_total < <(sql "
  WITH w AS (
    SELECT s.gpu_uuid, s.enforced_limit_mw, g.min_limit_mw, g.max_limit_mw, coalesce(s.workload_class, 0) = 1 AS firm
    FROM gpu_samples s JOIN gpus g ON g.uuid = s.gpu_uuid, outside_budgets b
    WHERE b.id = ${BUDGET_ID} AND s.recorded_at >= '${settled}' AND s.recorded_at < b.received_at)
  SELECT count(*) FILTER (WHERE firm AND enforced_limit_mw < max_limit_mw),
         count(*) FILTER (WHERE NOT firm AND (enforced_limit_mw <= min_limit_mw OR enforced_limit_mw >= max_limit_mw)),
         (((SELECT sum(base_power_mw) FROM nodes)
           + (SELECT coalesce(sum(m), 0) FROM (SELECT max(enforced_limit_mw) AS m FROM w GROUP BY gpu_uuid) x)) / 1000)::bigint
  FROM w")
read -r meter_readings wrong_readings < <(sql "SELECT count(*),
    count(*) FILTER (WHERE other_load_mw IS NULL OR connection_limit_mw IS DISTINCT FROM ${LIMIT_W} * 1000
      OR available_now_mw <> greatest(connection_limit_mw - other_load_mw, 0))
  FROM supply_readings WHERE recorded_at >= '${since}' AND recorded_at <= '${until}' AND error IS NULL")
read -r plan_over raised < <(sql "SELECT
    (SELECT count(*) FROM supply_readings WHERE outside_budget_id = ${BUDGET_ID} AND error IS NULL AND budget_mw > outside_budget_mw),
    (SELECT count(*) FROM decisions d, outside_budgets b WHERE b.id = ${BUDGET_ID} AND d.decided_at > b.valid_until
       AND d.decided_at <= b.valid_until + interval '60 seconds' AND d.new_limit_mw > d.old_limit_mw AND d.reason <> 'outside_budget')")

check "1: no reading was over the connection limit of ${LIMIT_W} W: ${over_limit:-?} of ${limit_readings:-?} in the report" \
  "${over_limit:-1} = 0 AND ${limit_readings:-0} > 0"
check "1: every reading of the run is a meter's, with the limit and what it leaves: ${meter_readings} readings, ${wrong_readings} without" \
  "${meter_readings:-0} > 0 AND ${wrong_readings:-1} = 0"
check "1: the meter's readings carry the rule ${meter_rule}: other load ${meter_other} W, connection limit ${meter_limit} W, ${meter_left} W left for compute" \
  "'${meter_rule}' = 'supply' AND ${meter_other:--1} = 0 AND ${meter_limit:--1} = ${LIMIT_W} AND ${meter_left:--1} = ${LIMIT_W}"
check "1: every firm GPU stayed at its highest limit (${firm_lowered} firm samples under it)" \
  "${firm_lowered:-1} = 0"
check "1: the flexible GPUs share the rest: they enforce ${flexible_low} W to ${flexible_high} W, between their lowest and highest limit (${flexible_at_edge} samples at either), and compute is limited to ${settled_w} W of the ${LIMIT_W} W" \
  "${flexible_at_edge:-1} = 0 AND ${settled_w:-0} BETWEEN ${LIMIT_W} - ${SLACK_W} AND ${LIMIT_W} AND ${highest_total:-999999} <= ${LIMIT_W}"
if [[ "${dark_lines}" == 0 ]]; then
  ok "1: the report of a run on a grid connection has no dark time"
else
  bad "1: the report of a run on a grid connection prints dark time"
fi
check "2: with the budget in force compute was limited to ${met_w} W, at or under the ${BUDGET_W} W" \
  "${met_w:-999999} <= ${BUDGET_W}"
check "2: no reading in force was over the budget: ${over:-?} of ${readings:-?} in the report, and the plan was above it on ${plan_over} readings" \
  "${over:-1} = 0 AND ${readings:-0} > 0 AND ${plan_over:-1} = 0"
if grep -Eq '^met +yes' <<<"${status_out}"; then
  ok "2: budget status says: $(grep '^met ' <<<"${status_out}" | tr -s ' ')"
else
  bad "2: budget status does not say that the budget is met"
fi
check "2: after ${BUDGET_TO} compute was limited to ${after_w} W, above the ${met_w} W it was held to, by the rule ${after_rule}; ${raised} decisions raised a limit" \
  "${after_w:-0} > ${BUDGET_W} AND ${after_w:-0} > ${met_w:-999999} AND ${after_w:-999999} <= ${LIMIT_W} AND '${after_rule}' = 'supply' AND ${raised:-0} > 0"

echo
echo "== The site held at ${HELD_AT}: a connection limit of ${ROOMY_W} W"
"${CTL[@]}" set "site.connection_limit=${ROOMY_W}" >/dev/null || fail "could not store site.connection_limit"
started=$(sql "SELECT now()")
play 1 "${HELD_AT}" "${ROOMY_W}"
since=$(first_meter_reading "${started}")
[[ -n "${since}" ]] || fail "the site controller has no reading of the meter after two minutes"

# 3. A limit above the fleet's full draw.
wait_for 90 "with a connection limit of ${ROOMY_W} W, the GPUs did not go to their highest limit" \
  "SELECT count(*) = ${WANT_GPUS} AND bool_and(enforced_limit_mw = max_limit_mw) FROM gpus WHERE removed_at IS NULL"
check "3: with a connection limit of ${ROOMY_W} W every GPU is at its highest limit: compute is limited to $(limited_w) W, the fleet's full draw" \
  "(${LIMITED_SQL}) = ${FULL_W} * 1000 AND (SELECT connection_limit_mw = ${ROOMY_W} * 1000 AND budget_rule = 'supply' ${LAST_METER})"

# 4. No connection limit stored.
echo "== The same site with no connection limit"
mark=$(sql "SELECT coalesce(max(id), 0) FROM decisions")
log_from=$(date -u +%Y-%m-%dT%H:%M:%SZ)
"${CTL[@]}" set site.connection_limit= >/dev/null || fail "could not remove site.connection_limit"
# Every GPU the controller moved enforces the limit of its newest such
# decision. A GPU that was at the safe limit already gets none.
wait_for 60 "with no connection limit stored, the GPUs did not go to the safe limit with the reason connection_limit_missing" \
  "SELECT count(*) = ${WANT_GPUS} AND count(d.new_limit_mw) > 0
     AND bool_and(g.enforced_limit_mw = coalesce(d.new_limit_mw, g.desired_limit_mw, g.enforced_limit_mw))
   FROM gpus g LEFT JOIN LATERAL (SELECT new_limit_mw FROM decisions
     WHERE gpu_uuid = g.uuid AND id > ${mark} AND reason = 'connection_limit_missing' ORDER BY id DESC LIMIT 1) d ON true
   WHERE g.removed_at IS NULL"
safe_w=$(limited_w)
read -r missing_rule missing_limit < <(sql "SELECT coalesce(budget_rule, '-'), coalesce(connection_limit_mw::text, '-') ${LAST_METER}")
check "4: with no connection limit stored every GPU went to the safe limit with the reason connection_limit_missing: compute is limited to ${safe_w} W, the reading's rule is ${missing_rule}" \
  "'${missing_rule}' = 'connection_limit_missing' AND '${missing_limit}' = '-' AND ${safe_w:-999999} < ${FULL_W}"
# The log says why once, not on every reading: twenty seconds more of
# readings add no second line.
sleep 20
logged=$("${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --since-time "${log_from}")
said=$(grep -c 'connection limit missing' <<<"${logged}" || true)
if [[ "${said}" == 1 ]]; then
  ok "4: the site controller's log says why, once: $(grep 'connection limit missing' <<<"${logged}" | cut -c1-160)"
else
  bad "4: the site controller's log says \"connection limit missing\" ${said} times, want once"
fi

# The console says why, on the Replay page of the site.
sign_in
code=$(status GET /replay)
[[ "${code}" == 200 ]] || fail "GET /replay: status ${code}, want 200"
if grep -q 'data-limit-missing' "${WORK}/body" && says "No grid connection is stored, so every GPU is held at its safe limit."; then
  ok "4: the console's Replay page says why: \"No grid connection is stored, so every GPU is held at its safe limit.\""
else
  bad "4: the console's Replay page does not say that no grid connection is stored: $(text | cut -c1-300)"
fi
post /replay/stop '{}' >/dev/null || fail "POST /replay/stop failed"

echo
echo "== From the console alone: the EV charging site, a run with an external cap, the result"
# 6. The Site page stores the site that is open.
[[ -n "${NAME_BEFORE}" ]] || fail "no site is open in the console: the settings hold no site.name"
code=$(status GET /site)
[[ "${code}" == 200 ]] || fail "GET /site: status ${code}, want 200"
says "Grid connection" && says "Charger peak" || fail "the Site page has no fields \"Grid connection\" and \"Charger peak\": $(text | cut -c1-300)"
code=$(status POST /site --data-urlencode "token=$(token)" --data-urlencode "name=${NAME_BEFORE}" \
  --data-urlencode "limit=$(awk -v w="${LIMIT_W}" 'BEGIN { print w / 1000 }')" --data-urlencode "peak_kw=${CONSOLE_PEAK_KW}")
[[ "${code}" == 303 && "$(location)" == "/site?saved=1" ]] \
  || fail "Save on the Site page: status ${code} to \"$(location)\", want 303 to /site?saved=1: $(text | cut -c1-300)"
if [[ "$(stored site.kind)" == grid && "$(stored site.place)" == shared && "$(stored site.connection_limit)" == "${LIMIT_W}" \
  && "$(stored site.other_load_peak)" == "$((CONSOLE_PEAK_KW * 1000))" ]]; then
  ok "6: the Site page stored a grid connection of ${LIMIT_W} W and a charger peak of $((CONSOLE_PEAK_KW * 1000)) W"
else
  bad "6: the Site page stored site.kind=$(stored site.kind), site.place=$(stored site.place), site.connection_limit=$(stored site.connection_limit) and site.other_load_peak=$(stored site.other_load_peak), want grid, shared, ${LIMIT_W} and $((CONSOLE_PEAK_KW * 1000))"
fi

code=$(status GET "/replay?day=${CONSOLE_DAY}&speed=${CONSOLE_SPEED}")
[[ "${code}" == 200 ]] || fail "GET /replay: status ${code}, want 200"
if says "Charger data" && says "Typical weekday" && grep -qF "data-day=\"${CONSOLE_DAY}\" aria-current=\"true\"" "${WORK}/body" \
  && says "Grid connection $(awk -v w="${LIMIT_W}" 'BEGIN { print w / 1000 }') kW"; then
  ok "6: the Replay page lists the days of charger load, with the typical weekday chosen under the grid connection"
else
  bad "6: the Replay page of the EV charging site: $(text | cut -c1-400)"
fi
code=$(status POST /replay/start --data-urlencode "token=$(token)" --data-urlencode "day=${CONSOLE_DAY}" \
  --data-urlencode "speed=${CONSOLE_SPEED}" \
  --data-urlencode "budget=on" --data-urlencode "budget_from=${BUDGET_FROM}" --data-urlencode "budget_to=${BUDGET_TO}" \
  --data-urlencode "budget_w=${BUDGET_W}")
[[ "${code}" == 303 && "$(location)" == "/replay/run" ]] \
  || fail "Start replay: status ${code} to \"$(location)\", want 303 to /replay/run: $(text | cut -c1-300)"
[[ "$(last_run "site_kind || ' ' || trace || ' ' || outcome")" == "grid ${CONSOLE_DAY} running" ]] \
  || fail "the newest run is \"$(last_run "site_kind || ' ' || trace || ' ' || outcome")\", want \"grid ${CONSOLE_DAY} running\""
code=$(status GET /replay/run)
[[ "${code}" == 200 ]] || fail "GET /replay/run: status ${code}, want 200"
for want in "Charger load" "Available to GPUs" "GPU power" "Overshoots"; do
  says "${want}" || bad "6: the Running page has no figure \"${want}\""
done
if main_says "Battery" || main_says "Solar"; then
  bad "6: the Running page of an EV charging site shows the sun or the battery"
fi
echo "demo-grid: waiting for the run started from the console, $((86400 / CONSOLE_SPEED / 60)) minutes"
waited=0
while [[ "$(last_run outcome)" == running ]]; do
  ((waited < 86400 / CONSOLE_SPEED + 180)) || fail "the run started from the console is still going after ${waited} s"
  sleep 10
  waited=$((waited + 10))
done
[[ "$(last_run outcome)" == finished ]] || fail "the run ended as \"$(last_run outcome)\" (\"$(last_run failure)\"), want finished"
read -r run_shoots run_longest run_limit run_budget_over run_budget < <(last_run "coalesce(overshoots, -1), coalesce(round(longest_over_wall_seconds::numeric, 1), -1), coalesce(limit_readings, -1), over_budget_readings, budget_readings")
code=$(status GET /results)
[[ "${code}" == 200 ]] || fail "GET /results after the run: status ${code}, want 200"
if [[ "$(exact over)" == "${run_shoots}" && "${run_limit}" -gt 0 ]] && grep -q 'data-card="share"' "${WORK}/body" \
  && grep -q 'data-chart' "${WORK}/body" && says "Typical weekday"; then
  ok "6: the Results page shows the run as it was kept: ${run_shoots} overshoots, the longest ${run_longest} s, $(exact energy) kWh to the GPUs, $(exact firm) kWh to firm work, $(exact share)% of the spare capacity used"
else
  bad "6: the Results page does not show the run as it was kept (${run_shoots} overshoots): $(text | cut -c1-400)"
fi
# A limit is lowered after the reading that shows the charger load rise,
# so a run has overshoots. Each must be back under within 10 seconds.
if awk -v s="${run_longest}" 'BEGIN { exit !(s >= 0 && s <= 10) }' && grep -q 'data-verdict="good"' "${WORK}/body" && says "Limit held"; then
  ok "6: every overshoot of the console's run was back under the limit within 10 s, and the Results page says \"Limit held\""
else
  bad "6: the longest overshoot of the console's run was ${run_longest} s, or the Results page does not say \"Limit held\": $(text | cut -c1-300)"
fi
if grep -q 'data-card="dark"' "${WORK}/body" || grep -q 'data-card="charge"' "${WORK}/body" || says "Best fixed cap"; then
  bad "6: the Results page of an EV charging site shows downtime, charge or the fixed-cap comparison"
fi
check "6: the run's external cap was in force on ${run_budget} readings, ${run_budget_over} of them over it" \
  "${run_budget:-0} > 0 AND ${run_budget_over:-1} = 0"

echo
echo "== Back to solar and battery"
# 5. The connection limit stays stored: a solar site does not read it.
"${CTL[@]}" set site.kind=solar_battery site.place=solar_battery >/dev/null || fail "could not store site.kind=solar_battery"
if [[ "${WATTPLANE_DEMO_GRID_SOLAR:-}" == skip ]]; then
  echo "demo-grid: check 5 left out: WATTPLANE_DEMO_GRID_SOLAR=skip"
elif hack/demo/demo.sh; then
  ok "5: switched back to solar and battery, make demo passes"
else
  bad "5: switched back to solar and battery, make demo fails"
fi

echo
echo "== The settings are put back, and no budget is in force"
restore

echo "demo-grid: the report is ${OUT}/report.html and ${OUT}/grid.txt; the export is in the inventory manager's pod under ${EXPORTS}"
exit "${verdict}"
