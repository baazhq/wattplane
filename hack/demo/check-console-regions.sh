#!/usr/bin/env bash
# Checks the regions of the web console's Replay page, for the solar site
# "Rooftop", on the cluster made by hack/kind-up.sh, over HTTP the way a browser would:
#
#   1. the row of regions reads Australia, Nordics, Central Asia, and each
#      region lists its days in the order of the frames, each with its length;
#      every day is made from a public dataset, or worked out by PVGIS
#      from weather records, and links to its page;
#   2. the runs with too little sun show "Too little sun for this site"
#      and no other day does, and the Helsinki week under snow says that
#      it is;
#   3. a run of three days on each clock other than Australia's, Helsinki
#      (+02:00), Tashkent (+05:00) and Almaty (+06:00), starts, runs and
#      finishes from the page at speed 288, and the
#      controller.battery_until it stores is the quarter hour after the
#      sun of its first day first carries the fleet's full draw, on the
#      run's own clock, as the controller's clock reads that moment.
#
# About 55 minutes. Needs docker, kind, kubectl, helm, curl and awk.
# Brings the cluster up if it is not (hack/kind-up.sh check), and wants the
# simulator on its scenarios, as make kind-check leaves it.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18094}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster,
# and the controller's site.time_zone as an offset (Australia/Brisbane has
# no summer time).
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
CONTROLLER_OFFSET_S=$(( 10 * 3600 ))
SPEED=288
# The fleet's full draw as a share of the site's 10 kW of panels: two
# servers of 250 W and eight GPUs at 350 W.
FULL_SHARE=0.33
# From deploy/kind: the fleet, and what every server draws without its
# GPUs.
WANT_GPUS=8
NODE_BASE_W=250
BMC_POWER_URL="http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics"
KEYS="'controller.hold_limit', 'controller.battery_until', 'controller.ready_by'"
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-console-regions l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
SIM="/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy"
# The regions, and each one's days in the order of the list: recorded
# data first, then runs worked out from weather records, then scaled
# days. File, name, length.
REGIONS="Australia Nordics Central Asia"
AUSTRALIA="aemo-solar-2019-09-07.csv|Sunny day|1 day
aemo-solar-2019-08-18-2-days-recorded.csv|Two typical days|2 days
aemo-solar-2020-04-25-2-days-recorded.csv|Two dullest days|2 days
aemo-solar-2020-03-18-3-days-recorded.csv|Three typical days|3 days
aemo-solar-2020-04-24-3-days-recorded.csv|Three dullest days|3 days
aemo-solar-2019-08-20-5-days-recorded.csv|Five typical days|5 days
aemo-solar-2020-04-22-5-days-recorded.csv|Five dullest days|5 days
aemo-solar-2020-03-16-7-days-recorded.csv|Seven typical days|7 days
aemo-solar-2020-04-20-7-days-recorded.csv|Seven dullest days|7 days
aemo-solar-2019-09-07-three-days.csv|Sunny day, then two weaker days|3 days"
NORDICS="fmi-helsinki-2017-06-22-3-days-recorded.csv|Three typical June days|3 days
fmi-helsinki-2019-03-01-3-days-recorded.csv|Three typical March days|3 days
fmi-helsinki-2017-12-07-3-days-recorded.csv|Three typical December days|3 days
fmi-helsinki-2016-06-16-7-days-recorded.csv|Seven dullest June days|7 days
fmi-helsinki-2016-12-19-7-days-recorded.csv|Seven typical December days|7 days
fmi-helsinki-2018-03-06-7-days-recorded.csv|Seven March days under snow|7 days"
CENTRAL_ASIA="pvgis-tashkent-2023-06-15-3-days-weather.csv|Three typical June days|3 days
pvgis-tashkent-2023-12-11-3-days-weather.csv|Three typical December days|3 days
pvgis-tashkent-2023-06-18-7-days-weather.csv|Seven dullest June days|7 days
pvgis-tashkent-2023-12-08-7-days-weather.csv|Seven dullest December days|7 days
pvgis-almaty-2023-06-02-3-days-weather.csv|Three typical June days|3 days
pvgis-almaty-2023-12-04-3-days-weather.csv|Three typical December days|3 days
pvgis-almaty-2023-06-07-7-days-weather.csv|Seven dullest June days|7 days
pvgis-almaty-2023-12-09-7-days-weather.csv|Seven dullest December days|7 days
pvgis-astana-2023-12-18-7-days-weather.csv|Seven dullest December days|7 days"
# The page of the dataset the Australian days were made from.
AEMO_URL="https://doi.org/10.5281/zenodo.4656027"
# The page of the dataset the measured Helsinki runs were made from.
FMI_URL="https://fmi.b2share.csc.fi/records/238fk-zyw57"
# PVGIS's own page for hourly data, which the runs worked out from weather
# records link to, and what the page says of such a run.
PVGIS_URL="https://re.jrc.ec.europa.eu/pvg_tools/en/#HR"
WEATHER_NOTE="Worked out from weather records, not recorded."
# The runs with too little sun for the site: their days give less than
# the GPUs' lowest draw.
TOO_LITTLE_RUNS="aemo-solar-2020-04-25-2-days-recorded.csv aemo-solar-2020-04-24-3-days-recorded.csv
  fmi-helsinki-2019-03-01-3-days-recorded.csv fmi-helsinki-2018-03-06-7-days-recorded.csv
  fmi-helsinki-2017-12-07-3-days-recorded.csv fmi-helsinki-2016-12-19-7-days-recorded.csv
  pvgis-tashkent-2023-12-11-3-days-weather.csv pvgis-tashkent-2023-12-08-7-days-weather.csv
  pvgis-astana-2023-12-18-7-days-weather.csv"
