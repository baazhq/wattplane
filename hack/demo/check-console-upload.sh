#!/usr/bin/env bash
# Checks "Upload your own data" on the solar site "Rooftop" of the web console on the cluster made by
# hack/kind-up.sh, over HTTP the way a browser would:
#
#   1. a file made from the recorded day (its fractions times the site's
#      10 kW solar peak, at the site's local times, one reading every 4
#      seconds) passes the four checks and previews the same three facts
#      as the built-in day;
#   2. "Save and use this data" keeps it behind the inventory manager and
#      opens the Replay page with it chosen under "Your data";
#   3. it replays at speed 288 to the same result as the built-in day at
#      that speed, within 1%: GPU energy, no dark time, and the same
#      controller.battery_until;
#   4. a file that breaks each rule in turn fails with that rule's line,
#      and a file over 5 MB is refused.
#
# About 15 minutes; it replays the built-in day at speed 288 first if no
# finished run of it is kept. Needs docker, kind, kubectl, helm, curl and
# awk. Brings the cluster up if it is not (hack/kind-up.sh check), and wants the
# simulator on its scenarios, as make kind-check leaves it.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18093}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
# The built-in recorded day: its file in the simulator's image and in the
# repository, its date, and the solar peak the file of readings is made at.
DAY="aemo-solar-2019-09-07.csv"
DAY_TRACE="testdata/traces/${DAY}"
DAY_DATE="2019-09-07"
DAY_LONG="7 September 2019"
DAY_SHORT="Sat 7 Sep 2019"
# The solar site the console makes on the kind cluster (seed_demo_sites).
SITE_NAME="Rooftop"
PEAK_KW=10
SPEED=288
# What "Start replay" stores for the recorded day with the fleet of
# deploy/kind: the time check-console-replay.sh checks too.
BATTERY_UNTIL="07:30"
# From deploy/kind: the fleet, and what every server draws without its
# GPUs.
WANT_GPUS=8
NODE_BASE_W=250
BMC_POWER_URL="http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics"
KEYS="'controller.hold_limit', 'controller.battery_until', 'controller.ready_by'"
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-console-upload l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
SIM="/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy"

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
  echo "check-console-upload: FAILED: $1" >&2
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
# settings prints the three settings as they are stored, one per line.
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
  echo "check-console-upload: ${file} at speed ${speed}: $(last_run "readings || ' readings, ' || round((gpu_energy_wh / 1000)::numeric, 1) || ' kWh to the GPUs, ' || dark_seconds || ' s dark, lowest charge ' || lowest_charge_pct || '%, ' || over_budget_readings || ' of ' || budget_readings || ' readings over budget'")"
}

