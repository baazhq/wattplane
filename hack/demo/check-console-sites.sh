#!/usr/bin/env bash
# Checks the sites of the web console on the cluster made by
# hack/kind-up.sh, over HTTP the way a browser would. The cluster's console
# makes two sites, "Apartment garage" (an EV charging site) and "Rooftop"
# (solar and a battery).
#
# Written for any fleet: every number comes from the fleet's file,
# deploy/kind/fleets. It runs on the fleet of the cluster that is up, and
# brings up the default, h100, when none is. The numbers in the list below
# are the h100 fleet's, with the l40s ones in brackets. It checks:
#
#   1  sign-in leads to the Sites page, which lists both sites
#   2  New site shows five types and each can be chosen: a data center
#      rack, a room or closet, a temporary venue, an EV charging site and
#      solar with a battery. A site of each of the five is created, and
#      a charger peak above its grid connection is refused, and one with
#      5000 typed as the grid connection is stored, with the Site page
#      saying that it is 5 MW
#   3  two sites exist at once: opening one changes Replay, Results and
#      Site to that site's, and a number changed on one leaves the other's
#      as it was
#   4  the Site page edits the site, and the Settings page has no form
#   5  the EV charging site lists "Apartment garage" with the busiest day,
#      a typical weekday and a typical week, and no office day. Each day
#      has its source's caption, licence and link, and its recorded peak
#   6  the apartment garage's busiest day on the 40 kW (5 kW) grid
#      connection with the 24 kW (3.5 kW) charger peak runs to its end and
#      ends "Limit held", with
#      every overshoot's length in seconds and under 10. While it runs,
#      opening another site, adding one and deleting one are refused
#   6a the same day again with a fixed cap of 700 W (350 W), full power:
#      it ends
#      "Over the limit", and Compare sets it beside the replay of check 6
#   6b the same day again with a fixed cap of 250 W (125 W), what fits
#      under the grid connection at charger peak: it ends "Limit held", and
#      Compare
#      says that the replay of check 6, which followed the site, got more
#      GPU energy. After each, no limit is held any more
#   7  the sunny day on the solar site ends "No downtime", and the run of
#      one site is not shown under the other
#   7a the rack, the room and the venue each replay a day to a result,
#      which names the place's own limit and prints the run line with the
#      tag "Simulation". So a site of each of the five types has replayed
#      a day to a result: the EV charging site in check 6 and the solar
#      site in check 7
#   8  deleting one of the sites the check made keeps the others and their
#      runs
#
# Checks 6, 6a and 6b each replay a day at speed 144, ten minutes, and
# checks 7 and 7a four at speed 288, five minutes each. About 55 minutes. Needs docker, kind, kubectl,
# helm, curl and awk. Brings the cluster up if it is not.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18097}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
# The two sites the console makes on the kind cluster (seed_demo_sites).
GARAGE="Apartment garage"
ROOFTOP="Rooftop"
# The five sites the check makes and deletes, one of each type.
NEW_EV="Sites check garage"
NEW_SOLAR="Sites check roof"
NEW_RACK="Sites check rack"
NEW_ROOM="Sites check room"
NEW_VENUE="Sites check venue"
# The day a rack, a room and a venue replay: nothing else draws on them.
PLAIN_DAY="no-other-load"
# The garage's days, files in the simulator's image, and the solar day.
BUSIEST="load-apartment-garage-2019-10-08-busiest-day.csv"
WEEKDAY="load-apartment-garage-2019-06-07-typical-weekday.csv"
WEEK="load-apartment-garage-2019-06-03-typical-week.csv"
SUNNY="aemo-solar-2019-09-07.csv"
# How long, in seconds of the wall clock, the site may stay over its grid
# connection each time.
WITHIN_S=10
# The words Compare no longer says.
COMPARE_OLD_WORDS='Run A|Run B|·|other load|left for compute|at that moment|readings over|spell|budget from outside|spare power|without power|dark for|where are your gpus|shared connection|connection limit'
BMC_POWER_URL="http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics"
KCTL=(kubectl --context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
SIM="/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy"

# The fleet: WANT_GPUS, SERVERS, NODE_BASE_W, the GPUs' range, the sample
# sites' sizes and the sizes of the sites this check types.
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-console-sites any
# kw WATTS prints watts as the pages print kW: 3500 is 3.5, 40000 is 40.
kw() {
  awk -v w="$1" 'BEGIN { v = sprintf("%.1f", w / 1000); sub(/\.0$/, "", v); print v }'
}
GARAGE_LIMIT_KW=$(kw "${GARAGE_LIMIT_W}")
GARAGE_PEAK_KW=$(kw "${GARAGE_PEAK_W}")
# The two fixed caps of checks 6a and 6b: full power, and what fits under
# the grid connection at charger peak. On h100 (40,000 - 24,000 - 8,000) /
# 32 = 250, and on l40s (5,000 - 3,500 - 500) / 8 = 125.
FIXED_FULL_W="${GPU_MAX_W}"
FIXED_SAFE_W=$(((GARAGE_LIMIT_W - GARAGE_PEAK_W - SERVERS * NODE_BASE_W) / WANT_GPUS))
# The solar site the check types: the fleet's inverter, six tenths of its
# solar, and 20 of every 32 kWh of its battery, then 25 when it is edited.
NEW_PV_KW=$(kw $((SOLAR_PV_W * 6 / 10)))
NEW_INVERTER_KW=$(kw "${SOLAR_INVERTER_W}")
NEW_BATTERY_KWH=$(kw $((SOLAR_BATTERY_WH * 20 / 32)))
EDITED_BATTERY_KWH=$(kw $((SOLAR_BATTERY_WH * 25 / 32)))
# The rack, the room and the venue: each gives more than the fleet draws
# at its lowest. The breakers are single phase at 230 V with a share of
# 80%.
ROOM_W=$((CHECK_ROOM_AMPS * 230 * 80 / 100))
VENUE_W=$((CHECK_VENUE_AMPS * 230 * 80 / 100))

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
  echo "check-console-sites: FAILED: $1" >&2
  echo "-- the sites:" >&2
  "${PSQL[@]}" -c "SELECT id, open, settings FROM sites ORDER BY id" >&2 || true
  echo "-- the runs the console kept:" >&2
  "${PSQL[@]}" -c "SELECT id, site_id, trace, speed, outcome, failure, readings, dark_seconds, overshoots,
    longest_over_wall_seconds, over_wall_seconds FROM replay_runs ORDER BY id" >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-console --tail 30 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  exit 1
}
ok() {
  echo "check-console-sites: OK: $1"
}

