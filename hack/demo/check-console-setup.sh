#!/usr/bin/env bash
# Checks the first visit to the web console on a fresh cluster made by
# hack/kind-up.sh, over HTTP the way a browser would:
#
#   1. the first sign-in leads to "Create your site", filled in with the
#      simulator's site; a wrong value is refused and nothing is stored;
#   2. "Create site" stores the name and the four sizes and leads to "Add
#      your GPU servers", which lists the two servers and lets the next
#      step start;
#   3. signed in again, the console leads to the Replay page;
#   4. a battery size changed on Settings is the one the next run plays
#      on: the run keeps it, and the best fixed limit its result shows is
#      the simulator's for that battery, not for the configured one;
#   5. after that run the step bar is gone, and sign-in opens Overview.
#
# The run is the recorded day at speed 288: about 5 minutes. Needs kubectl
# and curl, and a cluster on which no site has been created and no replay
# run from the console (make kind-check).
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18092}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
# From deploy/kind/fake-gpu-operator-values.yaml and cluster.yaml.
WANT_GPUS=8
WANT_SERVERS=2
# The day replayed, at the fastest speed the Replay page offers.
DAY="aemo-solar-2019-09-07.csv"
SPEED=288
# The site's name, and the battery Settings changes to: a quarter larger
# than the simulator's.
NAME="Check site"
BATTERY_SHARE=1.25
KCTL=(kubectl --context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
SIM="/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy"

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARD_PID=""
GOING=""

cleanup() {
  if [[ -n "${GOING}" ]]; then
    status GET /replay/run >/dev/null 2>&1 || true
    status POST /replay/stop --data-urlencode "token=$(token)" >/dev/null 2>&1 || true
  fi
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  rm -rf "${WORK}"
}
trap cleanup EXIT

sql() {
  "${PSQL[@]}" -At -c "$1"
}
fail() {
  echo "check-console-setup: FAILED: $1" >&2
  echo "-- the site's settings:" >&2
  sql "SELECT key || '=' || value FROM settings WHERE key LIKE 'site.%' ORDER BY key" >&2 || true
  echo "-- the runs the console kept:" >&2
  "${PSQL[@]}" -c "SELECT id, trace, speed, outcome, failure, battery_capacity_wh, pv_peak_w, rated_ac_w, battery_reserve_pct,
    best_fixed FROM replay_runs ORDER BY id" >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-console --tail 30 >&2 || true
  exit 1
}

# forward starts the forwarded port, again if it has gone.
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
# value ID prints the value of the input ID on the page in ${WORK}/body.
value() {
  grep -o "id=\"$1\" name=\"[^\"]*\" type=\"text\"[^>]* value=\"[^\"]*\"" "${WORK}/body" | head -1 | sed 's/.*value="//; s/"$//'
}
# current prints the step the page's step bar marks as the page's own, or
# nothing when the page has no step bar.
current() {
  tr '\n' ' ' <"${WORK}/body" | grep -o '<li aria-current="step"[^<]*<span[^>]*>[0-9]</span>[^<]*' \
    | sed 's/.*<\/span>//' | head -1 || true
}
# sign_in signs in afresh and prints where sign-in leads.
sign_in() {
  local code
  rm -f "${JAR}"
  status GET /sign-in >/dev/null
  code=$(status POST /sign-in --data-urlencode "token=$(token)" \
    --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
  [[ "${code}" == "303" ]] || fail "sign-in: status ${code}, want 303"
  location
}
# site_form PATH NAME PV INVERTER BATTERY RESERVE posts the site's form to
# PATH, with the token of the page in ${WORK}/body, and prints the status.
site_form() {
  status POST "$1" --data-urlencode "token=$(token)" --data-urlencode "name=$2" \
    --data-urlencode "pv=$3" --data-urlencode "inverter=$4" --data-urlencode "battery=$5" --data-urlencode "reserve=$6"
}
# field NAME prints one field of an answer read on standard input.
field() {
  sed -n "s/^ *\"$1\": \"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}\$/\1/p" | head -1
}
# battery_field NAME prints one field of the battery in GET /site.
battery_field() {
  sed -n '/"battery"/,/}/p' "${WORK}/site.json" | field "$1"
}
# kilo NUMBER writes watts as kW, or watt-hours as kWh, the way the form
# shows them: at most three decimals, no zeros at the end.
kilo() {
  awk -v v="$1" 'BEGIN { s = sprintf("%.3f", v / 1000); sub(/0+$/, "", s); sub(/\.$/, "", s); print s }'
}
# plain NUMBER writes a number the same way, without dividing it.
plain() {
  kilo "$(awk -v v="$1" 'BEGIN { print v * 1000 }')"
}
last_run() {
  sql "SELECT $1 FROM replay_runs ORDER BY id DESC LIMIT 1"
}
# hold BODY prints the simulator's answer to POST /hold.
hold() {
  printf '%s' "$1" >"${WORK}/hold.json"
  "${KCTL[@]}" create --raw "${SIM}/hold" -f "${WORK}/hold.json"
}

"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m >/dev/null
"${KCTL[@]}" apply -f deploy/kind/demo-workloads.yaml >/dev/null
"${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 3m >/dev/null \
  || fail "the demo pods are not all running"
[[ -z "$(sql "SELECT value FROM settings WHERE key = 'site.name'")" ]] \
  || fail "the site has a name already: this check needs a fresh cluster (make kind-down kind-up)"
[[ "$(sql "SELECT count(*) FROM replay_runs")" == "0" ]] \
  || fail "the console has run replays already: this check needs a fresh cluster (make kind-down kind-up)"

"${KCTL[@]}" get --raw "${SIM}/site" >"${WORK}/site.json" || fail "GET /site of the simulator failed"
PV_W=$(field pv_peak_w <"${WORK}/site.json")
RATED_W=$(field rated_ac_w <"${WORK}/site.json")
BATTERY_WH=$(battery_field capacity_wh)
RESERVE_PCT=$(battery_field reserve_pct)
[[ -n "${PV_W}" && -n "${RATED_W}" && -n "${BATTERY_WH}" && -n "${RESERVE_PCT}" ]] \
  || fail "GET /site of the simulator lacks a size: $(tr -s ' \n' ' ' <"${WORK}/site.json")"
NEW_BATTERY_WH=$(awk -v v="${BATTERY_WH}" -v s="${BATTERY_SHARE}" 'BEGIN { printf "%.0f", v * s }')

echo "== Check: the first sign-in leads to Create your site, filled in from the simulator"
where=$(sign_in)
[[ "${where}" == "/create-site" ]] || fail "the first sign-in leads to \"${where}\", want /create-site"
code=$(status GET /create-site)
[[ "${code}" == "200" ]] || fail "GET /create-site: status ${code}, want 200"
for pair in "pv:$(kilo "${PV_W}")" "inv:$(kilo "${RATED_W}")" "batt:$(kilo "${BATTERY_WH}")" "reserve:$(plain "${RESERVE_PCT}")"; do
  [[ "$(value "${pair%%:*}")" == "${pair#*:}" ]] \
    || fail "Create your site shows ${pair%%:*} as \"$(value "${pair%%:*}")\", want ${pair#*:} from the simulator's site"
done
[[ "$(current)" == "Create site" ]] || fail "the step bar marks \"$(current)\", want Create site"

code=$(site_form /create-site "${NAME}" "$(kilo "${PV_W}")" "$(kilo "${RATED_W}")" 0 "$(plain "${RESERVE_PCT}")")
[[ "${code}" == "400" ]] || fail "Create site with a battery of 0 kWh: status ${code}, want 400"
text | grep -qF "Enter a number of kWh above 0." || fail "Create site with a battery of 0 kWh does not say why it was refused"
[[ "$(sql "SELECT count(*) FROM settings WHERE key LIKE 'site.%'")" == "0" ]] || fail "a refused Create site stored a setting"
code=$(site_form /create-site "${NAME}" "$(kilo "${PV_W}")" "$(kilo "${RATED_W}")" "$(kilo "${BATTERY_WH}")" "$(plain "${RESERVE_PCT}")")
[[ "${code}" == "303" && "$(location)" == "/gpus/add" ]] \
  || fail "Create site: status ${code} to \"$(location)\", want 303 to /gpus/add"
[[ "$(sql "SELECT value FROM settings WHERE key = 'site.name'")" == "${NAME}" ]] || fail "Create site did not store the name"
[[ "$(sql "SELECT value FROM settings WHERE key = 'site.battery_capacity'")" == "$(plain "${BATTERY_WH}")" ]] \
  || fail "Create site stored the battery as \"$(sql "SELECT value FROM settings WHERE key = 'site.battery_capacity'")\" Wh, want ${BATTERY_WH}"
echo "check-console-setup: OK: Create site"

echo "== Check: Add your GPU servers lists the servers and lets the next step start"
for _ in $(seq 1 30); do
  status GET /gpus/add >/dev/null
  text | grep -qF "${WANT_GPUS} GPUs on ${WANT_SERVERS} servers are ready." && break
  sleep 2
done
text | grep -qF "${WANT_GPUS} GPUs on ${WANT_SERVERS} servers are ready." \
  || fail "Add your GPU servers does not say that ${WANT_GPUS} GPUs on ${WANT_SERVERS} servers are ready: $(text | cut -c1-600)"
[[ "$(text | grep -o 'Reporting' | wc -l)" == "${WANT_SERVERS}" ]] || fail "Add your GPU servers does not list ${WANT_SERVERS} servers as reporting"
grep -q '<a href="/replay" style="display: inline-flex; align-items: center; min-height: 46px' "${WORK}/body" \
  || fail "\"Continue to data\" does not lead to the Replay page"
grep -qF -- "--set site.token=wp_" "${WORK}/body" || fail "Add your GPU servers does not show the install command with the site's token"
text | grep -qF "${NAME}" || fail "the sidebar does not show the site's name"
[[ "$(current)" == "Add servers" ]] || fail "the step bar marks \"$(current)\", want Add servers"
echo "check-console-setup: OK: Add servers"

echo "== Check: signed in again, the console leads to the Replay page"
where=$(sign_in)
[[ "${where}" == "/replay" ]] || fail "sign-in with a site and its servers leads to \"${where}\", want /replay"
status GET /replay >/dev/null
[[ "$(current)" == "Choose data" ]] || fail "the step bar marks \"$(current)\", want Choose data"
echo "check-console-setup: OK: sign-in leads on"

echo "== Check: a battery changed on Settings is the one the next run plays on"
code=$(status GET /settings)
[[ "${code}" == "200" ]] || fail "GET /settings: status ${code}, want 200"
[[ "$(value site-name)" == "${NAME}" && "$(value batt)" == "$(kilo "${BATTERY_WH}")" ]] \
  || fail "Settings shows \"$(value site-name)\" with $(value batt) kWh, want the stored ${NAME} with $(kilo "${BATTERY_WH}") kWh"
code=$(site_form /settings "${NAME}" "$(kilo "${PV_W}")" "$(kilo "${RATED_W}")" "$(kilo "${NEW_BATTERY_WH}")" "$(plain "${RESERVE_PCT}")")
[[ "${code}" == "303" && "$(location)" == "/settings?saved=1" ]] \
  || fail "Save changes: status ${code} to \"$(location)\", want 303 to /settings?saved=1"
[[ "$(sql "SELECT value FROM settings WHERE key = 'site.battery_capacity'")" == "${NEW_BATTERY_WH}" ]] \
  || fail "Save changes stored the battery as \"$(sql "SELECT value FROM settings WHERE key = 'site.battery_capacity'")\" Wh, want ${NEW_BATTERY_WH}"

status GET "/replay?day=${DAY}&speed=${SPEED}" >/dev/null
code=$(status POST /replay/start --data-urlencode "token=$(token)" --data-urlencode "day=${DAY}" --data-urlencode "speed=${SPEED}")
[[ "${code}" == "303" && "$(location)" == "/replay/run" ]] \
  || fail "Start replay: status ${code} to \"$(location)\", want 303 to /replay/run: $(text | cut -c1-400)"
GOING="yes"
[[ "$(last_run battery_capacity_wh)" == "${NEW_BATTERY_WH}" ]] \
  || fail "the run keeps a battery of $(last_run battery_capacity_wh) Wh, want the ${NEW_BATTERY_WH} Wh stored on Settings"
status GET /replay/run >/dev/null
[[ "$(current)" == "Run" ]] || fail "the step bar marks \"$(current)\", want Run"
waited=0
while [[ "$(last_run outcome)" == "running" ]]; do
  (( waited < 86400 / SPEED + 180 )) || fail "the run is still going after ${waited} s"
  sleep 10
  waited=$(( waited + 10 ))
done
GOING=""
[[ "$(last_run outcome)" == "finished" ]] || fail "the run ended as \"$(last_run outcome)\" (\"$(last_run failure)\"), want finished"
for _ in $(seq 1 12); do
  [[ "$(last_run "best_fixed IS NOT NULL")" == "t" ]] && break
  sleep 5
done

# What the simulator calculates for the run's days, fleet and margin, with
# the battery of Settings and with the configured one.
body="\"trace\": \"${DAY}\", \"speed\": ${SPEED}, \"start\": \"14:00\", \"days\": 1, \"gpus\": $(last_run fleet_gpus), \"base_w\": $(last_run fleet_base_w), \"min_w\": $(last_run gpu_min_w), \"max_w\": $(last_run gpu_max_w), \"margin_pct\": $(last_run reserve_margin_pct)"
site="\"rated_ac_w\": ${RATED_W}, \"pv_peak_w\": ${PV_W}, \"battery\": {\"reserve_pct\": ${RESERVE_PCT}, \"capacity_wh\""
changed=$(hold "{${body}, \"site\": {${site}: ${NEW_BATTERY_WH}}}}" | field limit_w) || fail "POST /hold with the changed battery failed"
configured=$(hold "{${body}, \"site\": {${site}: ${BATTERY_WH}}}}" | field limit_w) || fail "POST /hold with the configured battery failed"
[[ -n "${changed}" && -n "${configured}" && "${changed}" != "${configured}" ]] \
  || fail "the best fixed limit is ${changed} W with ${NEW_BATTERY_WH} Wh and ${configured} W with ${BATTERY_WH} Wh: the check cannot tell the two apart"
[[ "$(last_run "(best_fixed->>'limit_w')")" == "${changed}" ]] \
  || fail "the run keeps a best fixed limit of $(last_run "(best_fixed->>'limit_w')") W, the simulator gives ${changed} W for the changed battery"
code=$(status GET /)
[[ "${code}" == "200" ]] || fail "GET / after the run: status ${code}, want 200"
text | grep -qF "Best fixed limit ${changed} W per GPU, calculated" \
  || fail "the Overview does not show the best fixed limit for the changed battery, ${changed} W: $(text | grep -o 'Best fixed limit[^,]*' | head -1)"
echo "check-console-setup: OK: the run played on ${NEW_BATTERY_WH} Wh; best fixed limit ${changed} W (${configured} W with ${BATTERY_WH} Wh)"

echo "== Check: after the run the step bar is gone, and sign-in opens Overview"
where=$(sign_in)
[[ "${where}" == "/" ]] || fail "sign-in after a finished run leads to \"${where}\", want /"
for path in /replay /gpus/add; do
  status GET "${path}" >/dev/null
  [[ -z "$(current)" ]] || fail "${path} still has the step bar after a finished run"
done
echo "check-console-setup: OK: the step bar is gone"

echo "check-console-setup: OK"