# The solar site the console makes on the kind cluster (seed_demo_sites).
SITE_NAME="Rooftop"
# The Helsinki week with almost no output, and what its page says of it:
# the "# note" line of its trace file.
SNOW_RUN="fmi-helsinki-2018-03-06-7-days-recorded.csv"
SNOW_NOTE="Snow on the modules on every day."
# A run of three days on each clock other than Australia's: Helsinki
# (+02:00), Tashkent (+05:00) and Almaty (+06:00).
CLOCK_RUNS="fmi-helsinki-2017-06-22-3-days-recorded.csv pvgis-tashkent-2023-06-15-3-days-weather.csv
  pvgis-almaty-2023-06-02-3-days-weather.csv"
CLOCK_DAYS=3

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
  echo "check-console-regions: FAILED: $1" >&2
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
  echo "check-console-regions: ${file} at speed ${speed}: $(last_run "readings || ' readings, ' || round((gpu_energy_wh / 1000)::numeric, 1) || ' kWh to the GPUs, ' || dark_seconds || ' s dark, lowest charge ' || lowest_charge_pct || '%, ' || over_budget_readings || ' of ' || budget_readings || ' readings over budget'")"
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
# in_order TEXT... checks that the page in ${WORK}/body has each text,
# each after the one before.
in_order() {
  local page rest="" want
  page=$(text)
  rest="${page}"
  for want in "$@"; do
    [[ "${rest}" == *"${want}"* ]] || fail "the page does not have \"${want}\" after what came before it: $(echo "${page}" | cut -c1-600)"
    rest="${rest#*"${want}"}"
  done
}
# battery_until_of FILE prints the controller.battery_until a run of a
# trace should store: the quarter hour at or after the first row of its
# first day whose sun carries the fleet's full draw, or after that day's
# highest sun when none does, on the trace's clock, moved to the
# controller's clock.
battery_until_of() {
  awk -F, -v share="${FULL_SHARE}" -v ctl="${CONTROLLER_OFFSET_S}" '
    /^# clock:/ { c = $0; sub(/^# clock: */, "", c); sign = substr(c, 1, 1) == "-" ? -1 : 1
                  split(substr(c, 2), hm, ":"); offset = sign * (hm[1] * 3600 + hm[2] * 60) }
    /^[0-9]/ && $1 + 0 < 86400 { if (first == "" && $2 + 0 >= share) first = $1; if ($2 + 0 > best) { best = $2 + 0; at = $1 } }
    END {
      s = (first == "" ? at : first) + 0
      s = int((s + 899) / 900) * 900 + ctl - offset
      s = (s % 86400 + 86400) % 86400
      printf "%02d:%02d\n", s / 3600, (s % 3600) / 60
    }' "testdata/traces/$1"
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
[[ "$("${KCTL[@]}" get --raw "${SIM}/site" | field pv_peak_w)" == "10000" ]] || fail "the simulator's solar peak is not 10 kW"