# forward keeps a local port forwarded to the console: a forward ends
# when the console's pod is replaced or the connection is idle for long.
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
# text prints the page in ${WORK}/body without its markup, on one line.
text() {
  sed "s/<[^>]*>/ /g; s/&#39;/'/g; s/&#43;/+/g; s/&amp;/\&/g" "${WORK}/body" | tr -s ' \n\r\t' ' '
}
# says WHAT is true if the page in ${WORK}/body has the words.
says() {
  local page
  page=$(text)
  [[ "${page}" == *"$1"* ]]
}
# value ID prints what a field of the site's form on the page holds.
value() {
  grep -o "id=\"$1\" name=\"[^\"]*\" type=\"text\"[^>]* value=\"[^\"]*\"" "${WORK}/body" | head -1 | sed 's/.*value="//; s/"$//'
}
# stored KEY prints the value stored for a setting of the site that is
# open, nothing if none is.
stored() {
  sql "SELECT value FROM settings WHERE key = '$1'"
}
last_run() {
  sql "SELECT $1 FROM replay_runs ORDER BY id DESC LIMIT 1"
}
# site_id NAME prints the id of the site of that name on the Sites page,
# nothing if it lists none.
site_id() {
  status GET /sites >/dev/null
  tr '\n' ' ' <"${WORK}/body" | sed 's/<article /\n<article /g' | grep -F -e "aria-label=\"Open $1\"" -e ">$1</span>" \
    | grep -o 'data-site="[0-9]*"' | head -1 | tr -dc 0-9
}
# open_site NAME opens the site of that name from the Sites page.
open_site() {
  local id code
  id=$(site_id "$1")
  [[ -n "${id}" ]] || fail "the Sites page has no site named \"$1\": $(text | cut -c1-300)"
  code=$(status POST /sites/open --data-urlencode "token=$(token)" --data-urlencode "site=${id}")
  [[ "${code}" == 303 && "$(location)" == /replay ]] \
    || fail "Open $1: status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
}
# new_site NAME FIELD=VALUE... posts the New site form and prints the
# status.
new_site() {
  local args=() pair
  for pair in "$@"; do
    args+=(--data-urlencode "${pair}")
  done
  status GET /sites/new >/dev/null
  status POST /sites/new --data-urlencode "token=$(token)" "${args[@]}"
}
# delete_site NAME opens the site of that name and deletes it.
delete_site() {
  local code
  open_site "$1"
  code=$(status GET /site/delete)
  [[ "${code}" == 200 ]] && says "Delete $1?" || fail "GET /site/delete of $1: status ${code}: $(text | cut -c1-300)"
  code=$(status POST /site/delete --data-urlencode "token=$(token)")
  [[ "${code}" == 303 && "$(location)" == /sites ]] \
    || fail "Delete site of $1: status ${code} to \"$(location)\", want 303 to /sites: $(text | cut -c1-300)"
}
stop_replay() {
  status GET /replay/run >/dev/null
  status POST /replay/stop --data-urlencode "token=$(token)"
}
# run_to_end FILE SPEED [DURING] [WATTS] starts a replay of a day on the
# site that is open and waits for its end. DURING is a function to call
# while it runs, and WATTS a fixed cap to hold every GPU at.
run_to_end() {
  local code waited=0 limit=$((86400 / $2 + 180)) fixed=()
  if [[ -n "${4:-}" ]]; then
    fixed=(--data-urlencode "fixed=on" --data-urlencode "fixed_w=$4")
  fi
  status GET "/replay?day=$1&speed=$2" >/dev/null
  code=$(status POST /replay/start --data-urlencode "token=$(token)" --data-urlencode "day=$1" --data-urlencode "speed=$2" "${fixed[@]}")
  [[ "${code}" == 303 && "$(location)" == /replay/run ]] \
    || fail "Start replay of $1: status ${code} to \"$(location)\", want 303 to /replay/run: $(text | cut -c1-300)"
  GOING=yes
  [[ "$(last_run "trace || ' ' || outcome")" == "$1 running" ]] \
    || fail "the newest run is \"$(last_run "trace || ' ' || outcome")\", want \"$1 running\""
  if [[ -n "${3:-}" ]]; then
    "$3"
  fi
  echo "check-console-sites: waiting for the run of $1, $((86400 / $2 / 60)) minutes"
  while [[ "$(last_run outcome)" == running ]]; do
    ((waited < limit)) || fail "the run of $1 is still going after ${waited} s"
    sleep 10
    waited=$((waited + 10))
  done
  GOING=""
  [[ "$(last_run outcome)" == finished ]] || fail "the run of $1 ended as \"$(last_run outcome)\" (\"$(last_run failure)\"), want finished"
}
# chosen SIDE prints the id of the replay that a list of Compare, a or b,
# has chosen on the page in ${WORK}/body.
chosen() {
  tr '\n' ' ' <"${WORK}/body" | sed "s/.*<select name=\"$1\"//; s/<\/select>.*//" \
    | grep -o '<option value="[0-9]*"[^>]* selected' | sed 's/<option value="//; s/".*//'
}
# differs prints the line under Compare's two lists.
differs() {
  tr '\n' ' ' <"${WORK}/body" | sed -n 's/.*data-compare-differs[^>]*>\([^<]*\)<.*/\1/p' | sed "s/&#39;/'/g"
}
# compare_page PATH A B LINE reads Compare and checks the two replays it
# has chosen, the line under its lists, that it says none of its retired
# words, and that it ends with the data's line and its "Source" link.
compare_page() {
  local code
  code=$(status GET "$1")
  [[ "${code}" == 200 ]] || fail "GET $1: status ${code}, want 200"
  [[ "$(chosen a)" == "$2" && "$(chosen b)" == "$3" ]] \
    || fail "$1 has replay $(chosen a) as Replay A and $(chosen b) as Replay B, want $2 and $3"
  [[ "$(differs)" == "$4" ]] || fail "$1 says \"$(differs)\" under its lists, want \"$4\""
  if grep -qiE "${COMPARE_OLD_WORDS}" "${WORK}/body"; then
    fail "$1 says a retired word: $(grep -oiE "${COMPARE_OLD_WORDS}" "${WORK}/body" | sort -u | tr '\n' ' ')"
  fi
  tr '\n' ' ' <"${WORK}/body" | grep -q 'data-compare-foot[^>]*>Charger data: [^<]*<a href="https://[^"]*"[^>]*>Source' \
    || fail "$1 does not end with the charger data's line and its \"Source\" link"
}
# no_hold checks that no limit is held once a fixed-cap replay has ended.
no_hold() {
  [[ -z "$(stored controller.hold_limit)" ]] \
    || fail "controller.hold_limit is still stored as \"$(stored controller.hold_limit)\" after the replay with a fixed cap of $1 W"
}
# energy_of ID prints the GPU energy a run was kept with, in kWh.
energy_of() {
  sql "SELECT round((gpu_energy_wh / 1000)::numeric, 2) FROM replay_runs WHERE id = $1"
}
# refused_while_running is check 6's second half: with a replay going,
# another site is not opened, none is added and none is deleted.
refused_while_running() {
  local code id sites
  sites=$(sql "SELECT count(*) FROM sites")
  id=$(site_id "${ROOFTOP}")
  code=$(status POST /sites/open --data-urlencode "token=$(token)" --data-urlencode "site=${id}")
  [[ "${code}" == 409 ]] && says "so the other sites stay closed until it ends." && says "Closed while a replay runs" \
    || fail "Open ${ROOFTOP} while a replay runs: status ${code}, want 409 with its line: $(text | cut -c1-300)"
  code=$(new_site "name=Not while it runs" "place=shared" "limit=${GARAGE_LIMIT_KW}" "peak_kw=${GARAGE_PEAK_KW}")
  [[ "${code}" == 409 ]] && says "A replay is running. Stop it first." \
    || fail "Create site while a replay runs: status ${code}, want 409 with its line: $(text | cut -c1-300)"
  status GET /site/delete >/dev/null
  code=$(status POST /site/delete --data-urlencode "token=$(token)")
  [[ "${code}" == 409 ]] && says "A replay is running. Stop it, then delete the site." \
    || fail "Delete site while a replay runs: status ${code}, want 409 with its line: $(text | cut -c1-300)"
  [[ "$(sql "SELECT count(*) FROM sites")" == "${sites}" && "$(stored site.name)" == "${GARAGE}" ]] \
    || fail "a refused change left $(sql "SELECT count(*) FROM sites") sites with \"$(stored site.name)\" open, want ${sites} with ${GARAGE}"
  ok "6: while the replay runs, opening another site, adding one and deleting one are refused"
}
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
hack/kind-up.sh agents >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-inventory-manager --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-controller --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m >/dev/null