# field NAME prints one field of an answer read on standard input.
field() {
  sed -n "s/^ *\"$1\": \"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}\$/\1/p" | head -1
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
# facts prints the three facts above a day's chart on the page in
# ${WORK}/body, on one line: "Solar peak 10 kW Solar energy 61.1 kWh Sun
# covers the GPUs 07:00 to 17:00".
facts() {
  text | grep -o 'Solar peak [0-9.,]* [kM]\{0,1\}W Solar energy [0-9.,]* [kM]\{0,1\}Wh Sun covers the GPUs [0-9:]* to [0-9:]*' | head -1
}
# readings FILE SCALE writes the recorded day as a file of readings: each
# row's fraction times the peak and SCALE, at the trace's own clock, which
# is the site's.
readings() {
  awk -F, -v date="${DAY_DATE}" -v peak="${PEAK_KW}" -v scale="$2" '
    BEGIN { print "time,solar_kw" }
    /^[0-9]/ { s = $1; printf "%s %02d:%02d:%02d,%.4f\n", date, s / 3600, (s % 3600) / 60, s % 60, $2 * peak * scale }
  ' "${DAY_TRACE}" >"$1"
}
# upload FILE NAME posts a file to "Upload your own data" and prints the
# status.
upload() {
  status GET /replay/upload >/dev/null
  status POST /replay/upload --form-string "token=$(token)" -F "file=@$1;filename=$2;type=text/csv"
}
# fails_with FILE LINE checks that a file is refused with LINE among its
# checks.
fails_with() {
  local code
  code=$(upload "$1" "$(basename "$1")")
  [[ "${code}" == "422" ]] || fail "$(basename "$1"): status ${code}, want 422: $(text | cut -c1-300)"
  text | grep -qF "Not ready" || fail "$(basename "$1"): the page does not say \"Not ready\""
  text | grep -qF "$2" || fail "$(basename "$1"): the page does not say \"$2\": $(text | sed 's/.*What we found in your file//' | cut -c1-400)"
  text | grep -qF "Save and use this data" && fail "$(basename "$1"): a file that fails can be saved"
  echo "check-console-upload: OK: $(basename "$1"): $2"
}

echo "== The cluster"
if ! kind get clusters 2>/dev/null | grep -qx "${CLUSTER}" \
  || ! "${KCTL[@]}" -n wattplane get deployment wattplane-console >/dev/null 2>&1; then
  hack/kind-up.sh check
fi
# The site may be up with no node agents: make kind-up starts none.
hack/kind-up.sh agents >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-inventory-manager --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-controller --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m >/dev/null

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

forward
[[ "$(sim_running)" == "false" ]] || fail "the simulator is replaying before the check starts"
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'")" == "0" ]] || fail "a run is going before the check starts"
SETTINGS_BEFORE=$(settings)
[[ "$("${KCTL[@]}" get --raw "${SIM}/site" | field pv_peak_w)" == "$(( PEAK_KW * 1000 ))" ]] \
  || fail "the simulator's solar peak is not ${PEAK_KW} kW"

status GET /sign-in >/dev/null
code=$(status POST /sign-in --data-urlencode "token=$(token)" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
[[ "${code}" == "303" && "$(location)" == "/sites" ]] || fail "sign-in: status ${code} to \"$(location)\", want 303 to /sites"
open_site "${SITE_NAME}"
# The site that is open has its numbers in the settings: the simulator's.
[[ "$(setting site.pv_peak)" == "$(( PEAK_KW * 1000 ))" ]] \
  || fail "site.pv_peak of ${SITE_NAME} is \"$(setting site.pv_peak)\" W: the site's peak is not the simulator's ${PEAK_KW} kW"

echo "== The built-in day's result at speed ${SPEED}"
if [[ "$(sql "SELECT count(*) FROM replay_runs WHERE trace = '${DAY}' AND speed = ${SPEED} AND outcome = 'finished'")" == "0" ]]; then
  run_to_end "${DAY}" "${SPEED}" 1
fi
BUILT_IN=$(sql "SELECT round(gpu_energy_wh::numeric, 1) || ' ' || dark_seconds FROM replay_runs
  WHERE trace = '${DAY}' AND speed = ${SPEED} AND outcome = 'finished' ORDER BY id DESC LIMIT 1")
echo "check-console-upload: the built-in day at speed ${SPEED}: ${BUILT_IN% *} Wh to the GPUs, ${BUILT_IN#* } s dark"

echo "== Check: the Replay page offers Upload your own data"
code=$(status GET "/replay?day=${DAY}")
[[ "${code}" == "200" ]] || fail "GET /replay: status ${code}, want 200"
grep -qF 'href="/replay/upload"' "${WORK}/body" || fail "the Replay page has no link to Upload your own data"
BUILT_IN_FACTS=$(facts)
[[ -n "${BUILT_IN_FACTS}" ]] || fail "the Replay page does not show the day's three facts: $(text | cut -c1-600)"
code=$(status GET /replay/upload)
[[ "${code}" == "200" ]] || fail "GET /replay/upload: status ${code}, want 200"
for want in "Upload your own data" "1. The file" "2. Your site" "${PEAK_KW} kW" "${WANT_GPUS} found on 2 servers"; do
  text | grep -qF "${want}" || fail "Upload your own data does not say \"${want}\""
done

echo "== Check: a file made from the recorded day passes, and previews the built-in day's facts"
readings "${WORK}/site-day.csv" 1
code=$(upload "${WORK}/site-day.csv" "site-day.csv")
[[ "${code}" == "200" ]] || fail "the upload of the recorded day: status ${code}, want 200: $(text | cut -c1-600)"
for want in "Ready to replay" "21,600 readings, one every 4 seconds" "One full day, midnight to midnight" \
  "No gaps in the readings" "within your ${PEAK_KW} kW peak" "Save and use this data"; do
  text | grep -qF "${want}" || fail "the upload does not say \"${want}\": $(text | sed 's/.*What we found in your file//' | cut -c1-400)"
done
[[ "$(facts)" == "${BUILT_IN_FACTS}" ]] || fail "the preview's facts are \"$(facts)\", the built-in day's \"${BUILT_IN_FACTS}\""
echo "check-console-upload: OK: the preview: ${BUILT_IN_FACTS}"

echo "== Check: Save and use this data keeps it and chooses it"
pending=$(grep -o 'name="upload" value="[0-9a-f]*"' "${WORK}/body" | sed 's/.*value="//; s/"$//')
code=$(status POST /replay/upload/save --data-urlencode "token=$(token)" --data-urlencode "upload=${pending}")
[[ "${code}" == "303" ]] || fail "Save and use this data: status ${code}, want 303: $(text | cut -c1-300)"
id=$(sql "SELECT max(id) FROM saved_traces WHERE name = 'site-day.csv'")
[[ -n "${id}" ]] || fail "no saved trace named site-day.csv"
SAVED="saved:${id}"
[[ "$(location)" == "/replay?day=saved%3A${id}&region=Your+data" ]] || fail "Save leads to \"$(location)\""
[[ "$(sql "SELECT content LIKE '# source: Readings uploaded from the file site-day.csv on %' FROM saved_traces WHERE id = ${id}")" == "t" ]] \
  || fail "the saved trace does not start by naming its file"
code=$(status GET "$(location)")
[[ "${code}" == "200" ]] || fail "GET the Replay page with the saved day: status ${code}, want 200"
for want in "Your data" "Uploaded." "site-day.csv ${DAY_SHORT}"; do
  text | grep -qF "${want}" || fail "the Replay page with the saved day does not say \"${want}\""
done
grep -qF "data-day=\"${SAVED}\" aria-current=\"true\"" "${WORK}/body" || fail "the saved day is not the one chosen"
[[ "$(facts)" == "${BUILT_IN_FACTS}" ]] || fail "the saved day's facts are \"$(facts)\", the built-in day's \"${BUILT_IN_FACTS}\""
echo "check-console-upload: OK: kept as ${SAVED}"

echo "== Check: the saved day replays at speed ${SPEED} to the built-in day's result"
begin "${SAVED}" "${SPEED}"
[[ "$(setting controller.battery_until)" == "${BATTERY_UNTIL}" ]] \
  || fail "controller.battery_until is \"$(setting controller.battery_until)\" during the run, want ${BATTERY_UNTIL}"
while [[ "$(last_run outcome)" == "running" ]]; do
  sleep 10
  (( SECONDS < 3600 )) || fail "the saved day's run is still going after an hour"
done
ended finished
got=$(last_run "round(gpu_energy_wh::numeric, 1) || ' ' || dark_seconds")
echo "check-console-upload: ${SAVED} at speed ${SPEED}: ${got% *} Wh to the GPUs, ${got#* } s dark"
[[ "${got#* }" == "0" ]] || fail "the saved day's run was dark for ${got#* } s, want 0"
awk -v a="${got% *}" -v b="${BUILT_IN% *}" 'BEGIN { d = a - b; if (d < 0) d = -d; exit !(d <= 0.01 * b) }' \
  || fail "the saved day gave ${got% *} Wh to the GPUs, the built-in day ${BUILT_IN% *} Wh: more than 1% apart"
echo "check-console-upload: OK: within 1% of the built-in day"

echo "== Check: a file that breaks each rule fails with that rule's line"
awk 'BEGIN { print "time,solar_kw"; for (s = 0; s < 86400; s += 7) printf "2019-09-07 %02d:%02d:%02d,1.0\n", s / 3600, (s % 3600) / 60, s % 60 }' \
  >"${WORK}/every-7-seconds.csv"
fails_with "${WORK}/every-7-seconds.csv" "One reading every 7 seconds, which does not divide a day evenly."
awk -F, 'NR == 1 || ($1 >= "2019-09-07 06:00:00" && $1 < "2019-09-07 18:00:00")' "${WORK}/site-day.csv" >"${WORK}/daytime-only.csv"
fails_with "${WORK}/daytime-only.csv" "No full day, midnight to midnight"
awk -F, 'NR == 1 || $1 < "2019-09-07 12:00:00" || $1 >= "2019-09-07 12:01:00"' "${WORK}/site-day.csv" >"${WORK}/a-gap.csv"
fails_with "${WORK}/a-gap.csv" "15 readings missing on ${DAY_LONG}, the first at 12:00:00."
sed 's/^2019-09-07 03:00:00,.*/2019-09-07 03:00:00,-0.1000/' "${WORK}/site-day.csv" >"${WORK}/below-zero.csv"
fails_with "${WORK}/below-zero.csv" "A reading is below zero: -0.1 kW on line"
readings "${WORK}/above-the-peak.csv" 1.25
fails_with "${WORK}/above-the-peak.csv" "above your ${PEAK_KW} kW peak. Change Solar on the Site page, or check the file."

echo "== Check: a file over 5 MB is refused"
{ cat "${WORK}/site-day.csv"; cat "${WORK}/site-day.csv" "${WORK}/site-day.csv" "${WORK}/site-day.csv" "${WORK}/site-day.csv" "${WORK}/site-day.csv" "${WORK}/site-day.csv" "${WORK}/site-day.csv" "${WORK}/site-day.csv" "${WORK}/site-day.csv" "${WORK}/site-day.csv" "${WORK}/site-day.csv"; } >"${WORK}/too-large.csv"
(( $(wc -c <"${WORK}/too-large.csv") > 5 * 1024 * 1024 )) || fail "the large file is not over 5 MB"
code=$(upload "${WORK}/too-large.csv" too-large.csv)
[[ "${code}" == "413" ]] && text | grep -qF "The file is larger than 5 MB." \
  || fail "a file over 5 MB: status ${code}, want 413 with its line"
echo "check-console-upload: OK: over 5 MB refused"

echo "check-console-upload: OK"