status GET /sign-in >/dev/null
code=$(status POST /sign-in --data-urlencode "token=$(token)" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
[[ "${code}" == "303" && "$(location)" == "/sites" ]] || fail "sign-in: status ${code} to \"$(location)\", want 303 to /sites"
open_site "${SITE_NAME}"
# The site that is open has its numbers in the settings: the simulator's.
[[ "$(setting site.pv_peak)" == "10000" ]] \
  || fail "site.pv_peak of ${SITE_NAME} is \"$(setting site.pv_peak)\" W: the site's peak is not the simulator's 10 kW"

echo "== Check: the regions and their days, in the order of the frames"
for region in Australia Nordics "Central Asia"; do
  case "${region}" in
    Australia) days="${AUSTRALIA}" ;;
    Nordics) days="${NORDICS}" ;;
    *) days="${CENTRAL_ASIA}" ;;
  esac
  code=$(status GET "/replay?region=${region// /+}")
  [[ "${code}" == "200" ]] || fail "GET /replay of ${region}: status ${code}, want 200"
  in_order "Solar data" Australia Nordics "Central Asia"
  grep -qE "aria-current=\"true\"[^>]*>${region}<" "${WORK}/body" || fail "${region} is not the region chosen on its own page"
  args=()
  while IFS='|' read -r file name tag; do
    grep -qF "data-day=\"${file}\"" "${WORK}/body" || fail "${region} does not list ${file}"
    args+=("${name}" "${tag}")
  done <<<"${days}"
  in_order "${args[@]}" "Upload your own data"
  echo "check-console-regions: OK: ${region}: $(echo "${days}" | cut -d'|' -f2 | paste -sd, -)"
done

echo "== Check: only the dullest runs have too little sun, and the week under snow says that it is"
for file in $(printf '%s\n%s\n%s\n' "${AUSTRALIA}" "${NORDICS}" "${CENTRAL_ASIA}" | cut -d'|' -f1); do
  code=$(status GET "/replay?day=${file}")
  [[ "${code}" == "200" ]] || fail "GET /replay of ${file}: status ${code}, want 200"
  # The link to the dataset a day was made from.
  case "${file}" in
    aemo-solar-*)
      grep -qF "<a href=\"${AEMO_URL}\" target=\"_blank\" rel=\"noopener noreferrer\"" "${WORK}/body" \
        || fail "${file} does not link to ${AEMO_URL}" ;;
    fmi-helsinki-*)
      grep -qF "<a href=\"${FMI_URL}\" target=\"_blank\" rel=\"noopener noreferrer\"" "${WORK}/body" \
        || fail "${file} does not link to ${FMI_URL}" ;;
    pvgis-*)
      grep -qF "<a href=\"${PVGIS_URL}\" target=\"_blank\" rel=\"noopener noreferrer\"" "${WORK}/body" \
        || fail "${file} does not link to ${PVGIS_URL}"
      text | grep -qF "${WEATHER_NOTE}" || fail "${file} does not say \"${WEATHER_NOTE}\""
      text | grep -qF "(PVGIS). Hourly. CC BY 4.0, © European Union." \
        || fail "${file} does not name PVGIS as its source" ;;
    *)
      fail "${file} is listed, and is made from none of the three datasets" ;;
  esac
  if [[ "${file}" == "${SNOW_RUN}" ]]; then
    in_order "Seven March days under snow" "${SNOW_NOTE}"
  elif text | grep -qF "Snow on the modules on every day"; then
    fail "${file} says it was under snow on every day"
  fi
  if [[ " $(echo ${TOO_LITTLE_RUNS}) " == *" ${file} "* ]]; then
    in_order "Solar power" "Too little sun for this site" "The panels make about"
  elif text | grep -qF "Too little sun"; then
    fail "${file} says there is too little sun"
  fi
done
echo "check-console-regions: OK: the warning on $(echo ${TOO_LITTLE_RUNS}) only, and the snow on ${SNOW_RUN}"

echo "== Check: a run of ${CLOCK_DAYS} days on each other clock starts, runs and finishes, on its own clock"
for file in ${CLOCK_RUNS}; do
  want=$(battery_until_of "${file}")
  begin "${file}" "${SPEED}"
  [[ "$(setting controller.battery_until)" == "${want}" ]] \
    || fail "${file}: controller.battery_until is \"$(setting controller.battery_until)\" during the run, want ${want}"
  limit=$(( CLOCK_DAYS * 86400 / SPEED + 180 ))
  waited=0
  while [[ "$(last_run outcome)" == "running" ]]; do
    (( waited < limit )) || fail "the run of ${file} is still going after ${limit} s"
    sleep 10
    waited=$(( waited + 10 ))
  done
  ended finished
  [[ "$(last_run "EXTRACT(EPOCH FROM last_site_time - first_site_time) >= ${CLOCK_DAYS} * 24 * 3600")" == "t" ]] \
    || fail "${file}: the run holds $(last_run 'last_site_time - first_site_time') of site time, want $(( CLOCK_DAYS * 24 )) hours"
  echo "check-console-regions: OK: ${file}: battery_until ${want} on the controller's clock; $(last_run "round((gpu_energy_wh / 1000)::numeric, 1) || ' kWh to the GPUs, ' || dark_seconds || ' s dark, lowest charge ' || lowest_charge_pct || '%'")"
done

echo "check-console-regions: OK"