echo "== The workloads: one pod on each of the ${WANT_GPUS} GPUs, half of them firm and half flexible"
# The mixed sample pods of make kind-up hold the GPUs: the all-busy set
# takes their place.
hack/demo/usage.sh busy >/dev/null || fail "the demo pods are not all running"

echo "== Every server's BMC reports ${NODE_BASE_W} W"
for pod in $("${KCTL[@]}" -n wattplane get pods -l app=wattplane-node-agent -o name); do
  "${KCTL[@]}" -n wattplane exec "${pod}" -c redfish-mock -- \
    curl -fsS -o /dev/null -X PATCH -H 'Content-Type: application/json' \
    -d "{\"PowerWatts\": {\"Reading\": ${NODE_BASE_W}}}" "${BMC_POWER_URL}" \
    || fail "could not set the mock BMC of ${pod}"
done
wait_for "the nodes' base power is not ${NODE_BASE_W} W" \
  "SELECT count(*) = ${SERVERS} AND bool_and(base_power_mw = ${NODE_BASE_W} * 1000) FROM nodes"
wait_for "the GPUs are not all busy, half of them firm and half flexible" \
  "SELECT count(*) = ${WANT_GPUS} AND count(*) FILTER (WHERE workload_class = 1) = ${WANT_GPUS} / 2
     AND count(*) FILTER (WHERE workload_class = 2) = ${WANT_GPUS} / 2 AND bool_and(utilization_pct = 100)
   FROM gpus WHERE removed_at IS NULL AND sampled_at > now() - interval '10 seconds'"

