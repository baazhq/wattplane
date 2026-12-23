#!/usr/bin/env bash
# Runs replays from the web console on the cluster made by hack/kind-up.sh,
# over HTTP the way a browser would. Written for any fleet: every number
# is from the fleet's file in deploy/kind/fleets. It checks:
#
#   1. the Replay page of the solar site "Rooftop" lists the recorded day
#      and the three-day run;
#   2. "Stop replay" right after a start, and again some site hours in, ends
#      the run as stopped, ends the simulator's replay and puts the three
#      settings back;
#   3. "Start replay" stores controller.battery_until and
#      controller.ready_by for the day and clears controller.hold_limit,
#      and a second start during a run is refused;
#   4. the recorded day at each of the three speeds ("10 min", "5 min",
#      "20 min") runs to its end with the page following it, is kept as a
#      finished run of 24 site hours with no reading over budget, and the
#      three settings are back as they were;
#   5. the three-day run does the same over 72 site hours, with no dark
#      time.
#   6. after each of those runs the Results page shows its result: "No
#      downtime"; the numbers wattplane-ctl report prints for an export of the
#      run's window, from its first reading to its last; the two
#      calculated rows as POST /hold answers them; and on the GPUs page
#      every GPU's lowest limit of the run.
#
# A little over an hour. Needs docker, kind, kubectl, helm and curl. Brings
# the cluster up if it is not (hack/kind-up.sh bare, the default fleet or
# WATTPLANE_FLEET), and wants the simulator on its scenarios, as kind-up
# leaves it.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18091}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
# The two runs, files in the simulator's image, and their names on the page.
DAY="aemo-solar-2019-09-07.csv"
DAY_NAME="Sunny day"
DAYS="aemo-solar-2019-09-07-three-days.csv"
DAYS_NAME="Sunny day, then two weaker days"
# The solar site the console makes on the kind cluster (seed_demo_sites).
SITE_NAME="Rooftop"
BMC_POWER_URL="http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics"
KEYS="'controller.hold_limit', 'controller.battery_until', 'controller.ready_by'"
# The controller's reserve margin (reserve_margin_pct of
# deploy/kind/wattplane.yaml).
MARGIN_PCT=10
# The day scales of the three-day run, as its file has them.
DAYS_SCALES="100, 54, 45, 100"
# Where the exports are written: in the inventory manager's pod.
EXPORTS=/tmp/wattplane-console-check
KCTL=(kubectl --context "kind-${CLUSTER}")
CTL=("${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- /usr/local/bin/wattplane-ctl)
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
SIM="/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy"

# The fleet: the cluster's own, or the one kind-up is about to make. Its
# file gives the servers, the GPUs, a GPU's range of limits, what every
# server draws without its GPUs and the solar site's peak.
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-console-replay any
NODES="${SERVERS}"
MIN_W="${GPU_MIN_W}"
FULL_W="${GPU_MAX_W}"
HALF_GPUS=$((WANT_GPUS / 2))

# What "Start replay" stores for the recorded day: the quarter hour after
# the sun first gives the fleet's full draw, and two hours before it last
# does, on a quarter hour. Worked out here from the day's file the way
# hack/demo/solartrace prints them.
day_times() {
  awk -F, -v share="$(awk -v f="${FLEET_FULL_W}" -v p="${SOLAR_PV_W}" 'BEGIN { printf "%.6f", f / p }')" '
    $1 ~ /^[0-9]+$/ && $2 + 0 >= share { if (first == "") first = $1; last = $1 }
    END {
      q = 900; u = int((first + q - 1) / q) * q; r = int((last - 7200) / q) * q
      printf "%02d:%02d %02d:%02d\n", u / 3600, u % 3600 / 60, r / 3600, r % 3600 / 60
    }' "testdata/traces/${DAY}"
}
TIMES=$(day_times)
BATTERY_UNTIL="${TIMES% *}"
READY_BY="${TIMES#* }"

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARD_PID=""
GOING=""

cleanup() {
  if [[ -n "${GOING}" ]]; then
    stop_replay >/dev/null 2>&1 || true
  fi
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  rm -rf "${WORK}"
}
trap cleanup EXIT

sql() {
  "${PSQL[@]}" -At -c "$1"
}
fail() {
  echo "check-console-replay: FAILED: $1" >&2
  echo "-- the runs the console kept:" >&2
  "${PSQL[@]}" -c "SELECT id, trace, speed, days, outcome, failure, started_at, ended_at, first_site_time, last_site_time,
    readings, dark_seconds, lowest_charge_pct, budget_readings, over_budget_readings FROM replay_runs ORDER BY id" >&2 || true
  echo "-- the three settings:" >&2
  settings >&2 || true
  echo "-- the simulator:" >&2
  "${KCTL[@]}" get --raw "${SIM}/state" >&2 || true
  echo "-- the running page:" >&2
  live >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-console --tail 30 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  exit 1
}

# forward starts the forwarded port, again if it has gone: a forward does
# not always live for an hour.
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
# text prints the page in ${WORK}/body as its words, on one line.
text() {
  sed 's/<[^>]*>/ /g' "${WORK}/body" | tr -s ' \n\r\t' ' '
}
# live prints the words of the running page's part that the page asks for
# every 2 seconds, or nothing when no run is going.
live() {
  status GET /replay/run/live >/dev/null
  text
}

# percent_done prints how far the running page says the replay is, in
# percent.
percent_done() {
  status GET /replay/run/live >/dev/null
  grep -o 'aria-valuenow="[0-9]*"' "${WORK}/body" | head -1 | tr -dc 0-9
}
# open_site NAME opens the site of that name from the Sites page.
open_site() {
  local id code
  status GET /sites >/dev/null
  id=$(tr '\n' ' ' <"${WORK}/body" | sed 's/<article /\n<article /g' | grep -F "aria-label=\"Open $1\"" \
    | grep -o 'data-site="[0-9]*"' | head -1 | tr -dc 0-9)
  [[ -n "${id}" ]] || fail "the Sites page has no site named \"$1\": $(text | cut -c1-300)"
  code=$(status POST /sites/open --data-urlencode "token=$(token)" --data-urlencode "site=${id}")
  [[ "${code}" == "303" && "$(location)" == "/replay" ]] \
    || fail "Open $1: status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
}
settings() {
  sql "SELECT key || '=' || value FROM settings WHERE key IN (${KEYS}) ORDER BY key"
}
setting() {
  sql "SELECT value FROM settings WHERE key = '$1'"
}
# last_run COLUMN prints one column of the newest run.
last_run() {
  sql "SELECT $1 FROM replay_runs ORDER BY id DESC LIMIT 1"
}
sim_running() {
  "${KCTL[@]}" get --raw "${SIM}/state" | sed -n 's/^ *"running": \([a-z]*\),\{0,1\}$/\1/p' | head -1
}
# start_replay FILE SPEED presses "Start replay" and prints the status.
start_replay() {
  status GET "/replay?day=$1&speed=$2" >/dev/null
  status POST /replay/start --data-urlencode "token=$(token)" \
    --data-urlencode "day=$1" --data-urlencode "speed=$2"
}
# stop_replay presses "Stop replay" and prints the status.
stop_replay() {
  status GET /replay/run >/dev/null
  status POST /replay/stop --data-urlencode "token=$(token)"
}
# begin FILE SPEED starts a replay and checks that the running page opens
# and a run is kept as running.
begin() {
  local code
  code=$(start_replay "$1" "$2")
  [[ "${code}" == "303" && "$(location)" == "/replay/run" ]] \
    || fail "Start replay of $1 at speed $2: status ${code} to \"$(location)\", want 303 to /replay/run: $(text)"
  GOING="yes"
  [[ "$(last_run "trace || ' ' || speed || ' ' || outcome")" == "$1 $2 running" ]] \
    || fail "the newest run is \"$(last_run "trace || ' ' || speed || ' ' || outcome")\", want \"$1 $2 running\""
}
# ended OUTCOME checks what every end of a run leaves: the run kept with
# that outcome, no replay on the simulator, the three settings as they
# were before the first run, and the Replay page open again.
ended() {
  local code
  [[ "$(last_run outcome)" == "$1" ]] || fail "the run ended as \"$(last_run outcome)\" (\"$(last_run failure)\"), want $1"
  GOING=""
  [[ "$(last_run 'ended_at IS NOT NULL')" == "t" ]] || fail "the run that ended has no end time"
  [[ "$(sim_running)" == "false" ]] || fail "the simulator is still replaying after the run ended"
  [[ "$(settings)" == "${SETTINGS_BEFORE}" ]] \
    || fail "the three settings after the run are \"$(settings | tr '\n' ' ')\", before the first run they were \"$(echo "${SETTINGS_BEFORE}" | tr '\n' ' ')\""
  code=$(status GET /replay)
  [[ "${code}" == "200" ]] || fail "GET /replay after the run ended: status ${code}, want 200"
  code=$(status GET /replay/run/live)
  [[ "${code}" == "204" ]] || fail "GET /replay/run/live after the run ended: status ${code}, want 204"
}
# stop_and_check presses "Stop replay" and checks the end.
stop_and_check() {
  local code
  code=$(stop_replay)
  [[ "${code}" == "303" && "$(location)" == "/replay" ]] \
    || fail "Stop replay: status ${code} to \"$(location)\", want 303 to /replay"
  ended stopped
}
# run_to_end FILE SPEED DAYS starts a replay and follows it on the page to
# its end: the page's progress never goes back, and the run finishes within
# its time at that speed and three minutes.
run_to_end() {
  local file="$1" speed="$2" days="$3" hours=$(( $3 * 24 )) seen=0 got="" waited=0
  local limit=$(( $3 * 86400 / $2 + 180 ))
  begin "${file}" "${speed}"
  while [[ "$(last_run outcome)" == "running" ]]; do
    (( waited < limit )) || fail "the run of ${file} at speed ${speed} is still going after ${limit} s"
    got=$(percent_done)
    if [[ -n "${got}" ]]; then
      (( got >= seen )) || fail "the page went from ${seen}% to ${got}% of the replay"
      seen="${got}"
    fi
    sleep 10
    waited=$(( waited + 10 ))
  done
  ended finished
  (( seen >= 85 )) || fail "the page was last seen at ${seen}% of the replay: it did not follow the run to its end"
  [[ "$(last_run "EXTRACT(EPOCH FROM last_site_time - first_site_time) >= ${hours} * 3600")" == "t" ]] \
    || fail "the run holds $(last_run 'last_site_time - first_site_time') of site time, want ${hours} hours"
  [[ "$(last_run 'readings > 0 AND budget_readings > 0')" == "t" ]] || fail "the finished run has no numbers"
  echo "check-console-replay: ${file} at speed ${speed}: $(last_run "readings || ' readings, ' || round((gpu_energy_wh / 1000)::numeric, 1) || ' kWh to the GPUs, ' || dark_seconds || ' s dark, lowest charge ' || lowest_charge_pct || '%, ' || over_budget_readings || ' of ' || budget_readings || ' readings over budget'")"
}

# hold BODY prints the simulator's answer to POST /hold.
hold() {
  printf '%s' "$1" >"${WORK}/hold.json"
  "${KCTL[@]}" create --raw "${SIM}/hold" -f "${WORK}/hold.json"
}
# field NAME prints one field of an answer read on standard input.
field() {
  sed -n "s/^ *\"$1\": \"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}\$/\1/p" | head -1
}
# exact CARD prints the number a card of the Results page in ${WORK}/body
# carries as wattplane-ctl report prints it.
exact() {
  grep -o "data-card=\"$1\" data-exact=\"[^\"]*\"" "${WORK}/body" | head -1 | sed 's/.*data-exact="//; s/"$//'
}
# reported LINE prints the first number on the line of ${WORK}/report
# that starts with LINE.
reported() {
  sed -n "s/^$1  *\([0-9][0-9.]*\).*/\1/p" "${WORK}/report" | head -1
}
# tenth NUMBER writes a number the way the pages do: one decimal, and none
# when it is zero ("33.9", "34").
tenth() {
  awk -v v="$1" 'BEGIN { s = sprintf("%.1f", v); sub(/\.0$/, "", s); print s }'
}
# kwh WH writes watt-hours the way the result does: "66.4 kWh".
kwh() {
  awk -v v="$1" 'BEGIN { printf "%.1f kWh", v / 1000 }'
}
# check_result FILE SPEED DAYS SCALES HEADLINE checks the Results page and
# the GPUs page against the run that just finished.
check_result() {
  local file="$1" speed="$2" days="$3" scales="$4" headline="$5"
  local code id window from to body best full limit dark at want got
  id=$(last_run id)
  code=$(status GET /results)
  [[ "${code}" == "200" ]] || fail "GET /results after the run: status ${code}, want 200"
  grep -q 'data-verdict="good"' "${WORK}/body" && text | grep -qF "${headline}" \
    || fail "the Results page does not say \"${headline}\" in its good colour: $(text | cut -c1-400)"
  [[ "$(exact dark)" == "0.00" ]] || fail "the Results page shows $(exact dark) hours of downtime, want 0.00"
  grep -q 'data-run-tag[^>]*>Simulation<' "${WORK}/body" || fail "the Results page's run line has no \"Simulation\" tag"
  text | grep -qE "${WANT_GPUS} × [A-Za-z0-9 -]+\. One day replayed in " \
    || fail "the Results page's run line does not name the GPUs and the speed: $(text | grep -o 'Simulation.\{0,80\}' | head -1)"
  cp "${WORK}/body" "${WORK}/overview"

  # The run's window: from the time its first reading was read to the
  # time its last was, which is how readings are listed.
  window=$(sql "SELECT to_char(min(s.read_at) AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') || ' ' ||
      to_char((max(s.read_at) + interval '1 microsecond') AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')
    FROM supply_readings s JOIN replay_runs r ON r.id = ${id}
    WHERE s.recorded_at >= r.started_at AND s.recorded_at <= r.ended_at AND s.site_time IS NOT NULL AND s.error IS NULL")
  from="${window% *}"
  to="${window#* }"
  "${CTL[@]}" export -from "${from}" -to "${to}" -label "run-${id}" -out "${EXPORTS}/run-${id}" >/dev/null \
    || fail "wattplane-ctl export of run ${id} failed"
  "${CTL[@]}" report "${EXPORTS}/run-${id}" >"${WORK}/report" || fail "wattplane-ctl report of run ${id} failed"
  cp "${WORK}/overview" "${WORK}/body"
  for pair in "dark:dark time, site hours" "energy:GPU energy delivered, kWh" "firm:  firm" "charge:lowest charge"; do
    got=$(exact "${pair%%:*}")
    want=$(reported "${pair#*:}")
    [[ -n "${want}" && "${got}" == "${want}" ]] \
      || { cat "${WORK}/report" >&2; fail "run ${id}: the Results page's \"${pair%%:*}\" is ${got}, wattplane-ctl report prints ${want}"; }
  done
  at=$(grep -o 'data-at-utc="[^"]*"' "${WORK}/body" | head -1 | sed 's/.*="//; s/"$//')
  grep -q "^lowest charge .* at ${at}\$" "${WORK}/report" \
    || { cat "${WORK}/report" >&2; fail "run ${id}: the Results page has the lowest charge at ${at} UTC, the report does not"; }

  # The two calculated rows: what POST /hold answers for the same days,
  # site, fleet and margin.
  body="\"trace\": \"${file}\", \"speed\": ${speed}, \"start\": \"14:00\", \"days\": ${days}, \"gpus\": ${WANT_GPUS}, \"base_w\": $((NODES * NODE_BASE_W)), \"min_w\": ${MIN_W}, \"max_w\": ${FULL_W}, \"margin_pct\": ${MARGIN_PCT}"
  [[ -n "${scales}" ]] && body="${body}, \"day_scale_pct\": [${scales}]"
  best=$(hold "{${body}}") || fail "POST /hold for the best fixed limit failed"
  full=$(hold "{${body}, \"limit_w\": ${FULL_W}}") || fail "POST /hold at ${FULL_W} W failed"
  [[ "$(field found <<<"${best}")" == "true" ]] || fail "POST /hold finds no best fixed limit: ${best}"
  limit=$(field limit_w <<<"${best}")
  want="Best fixed cap, ${limit} W per GPU $(kwh "$(field gpu_energy_wh <<<"${best}")") 0 h"
  text | grep -qF "${want}" || fail "run ${id}: the Results page has no row \"${want}\": $(text | sed 's/.*three ways//' | cut -c1-300)"
  dark=$(field dark_hours <<<"${full}")
  want="Full power $(kwh "$(field gpu_energy_wh <<<"${full}")") $(tenth "${dark}") h"
  text | grep -qF "${want}" || fail "run ${id}: the Results page has no row \"${want}\": $(text | sed 's/.*three ways//' | cut -c1-300)"
  text | grep -qF "At full power: $(tenth "${dark}") h down" \
    || fail "run ${id}: the Results page does not say that full power is down for $(tenth "${dark}") hours"

  # The GPUs page: each GPU's limit now and its lowest of the run.
  got=$(curl -sS -b "${JAR}" "${BASE}/gpus/live" | tr '\n' ' ' | sed 's/<\/tr>/\n/g' | sed 's/<[^>]*>/ /g' | tr -s ' ' \
    | grep -cE '^ ?GPU [0-9]+ .* [0-9]+ W [0-9]+ W ?$' || true)
  [[ "${got}" == "${WANT_GPUS}" ]] || fail "run ${id}: ${got} GPUs show a lowest limit of the last replay on the GPUs page, want ${WANT_GPUS}"
  echo "check-console-replay: OK: the Results page of run ${id}: $(reported 'GPU energy delivered, kWh') kWh as the report has it; best fixed limit ${limit} W, $(kwh "$(field gpu_energy_wh <<<"${best}")"); full power dark $(tenth "${dark}") h"
}

# wait_for WHAT SQL waits up to two minutes for SQL to give "t".
wait_for() {
  local got=""
  for _ in $(seq 1 60); do
    got=$(sql "$2" 2>/dev/null || true)
    [[ "${got}" == t ]] && return 0
    sleep 2
  done
  fail "$1"
}

echo "== The cluster"
if ! kind get clusters 2>/dev/null | grep -qx "${CLUSTER}" \
  || ! "${KCTL[@]}" -n wattplane get deployment wattplane-console >/dev/null 2>&1; then
  hack/kind-up.sh bare
fi
# The site may be up with no node agents: make kind-up starts none.
hack/kind-up.sh agents >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-inventory-manager --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-controller --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m >/dev/null

echo "== The workloads: ${HALF_GPUS} firm pods and ${HALF_GPUS} flexible ones, one GPU each"
# The mixed sample pods of make kind-up hold the GPUs: the all-busy set
# takes their place.
hack/demo/usage.sh busy >/dev/null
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
  "SELECT count(*) = ${NODES} AND bool_and(base_power_mw = ${NODE_BASE_W} * 1000) FROM nodes"
wait_for "the GPUs are not all busy, ${HALF_GPUS} firm and ${HALF_GPUS} flexible" \
  "SELECT count(*) = ${WANT_GPUS} AND count(*) FILTER (WHERE workload_class = 1) = ${HALF_GPUS}
     AND count(*) FILTER (WHERE workload_class = 2) = ${HALF_GPUS} AND bool_and(utilization_pct = 100)
   FROM gpus WHERE removed_at IS NULL AND sampled_at > now() - interval '10 seconds'"

forward
[[ "$(sim_running)" == "false" ]] || fail "the simulator is replaying before the check starts"
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'")" == "0" ]] || fail "a run is going before the check starts"
SETTINGS_BEFORE=$(settings)

status GET /sign-in >/dev/null
code=$(status POST /sign-in --data-urlencode "token=$(token)" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
[[ "${code}" == "303" && "$(location)" == "/sites" ]] || fail "sign-in: status ${code} to \"$(location)\", want 303 to /sites"
open_site "${SITE_NAME}"

echo "== Check: the Replay page lists the recorded day and the three-day run"
code=$(status GET /replay)
[[ "${code}" == "200" ]] || fail "GET /replay: status ${code}, want 200"
for want in "Replay a day" "${DAY_NAME}" "${DAYS_NAME}" "3 days" "20 min" "10 min" "5 min" "Start replay"; do
  text | grep -qF "${want}" || fail "the Replay page does not say \"${want}\""
done
text | grep -qF "sample-day" && fail "the Replay page lists the test file sample-day.csv"
echo "check-console-replay: OK: the Replay page"

echo "== Check: Stop replay right after a start"
begin "${DAY}" 144
stop_and_check
echo "check-console-replay: OK: stopped at once, settings back"

echo "== Check: Start replay stores the day's settings, and a second start is refused"
begin "${DAY}" 144
[[ "$(setting controller.battery_until)" == "${BATTERY_UNTIL}" ]] \
  || fail "controller.battery_until is \"$(setting controller.battery_until)\" during the run, want ${BATTERY_UNTIL}"
[[ "$(setting controller.ready_by)" == "${READY_BY}" ]] \
  || fail "controller.ready_by is \"$(setting controller.ready_by)\" during the run, want ${READY_BY}"
[[ -z "$(setting controller.hold_limit)" ]] || fail "controller.hold_limit is \"$(setting controller.hold_limit)\" during the run, want none"
[[ "$(sim_running)" == "true" ]] || fail "the simulator is not replaying after Start replay"
# The token of the running page: the Replay page is not shown during a run.
status GET /replay/run >/dev/null
code=$(status POST /replay/start --data-urlencode "token=$(token)" \
  --data-urlencode "day=${DAYS}" --data-urlencode "speed=288")
[[ "${code}" == "409" ]] || fail "a second Start replay during a run: status ${code}, want 409"
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'")" == "1" ]] || fail "the refused start left a second run"
[[ "$(last_run "trace || ' ' || speed")" == "${DAY} 144" ]] || fail "the refused start changed the run to \"$(last_run "trace || ' ' || speed")\""
echo "check-console-replay: OK: battery_until ${BATTERY_UNTIL}, ready_by ${READY_BY}, second start refused"

echo "== Check: Stop replay some site hours in"
for _ in $(seq 1 60); do
  got=$(percent_done)
  [[ -n "${got}" ]] && (( got >= 12 )) && break
  sleep 5
done
[[ -n "${got}" ]] && (( got >= 12 )) || fail "the running page did not reach 12% of the day, 3 site hours, in five minutes"
stop_and_check
[[ "$(last_run 'readings > 0')" == "t" ]] || fail "the stopped run kept no numbers of its readings"
echo "check-console-replay: OK: stopped at ${got}% of the day, settings back"

for speed in 144 288 72; do
  echo "== Check: the recorded day at speed ${speed} runs to its end with no reading over budget"
  run_to_end "${DAY}" "${speed}" 1
  [[ "$(last_run over_budget_readings)" == "0" ]] \
    || fail "the run at speed ${speed} has $(last_run over_budget_readings) of $(last_run budget_readings) readings over budget, want 0"
  check_result "${DAY}" "${speed}" 1 "" "No downtime"
  echo "check-console-replay: OK: speed ${speed}"
done

echo "== Check: the three-day run runs to its end with no dark time"
run_to_end "${DAYS}" 144 3
[[ "$(last_run days)" == "3" ]] || fail "the three-day run was kept with $(last_run days) days"
[[ "$(last_run dark_seconds)" == "0" ]] || fail "the three-day run was dark for $(last_run dark_seconds) s, want 0"
check_result "${DAYS}" 144 3 "${DAYS_SCALES}" "No downtime"
echo "check-console-replay: OK: three days"

echo "check-console-replay: OK"