forward
[[ "$("${KCTL[@]}" get --raw "${SIM}/state" | sed -n 's/^ *"running": \([a-z]*\),\{0,1\}$/\1/p' | head -1)" == false ]] \
  || fail "the simulator is replaying before the check starts"
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'")" == 0 ]] || fail "a run is going before the check starts"

echo "== Check 1: sign-in leads to the Sites page, which lists both sites"
status GET /sign-in >/dev/null
code=$(status POST /sign-in --data-urlencode "token=$(token)" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
[[ "${code}" == 303 && "$(location)" == /sites ]] || fail "sign-in: status ${code} to \"$(location)\", want 303 to /sites"
# Sites a failed run of this check left behind.
for name in "${NEW_EV}" "${NEW_SOLAR}" "${NEW_RACK}" "${NEW_ROOM}" "${NEW_VENUE}"; do
  if [[ -n "$(site_id "${name}")" ]]; then
    delete_site "${name}"
  fi
done
code=$(status GET /sites)
[[ "${code}" == 200 ]] || fail "GET /sites: status ${code}, want 200"
for want in "${GARAGE}" "EV charging site" "Grid connection ${GARAGE_LIMIT_KW} kW" "Charger peak ${GARAGE_PEAK_KW} kW" \
  "${ROOFTOP}" "Solar + battery" "The ${WANT_GPUS} GPUs here are simulated. Nothing real is touched. Sites share them, and one replay runs at a time." \
  "Install on real GPUs"; do
  says "${want}" || fail "the Sites page does not say \"${want}\": $(text | cut -c1-600)"
done
ok "1: the Sites page lists ${GARAGE} and ${ROOFTOP}"

echo "== Check 2: New site"
code=$(status GET /sites/new)
[[ "${code}" == 200 ]] || fail "GET /sites/new: status ${code}, want 200"
for want in "The limit is fixed" "Data center rack" "Room or closet" "Temporary venue" \
  "The limit moves" "EV charging site" "Solar + battery"; do
  says "${want}" || fail "New site does not say \"${want}\": $(text | cut -c1-400)"
done
[[ "$(grep -o 'name="place" value="[^"]*"' "${WORK}/body" | sed 's/.*value="//; s/"$//' | sort | tr '\n' ' ')" == "rack room shared solar_battery venue " ]] \
  || fail "New site lets these types be chosen: $(grep -o 'name="place" value="[^"]*"' "${WORK}/body" | tr '\n' ' '), want rack, room, venue, shared and solar_battery"
says "Coming soon" && fail "New site still tags a type \"Coming soon\""
ok "2: New site shows five types in two groups, and each can be chosen"
before=$(sql "SELECT count(*) FROM sites")
# A charger peak above its grid connection is refused, and no site is made.
code=$(new_site "name=${NEW_EV}" "place=shared" "limit=${GARAGE_PEAK_KW}" "peak_kw=${GARAGE_LIMIT_KW}")
[[ "${code}" == 400 ]] && says "Charger peak cannot be above the grid connection." \
  || fail "Create site with a charger peak of ${GARAGE_LIMIT_KW} kW on a grid connection of ${GARAGE_PEAK_KW} kW: status ${code}, want 400 and \"Charger peak cannot be above the grid connection.\": $(text | cut -c1-300)"
[[ "$(sql "SELECT count(*) FROM sites")" == "${before}" ]] || fail "the refused form made a site"
ok "2: a charger peak of ${GARAGE_LIMIT_KW} kW on a grid connection of ${GARAGE_PEAK_KW} kW is refused: \"Charger peak cannot be above the grid connection.\""
code=$(new_site "name=${NEW_EV}" "place=shared" "limit=5000" "peak_kw=${GARAGE_PEAK_KW}")
[[ "${code}" == 303 && "$(location)" == /replay ]] \
  || fail "Create site as an EV charging site with 5000 kW: status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
[[ "$(stored site.name)|$(stored site.place)|$(stored site.kind)|$(stored site.connection_limit)" == "${NEW_EV}|shared|grid|5000000" ]] \
  || fail "the new EV charging site is stored as \"$(stored site.name)|$(stored site.place)|$(stored site.kind)|$(stored site.connection_limit)\", want \"${NEW_EV}|shared|grid|5000000\""
code=$(status GET /site)
[[ "${code}" == 200 ]] && says "That is 5 MW. These fields are in kW." \
  || fail "the Site page of a site with 5000 kW does not say that it is 5 MW: $(text | cut -c1-400)"
ok "2: an EV charging site with 5000 typed as its grid connection is created, and its Site page says \"That is 5 MW. These fields are in kW.\""
code=$(new_site "name=${NEW_SOLAR}" "place=solar_battery" "pv=${NEW_PV_KW}" "inverter=${NEW_INVERTER_KW}" "battery=${NEW_BATTERY_KWH}" "reserve=15")
[[ "${code}" == 303 && "$(location)" == /replay ]] \
  || fail "Create site as Solar + battery: status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
[[ "$(stored site.name)|$(stored site.place)|$(stored site.pv_peak)|$(stored site.battery_capacity)" == "${NEW_SOLAR}|solar_battery|$((SOLAR_PV_W * 6 / 10))|$((SOLAR_BATTERY_WH * 20 / 32))" ]] \
  || fail "the new solar site is stored as \"$(stored site.name)|$(stored site.place)|$(stored site.pv_peak)|$(stored site.battery_capacity)\", want \"${NEW_SOLAR}|solar_battery|$((SOLAR_PV_W * 6 / 10))|$((SOLAR_BATTERY_WH * 20 / 32))\""
code=$(new_site "name=${NEW_RACK}" "place=rack" "rack_kw=${CHECK_RACK_KW}")
[[ "${code}" == 303 && "$(location)" == /replay ]] \
  || fail "Create site as a data center rack: status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
[[ "$(stored site.name)|$(stored site.place)|$(stored site.kind)|$(stored site.connection_limit)" == "${NEW_RACK}|rack|grid|$((CHECK_RACK_KW * 1000))" ]] \
  || fail "the new rack is stored as \"$(stored site.name)|$(stored site.place)|$(stored site.kind)|$(stored site.connection_limit)\", want \"${NEW_RACK}|rack|grid|$((CHECK_RACK_KW * 1000))\""
code=$(new_site "name=${NEW_ROOM}" "place=room" "amps=${CHECK_ROOM_AMPS}" "volts=230" "share=80" "supply=single_phase")
[[ "${code}" == 303 && "$(location)" == /replay ]] \
  || fail "Create site as a room or closet: status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
[[ "$(stored site.name)|$(stored site.place)|$(stored site.kind)|$(stored site.connection_limit)" == "${NEW_ROOM}|room|grid|${ROOM_W}" ]] \
  || fail "the new room is stored as \"$(stored site.name)|$(stored site.place)|$(stored site.kind)|$(stored site.connection_limit)\", want \"${NEW_ROOM}|room|grid|${ROOM_W}\""
code=$(new_site "name=${NEW_VENUE}" "place=venue" "amps=${CHECK_VENUE_AMPS}" "volts=230" "share=80" "supply=single_phase")
[[ "${code}" == 303 && "$(location)" == /replay ]] \
  || fail "Create site as a temporary venue: status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
[[ "$(stored site.name)|$(stored site.place)|$(stored site.kind)|$(stored site.connection_limit)" == "${NEW_VENUE}|venue|grid|${VENUE_W}" ]] \
  || fail "the new venue is stored as \"$(stored site.name)|$(stored site.place)|$(stored site.kind)|$(stored site.connection_limit)\", want \"${NEW_VENUE}|venue|grid|${VENUE_W}\""
[[ "$(sql "SELECT count(*) FROM sites")" == $((before + 5)) ]] || fail "after five new sites there are $(sql "SELECT count(*) FROM sites") sites, want $((before + 5))"
ok "2: a site of each of the five types was created"

echo "== Check 3: opening a site changes Replay and Site to that site's"
open_site "${GARAGE}"
code=$(status GET /replay)
[[ "${code}" == 200 ]] && says "Charger data" && ! says "Solar data" || fail "the Replay page of ${GARAGE} is not an EV charging site's: $(text | cut -c1-300)"
status GET /site >/dev/null
[[ "$(value site-name)|$(value limit)|$(value peak)" == "${GARAGE}|${GARAGE_LIMIT_KW}|${GARAGE_PEAK_KW}" ]] \
  || fail "the Site page of ${GARAGE} holds \"$(value site-name)|$(value limit)|$(value peak)\", want \"${GARAGE}|${GARAGE_LIMIT_KW}|${GARAGE_PEAK_KW}\""
open_site "${ROOFTOP}"
code=$(status GET /replay)
[[ "${code}" == 200 ]] && says "Solar data" && ! says "Charger data" || fail "the Replay page of ${ROOFTOP} is not a solar site's: $(text | cut -c1-300)"
status GET /site >/dev/null
ROOF_BATTERY=$(value batt)
[[ "$(value site-name)" == "${ROOFTOP}" && -n "${ROOF_BATTERY}" ]] || fail "the Site page of ${ROOFTOP} holds \"$(value site-name)\" with a battery of \"${ROOF_BATTERY}\" kWh"
ok "3: Replay and Site are ${GARAGE}'s after opening it, and ${ROOFTOP}'s after opening that"

echo "== Check 4: the Site page edits the site, and Settings has no form"
open_site "${NEW_SOLAR}"
status GET /site >/dev/null
code=$(status POST /site --data-urlencode "token=$(token)" --data-urlencode "name=${NEW_SOLAR}" \
  --data-urlencode "pv=${NEW_PV_KW}" --data-urlencode "inverter=${NEW_INVERTER_KW}" --data-urlencode "battery=${EDITED_BATTERY_KWH}" --data-urlencode "reserve=15")
[[ "${code}" == 303 && "$(location)" == "/site?saved=1" ]] \
  || fail "Save on the Site page: status ${code} to \"$(location)\", want 303 to /site?saved=1: $(text | cut -c1-300)"
[[ "$(stored site.battery_capacity)" == $((SOLAR_BATTERY_WH * 25 / 32)) ]] || fail "Save stored the battery as \"$(stored site.battery_capacity)\" Wh, want $((SOLAR_BATTERY_WH * 25 / 32))"
code=$(status GET /settings)
[[ "${code}" == 200 ]] || fail "GET /settings: status ${code}, want 200"
grep -q 'action="/settings"' "${WORK}/body" && fail "the Settings page has a form that posts to /settings"
# The side menu has two kinds of form on every page: the sites of its site
# list, and Sign out.
[[ "$(grep -o '<form [^>]*action="[^"]*"' "${WORK}/body" | sed 's/.*action="//; s/"$//' | sort -u | tr '\n' ' ')" == "/sign-out /sites/open " ]] \
  || fail "the Settings page has these forms: $(grep -o '<form [^>]*action="[^"]*"' "${WORK}/body" | tr '\n' ' '), want the side menu's site list and Sign out only"
ok "4: the Site page stored a battery of ${EDITED_BATTERY_KWH} kWh, and the Settings page has no form"
open_site "${ROOFTOP}"
status GET /site >/dev/null
[[ "$(value batt)" == "${ROOF_BATTERY}" ]] \
  || fail "after the change on ${NEW_SOLAR}, ${ROOFTOP}'s battery reads $(value batt) kWh, it was ${ROOF_BATTERY}"
ok "3: the number changed on ${NEW_SOLAR} left ${ROOFTOP}'s as it was"

echo "== Check 5: the days of the EV charging site"
open_site "${GARAGE}"
code=$(status GET /replay)
[[ "${code}" == 200 ]] || fail "GET /replay: status ${code}, want 200"
for want in "Apartment garage" "Busiest day" "Typical weekday" "Typical week"; do
  says "${want}" || fail "the Replay page of ${GARAGE} does not list \"${want}\": $(text | cut -c1-400)"
done
grep -qi 'data-day="load-office\|>Office' "${WORK}/body" && fail "the Replay page of ${GARAGE} lists an office day"
for file in "${BUSIEST}" "${WEEKDAY}" "${WEEK}"; do
  grep -qF "data-day=\"${file}\"" "${WORK}/body" || fail "the Replay page of ${GARAGE} does not list ${file}"
done
# The line under a day's chart: the garage's days are recorded at 24 kW,
# and the fleet's charger peak is that or smaller.
SIZE_LINE=$(awk -v peak="${GARAGE_PEAK_KW}" 'BEGIN {
  times = 24 / peak
  if (times <= 1.05) { print "The recorded site peaks at 24 kW, the same as this site. Shown at its real size."; exit }
  shown = times >= 9.95 ? sprintf("%.0f", times) : sprintf("%.1f", times)
  sub(/\.0$/, "", shown)
  printf "The recorded site peaks at 24 kW. This site'"'"'s chargers peak at %s kW, so the day is shown %s times smaller. Only the size is changed.", peak, shown
}')
for file in "${BUSIEST}" "${WEEKDAY}" "${WEEK}"; do
  code=$(status GET "/replay?day=${file}")
  [[ "${code}" == 200 ]] || fail "GET /replay of ${file}: status ${code}, want 200"
  says "Garage smart meter, apartment buildings in Norway. Hourly. CC BY 4.0." \
    || fail "${file} does not show its source's caption and licence: $(text | cut -c1-400)"
  grep -q '<a href="https://[^"]*" target="_blank" rel="noopener noreferrer"[^>]*>Source' "${WORK}/body" \
    || fail "${file} has no https link to its source"
  says "${SIZE_LINE}" \
    || fail "${file} does not say \"${SIZE_LINE}\": $(text | sed -n 's/.*\(The recorded site.\{0,160\}\).*/\1/p')"
done
ok "5: ${GARAGE} lists its three days and no office day, each with its source's caption, licence, link and recorded peak"

echo "== Check 6: the garage's busiest day on ${GARAGE_LIMIT_KW} kW with a ${GARAGE_PEAK_KW} kW charger peak"
run_to_end "${BUSIEST}" 144 refused_while_running
read -r shoots longest total < <("${PSQL[@]}" -AtF' ' -c "SELECT coalesce(overshoots, -1), coalesce(round(longest_over_wall_seconds::numeric, 1), -1),
  coalesce(round(over_wall_seconds::numeric, 1), -1) FROM replay_runs ORDER BY id DESC LIMIT 1")
code=$(status GET /results)
[[ "${code}" == 200 ]] || fail "GET /results after the run: status ${code}, want 200"
echo "check-console-sites: the run was kept with ${shoots} overshoots, the longest ${longest} s, ${total} s in all. The page lists:"
# One line for each overshoot: its time, the charger load, how far over
# and how long until back under.
tr '\n' ' ' <"${WORK}/body" | sed 's/<tr data-overshoot>/\n<tr data-overshoot>/g; s/<\/tbody>/\n/g' | grep '^<tr data-overshoot>' \
  | sed 's/<[^>]*>/ /g' | tr -s ' ' | sed 's/^ //; s/ $//' >"${WORK}/overshoots" || true
sed 's/^/  /' "${WORK}/overshoots"
says "Busiest day" || fail "the Results page is not the busiest day's: $(text | cut -c1-300)"
[[ "$(wc -l <"${WORK}/overshoots" | tr -d ' ')" == "${shoots}" ]] \
  || fail "the Results page lists $(wc -l <"${WORK}/overshoots" | tr -d ' ') overshoots, the run was kept with ${shoots}"
# The check is not tuned to pass: a run that is over for longer fails
# here, with what happened printed above.
while read -r line; do
  [[ "${line}" =~ \ ([0-9]+)\ s$ ]] || fail "an overshoot's length is not in seconds: \"${line}\""
  ((BASH_REMATCH[1] < WITHIN_S)) || fail "an overshoot lasted ${BASH_REMATCH[1]} s, want under ${WITHIN_S}: \"${line}\""
done <"${WORK}/overshoots"
awk -v s="${longest}" -v w="${WITHIN_S}" 'BEGIN { exit !(s >= 0 && s < w) }' \
  || fail "the longest overshoot of the run was ${longest} s of the wall clock, want under ${WITHIN_S}"
grep -q 'data-verdict="good"' "${WORK}/body" && says "Limit held" \
  || fail "the Results page of the busiest day does not say \"Limit held\": $(text | cut -c1-400)"
GARAGE_RUN=$(last_run id)
ok "6: the busiest day ended \"Limit held\": ${shoots} overshoots, each in seconds and under ${WITHIN_S}, the longest ${longest} s"

echo "== Check 6a: the same day with a fixed cap of ${FIXED_FULL_W} W, full power"
status GET "/replay?day=${BUSIEST}" >/dev/null
says "These GPUs accept ${GPU_MIN_W} to ${GPU_MAX_W} W. ${FIXED_SAFE_W} W fits under the grid connection at charger peak." \
  || fail "the Replay page does not say that ${FIXED_SAFE_W} W fits: $(text | sed -n 's/.*\(These GPUs accept.\{0,120\}\).*/\1/p')"
run_to_end "${BUSIEST}" 144 "" "${FIXED_FULL_W}"
FULL_RUN=$(last_run id)
no_hold "${FIXED_FULL_W}"
code=$(status GET /results)
[[ "${code}" == 200 ]] || fail "GET /results after the run: status ${code}, want 200"
echo "check-console-sites: fixed cap ${FIXED_FULL_W} W: $(last_run "overshoots || ' overshoots, the longest ' || round(longest_over_wall_seconds::numeric, 1) || ' s, ' || round(over_wall_seconds::numeric, 1) || ' s in all'"), GPU energy $(energy_of "${FULL_RUN}") kWh"
# Not tuned to pass: full power with the chargers at their evening load
# is over the grid connection for three site hours.
grep -q 'data-verdict="bad"' "${WORK}/body" && says "Over the limit" && says "Fixed cap ${FIXED_FULL_W} W" \
  || fail "the Results page of the ${FIXED_FULL_W} W replay does not say \"Over the limit\" and \"Fixed cap ${FIXED_FULL_W} W\": $(text | cut -c1-400)"
compare_page /results/compare "${FULL_RUN}" "${GARAGE_RUN}" \
  "Same day, same site. Replay A held every GPU at ${FIXED_FULL_W} W. Replay B followed the site."
ok "6a: the fixed cap of ${FIXED_FULL_W} W ended \"Over the limit\", and Compare sets it beside the replay that followed the site"

echo "== Check 6b: the same day with a fixed cap of ${FIXED_SAFE_W} W, what fits at charger peak"
run_to_end "${BUSIEST}" 144 "" "${FIXED_SAFE_W}"
SAFE_RUN=$(last_run id)
no_hold "${FIXED_SAFE_W}"
code=$(status GET /results)
[[ "${code}" == 200 ]] || fail "GET /results after the run: status ${code}, want 200"
echo "check-console-sites: fixed cap ${FIXED_SAFE_W} W: $(last_run "overshoots || ' overshoots, the longest ' || round(longest_over_wall_seconds::numeric, 1) || ' s, ' || round(over_wall_seconds::numeric, 1) || ' s in all'"), GPU energy $(energy_of "${SAFE_RUN}") kWh. Following the site: $(energy_of "${GARAGE_RUN}") kWh"
grep -q 'data-verdict="good"' "${WORK}/body" && says "Limit held" && says "Fixed cap ${FIXED_SAFE_W} W" \
  || fail "the Results page of the ${FIXED_SAFE_W} W replay does not say \"Limit held\" and \"Fixed cap ${FIXED_SAFE_W} W\": $(text | cut -c1-400)"
says "WattPlane brought" && fail "the Results page of a fixed-cap replay credits WattPlane with its limits"
compare_page /results/compare "${SAFE_RUN}" "${FULL_RUN}" \
  "Same day, same site. Replay A held every GPU at ${FIXED_SAFE_W} W. Replay B held every GPU at ${FIXED_FULL_W} W."
compare_page "/results/compare?b=${GARAGE_RUN}" "${SAFE_RUN}" "${GARAGE_RUN}" \
  "Same day, same site. Replay A held every GPU at ${FIXED_SAFE_W} W. Replay B followed the site."
[[ "$(tr '\n' ' ' <"${WORK}/body" | sed 's/data-compare-run="/\n/g' | grep -c '^Replay [AB]".*Limit held')" == 2 ]] \
  || fail "the two cards of Compare do not both say \"Limit held\": $(text | cut -c1-600)"
# The claim, not tuned to pass: inside the same grid connection,
# following the site gets more GPU energy than the fixed cap that is safe
# at charger peak.
says "Replay B: " && [[ "$(text)" =~ Replay\ B:\ [0-9.]+\ kWh\ more\ than\ Replay\ A ]] \
  || fail "Compare does not say that the replay that followed the site got more GPU energy than the ${FIXED_SAFE_W} W one: $(energy_of "${GARAGE_RUN}") against $(energy_of "${SAFE_RUN}") kWh: $(text | sed -n 's/.*\(GPU energy.\{0,120\}\).*/\1/p')"
ok "6b: the fixed cap of ${FIXED_SAFE_W} W ended \"Limit held\", and following the site got more GPU energy: $(text | sed -n 's/.*\(Replay B: [0-9.]* kWh more than Replay A[^ ]*\( ([0-9]*%)\)\{0,1\}\).*/\1/p')"

echo "== Check 7: the sunny day on the solar site"
open_site "${ROOFTOP}"
run_to_end "${SUNNY}" 288
code=$(status GET /results)
[[ "${code}" == 200 ]] || fail "GET /results after the run: status ${code}, want 200"
grep -q 'data-verdict="good"' "${WORK}/body" && says "No downtime" \
  || fail "the Results page of the sunny day does not say \"No downtime\" ($(last_run dark_seconds) s down): $(text | cut -c1-400)"
says "Sunny day" && ! says "Busiest day" || fail "the Results page of ${ROOFTOP} is not the sunny day's alone: $(text | cut -c1-300)"
ROOF_RUN=$(last_run id)
[[ "$(sql "SELECT count(DISTINCT site_id) FROM replay_runs WHERE id IN (${GARAGE_RUN}, ${ROOF_RUN})")" == 2 ]] \
  || fail "the two runs are kept under the same site"
ok "7: the sunny day ended \"No downtime\""
open_site "${GARAGE}"
code=$(status GET /results)
[[ "${code}" == 200 ]] && says "Busiest day" && says "Limit held" && ! says "Sunny day" \
  || fail "the Results page of ${GARAGE} does not show its own run alone: $(text | cut -c1-300)"
ok "7: each site's Results page shows its own run"

echo "== Check 7a: a rack, a room and a venue each replay a day to a result"
# fixed_site NAME LIMIT replays the day of a site whose limit is fixed and
# reads its result. LIMIT is the limit as the result names it.
fixed_site() {
  local line
  open_site "$1"
  run_to_end "${PLAIN_DAY}" 288
  code=$(status GET /results)
  [[ "${code}" == 200 ]] || fail "GET /results of $1: status ${code}, want 200"
  grep -q 'data-verdict="' "${WORK}/body" || fail "the Results page of $1 has no result: $(text | cut -c1-300)"
  says "$2" || fail "the Results page of $1 does not say \"$2\": $(text | cut -c1-400)"
  line=$(tr '\n' ' ' <"${WORK}/body" | grep -o '<p data-run-line[^>]*>.*' | sed 's/<\/p>.*//; s/<[^>]*>/ /g' | tr -s ' ' | sed 's/^ //; s/ $//')
  [[ "${line}" == Simulation*"${WANT_GPUS}"* ]] \
    || fail "the run line of $1 is \"${line}\", want the tag \"Simulation\" and the ${WANT_GPUS} GPUs"
  ok "7a: $1 replayed a day to a result ($(grep -o 'data-verdict="[a-z]*"' "${WORK}/body" | head -1 | sed 's/.*="//; s/"$//')), which says \"$2\" and \"${line}\""
}
fixed_site "${NEW_RACK}" "Rack power ${CHECK_RACK_KW} kW"
fixed_site "${NEW_ROOM}" "Breaker $(kw "${ROOM_W}") kW"
fixed_site "${NEW_VENUE}" "Breaker $(kw "${VENUE_W}") kW"

echo "== Check 8: deleting a site keeps the others and their runs"
runs=$(sql "SELECT count(*) FROM replay_runs WHERE id IN (${GARAGE_RUN}, ${ROOF_RUN})")
delete_site "${NEW_EV}"
[[ -z "$(site_id "${NEW_EV}")" ]] || fail "${NEW_EV} is still on the Sites page after Delete site"
for name in "${GARAGE}" "${ROOFTOP}" "${NEW_SOLAR}" "${NEW_RACK}" "${NEW_ROOM}" "${NEW_VENUE}"; do
  [[ -n "$(site_id "${name}")" ]] || fail "${name} is gone from the Sites page after ${NEW_EV} was deleted"
done
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE id IN (${GARAGE_RUN}, ${ROOF_RUN})")" == "${runs}" ]] \
  || fail "deleting ${NEW_EV} removed a run of another site"
for name in "${NEW_SOLAR}" "${NEW_RACK}" "${NEW_ROOM}" "${NEW_VENUE}"; do
  delete_site "${name}"
done
[[ "$(sql "SELECT count(*) FROM sites")" == "${before}" ]] || fail "after the deletes there are $(sql "SELECT count(*) FROM sites") sites, want ${before}"
open_site "${GARAGE}"
code=$(status GET /results)
[[ "${code}" == 200 ]] && says "Limit held" || fail "${GARAGE}'s result is gone after the deletes: $(text | cut -c1-300)"
ok "8: the five sites of the check were deleted, and ${GARAGE} and ${ROOFTOP} keep their runs"

echo "check-console-sites: OK"
