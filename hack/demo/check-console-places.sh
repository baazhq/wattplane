#!/usr/bin/env bash
# "Where are your GPUs?" on the web console of the cluster made by
# hack/kind-up.sh, over HTTP the way a browser would. It checks:
#
#   1  each of the five places can be chosen on "Create your site", and
#      stores its place and the site kind that goes with it
#   2  a room with 16 A, 230 V, single-phase, 80% stores a connection
#      limit of 2,944 W, and the page shows that sum
#   3  a venue with 32 A, 400 V, three-phase, 80% stores a limit of
#      17,736 W
#   4  a rack with 3 kW runs a replay, and the result says "Stayed under
#      the rack's power"
#   5  a solar site made before places were stored, with no place and no
#      kind, opens as "Solar and battery", and make demo still passes. Set
#      WATTPLANE_CONSOLE_PLACES_SOLAR=skip to leave make demo out.
#   6  changing a room to a shared connection keeps the room's run,
#      labelled "Room or closet"
#
# Checks 4 and 6 each replay a day at speed 288, five minutes. Check 5's
# make demo runs last because it takes longest. At the end the site's
# settings are put back as they were. About 15 minutes, and the time of
# make demo after that. Needs docker, kind, kubectl, helm and curl. Brings
# the cluster up if it is not.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18096}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
# The name the check gives the site while it has none.
NAME="Places check"
# The rack's power in kW, below the fleet's full draw of about 3.3 kW.
RACK_KW=3
# The speed of the two runs: a day in five minutes.
SPEED=288
# What every server draws without its GPUs.
NODE_BASE_W=250
WANT_GPUS=8
BMC_POWER_URL=http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics
KCTL=(kubectl --context "kind-${CLUSTER}")
CTL=("${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- /usr/local/bin/wattplane-ctl)
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
SIM="/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy"
# The settings of the site that the check changes.
KEYS="site.name site.kind site.place site.connection_limit site.breaker_amps site.voltage site.supply site.breaker_share"

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARD_PID=""
GOING=""
SAVED=""

sql() {
  "${PSQL[@]}" -At -c "$1"
}
# stored KEY prints the value stored for a setting, nothing if none is.
stored() {
  sql "SELECT value FROM settings WHERE key = '$1'"
}
# site prints the site's stored settings other than its name, as
# "key=value" words on one line.
site() {
  sql "SELECT coalesce(string_agg(key || '=' || value, ' ' ORDER BY key), '') FROM settings
    WHERE key LIKE 'site.%' AND key NOT IN ('site.name', 'site.pv_peak', 'site.rated_ac', 'site.battery_capacity', 'site.battery_reserve', 'site.other_load_peak')"
}
# restore puts the site's settings back as they were before the check.
restore() {
  local key
  [[ -n "${SAVED}" ]] || return 0
  for key in ${KEYS}; do
    "${CTL[@]}" set "${key}=$(cat "${WORK}/before.${key}")" >/dev/null 2>&1 || true
  done
}
cleanup() {
  if [[ -n "${GOING}" ]]; then
    stop_replay >/dev/null 2>&1 || true
  fi
  restore
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  rm -rf "${WORK}"
}
trap cleanup EXIT

fail() {
  echo "check-console-places: FAILED: $1" >&2
  echo "-- the site's settings:" >&2
  "${PSQL[@]}" -c "SELECT key, value FROM settings WHERE key LIKE 'site.%' ORDER BY key" >&2 || true
  echo "-- the runs the console kept:" >&2
  "${PSQL[@]}" -c "SELECT id, trace, site_kind, site_place, connection_limit_w, outcome, failure, readings, limit_readings,
    over_limit_readings FROM replay_runs ORDER BY id DESC LIMIT 5" >&2 || true
  "${KCTL[@]}" get --raw "${SIM}/state" >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-console --tail 30 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  exit 1
}
ok() {
  echo "check-console-places: OK: $1"
}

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
  sed "s/<[^>]*>/ /g; s/&#39;/'/g; s/&amp;/\&/g" "${WORK}/body" | tr -s ' \n\r\t' ' '
}
# says WHAT is true if the page in ${WORK}/body has the words.
says() {
  local page
  page=$(text)
  [[ "${page}" == *"$1"* ]]
}
# value ID prints the value of the input ID on the page in ${WORK}/body.
value() {
  grep -o "id=\"$1\" name=\"[^\"]*\" type=\"text\"[^>]* value=\"[^\"]*\"" "${WORK}/body" | head -1 | sed 's/.*value="//; s/"$//'
}
# chosen prints the place the form on the page in ${WORK}/body has
# checked.
chosen() {
  grep -o 'name="place" value="[^"]*" checked' "${WORK}/body" | head -1 | sed 's/.*value="//; s/" checked$//'
}
# save_site PATH [NAME=VALUE ...] posts the site's form to PATH with the
# token of the page in ${WORK}/body, and prints the status.
save_site() {
  local path="$1" args=() pair
  shift
  for pair in "$@"; do
    args+=(--data-urlencode "${pair}")
  done
  status POST "${path}" --data-urlencode "token=$(token)" "${args[@]}"
}
# settings_form [NAME=VALUE ...] opens Settings and saves the site's form
# there.
settings_form() {
  local code
  code=$(status GET /settings)
  [[ "${code}" == 200 ]] || fail "GET /settings: status ${code}, want 200"
  code=$(save_site /settings "name=${NAME}" "$@")
  [[ "${code}" == 303 && "$(location)" == "/settings?saved=1" ]] \
    || fail "Save changes with $*: status ${code} to \"$(location)\", want 303 to /settings?saved=1: $(text | cut -c1-300)"
}
last_run() {
  sql "SELECT $1 FROM replay_runs ORDER BY id DESC LIMIT 1"
}
stop_replay() {
  status GET /replay/run >/dev/null
  status POST /replay/stop --data-urlencode "token=$(token)"
}
# run_to_end starts a replay from the Replay page and waits for its end.
run_to_end() {
  local code waited=0
  code=$(status GET "/replay?speed=${SPEED}")
  [[ "${code}" == 200 ]] || fail "GET /replay: status ${code}, want 200"
  says "This day has nothing else on the connection" || fail "the Replay page has no line about the day: $(text | cut -c1-300)"
  says "Choose a day to replay" && fail "the Replay page of a site on a grid connection lists days"
  code=$(status POST /replay/start --data-urlencode "token=$(token)" --data-urlencode "speed=${SPEED}")
  [[ "${code}" == 303 && "$(location)" == "/replay/run" ]] \
    || fail "Start replay: status ${code} to \"$(location)\", want 303 to /replay/run: $(text | cut -c1-300)"
  GOING=yes
  echo "check-console-places: waiting for the run, $((86400 / SPEED / 60)) minutes"
  while [[ "$(last_run outcome)" == running ]]; do
    ((waited < 86400 / SPEED + 180)) || fail "the run is still going after ${waited} s"
    sleep 10
    waited=$((waited + 10))
  done
  GOING=""
  [[ "$(last_run outcome)" == finished ]] || fail "the run ended as \"$(last_run outcome)\" (\"$(last_run failure)\"), want finished"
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
settings=$("${CTL[@]}" settings) || fail "wattplane-ctl settings failed"
grep -q '^site\.place ' <<<"${settings}" \
  || fail "the cluster is from before places: its inventory manager has no site.place. Run make kind-up again"
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'")" == 0 ]] || fail "a run is going before the check starts"
[[ "$("${KCTL[@]}" get --raw "${SIM}/state" | sed -n 's/^ *"running": \([a-z]*\),\{0,1\}$/\1/p' | head -1)" == false ]] \
  || fail "the simulator is replaying before the check starts"

echo "== The workloads: four firm pods and four flexible ones, one GPU each"
"${KCTL[@]}" apply -f deploy/kind/demo-workloads.yaml >/dev/null
"${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 3m >/dev/null \
  || fail "the demo pods are not all running"
for pod in $("${KCTL[@]}" -n wattplane get pods -l app=wattplane-node-agent -o name); do
  "${KCTL[@]}" -n wattplane exec "${pod}" -c redfish-mock -- \
    curl -fsS -o /dev/null -X PATCH -H 'Content-Type: application/json' \
    -d "{\"PowerWatts\": {\"Reading\": ${NODE_BASE_W}}}" "${BMC_POWER_URL}" \
    || fail "could not set the mock BMC of ${pod}"
done
for _ in $(seq 1 60); do
  [[ "$(sql "SELECT (SELECT count(*) = 2 AND bool_and(base_power_mw = ${NODE_BASE_W} * 1000) FROM nodes)
    AND (SELECT count(*) = ${WANT_GPUS} AND bool_and(utilization_pct = 100) FROM gpus
      WHERE removed_at IS NULL AND sampled_at > now() - interval '10 seconds')")" == t ]] && break
  sleep 2
done
FULL_W=$(sql "SELECT ((SELECT sum(base_power_mw) FROM nodes) + (SELECT sum(max_limit_mw) FROM gpus WHERE removed_at IS NULL)) / 1000")
[[ -n "${FULL_W}" && $((RACK_KW * 1000)) -lt "${FULL_W}" ]] \
  || fail "the rack's ${RACK_KW} kW is not below the fleet's full draw, ${FULL_W:-unknown} W: the run would prove nothing"

# What is stored of the site now, to put back at the end.
for key in ${KEYS}; do
  stored "${key}" >"${WORK}/before.${key}"
done
SAVED=yes

status GET /sign-in >/dev/null
code=$(status POST /sign-in --data-urlencode "token=$(token)" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
[[ "${code}" == 303 ]] || fail "sign-in: status ${code}, want 303"

echo "== Check 5: a site with no place stored opens as the place of its kind"
"${CTL[@]}" set "site.name=${NAME}" site.place= site.kind= >/dev/null || fail "could not store the site of before places"
code=$(status GET /settings)
[[ "${code}" == 200 ]] || fail "GET /settings: status ${code}, want 200"
says "Where are your GPUs?" || fail "Settings does not ask where the GPUs are"
[[ "$(chosen)" == solar_battery ]] || fail "a site with no place and no kind opens as \"$(chosen)\", want solar_battery"
"${CTL[@]}" set site.kind=solar_battery >/dev/null || fail "could not store site.kind"
status GET /settings >/dev/null
[[ "$(chosen)" == solar_battery ]] || fail "a solar site with no place opens as \"$(chosen)\", want solar_battery"
"${CTL[@]}" set site.kind=grid >/dev/null || fail "could not store site.kind"
status GET /settings >/dev/null
[[ "$(chosen)" == shared ]] || fail "a grid site with no place opens as \"$(chosen)\", want shared"
ok "5: with no place stored a solar site opens as \"Solar and battery\" and a grid site as \"Shared connection\""

echo "== Checks 1 to 3: each place on Create your site"
# create PLACE KIND WANT [NAME=VALUE ...] opens "Create your site" on a
# site with no name, chooses the place and checks what was stored.
create() {
  local place="$1" kind="$2" want="$3" code
  shift 3
  "${CTL[@]}" set site.name= >/dev/null || fail "could not remove the site's name"
  code=$(status GET /create-site)
  [[ "${code}" == 200 ]] || fail "GET /create-site with no site name: status ${code}, want 200"
  says "Where are your GPUs?" || fail "Create your site does not ask where the GPUs are"
  grep -q "name=\"place\" value=\"${place}\"" "${WORK}/body" || fail "Create your site does not offer ${place}"
  code=$(save_site /create-site "name=${NAME}" "place=${place}" "$@")
  [[ "${code}" == 303 && "$(location)" == "/gpus/add" ]] \
    || fail "Create site as ${place}: status ${code} to \"$(location)\", want 303 to /gpus/add: $(text | cut -c1-300)"
  [[ "$(stored site.place)" == "${place}" && "$(stored site.kind)" == "${kind}" ]] \
    || fail "Create site as ${place} stored site.place=$(stored site.place) and site.kind=$(stored site.kind), want ${place} and ${kind}"
  [[ -z "${want}" || "$(stored site.connection_limit)" == "${want}" ]] \
    || fail "Create site as ${place} stored a connection limit of $(stored site.connection_limit) W, want ${want}"
  status GET /settings >/dev/null
  [[ "$(chosen)" == "${place}" ]] || fail "Settings opens as \"$(chosen)\" after Create site as ${place}"
}
"${CTL[@]}" set site.name= >/dev/null || fail "could not remove the site's name"
code=$(status GET /create-site)
[[ "${code}" == 200 ]] || fail "GET /create-site with no site name: status ${code}, want 200"
for want in "Data centre rack" "A rack with a set amount of power." "Room or closet" "An office, a lab or a comms room on a wall circuit." \
  "Temporary venue" "A stadium, a studio or an event, on the power you are given." "Shared connection" \
  "Vehicle chargers or a building on the same connection." "Solar and battery" "Panels and a battery, through an inverter."; do
  says "${want}" || fail "Create your site does not say \"${want}\""
done
# The four sizes of a solar site, as the form opens with them.
PV=$(value pv)
INV=$(value inv)
BATT=$(value batt)
RESERVE=$(value reserve)
[[ -n "${PV}" && -n "${INV}" && -n "${BATT}" && -n "${RESERVE}" ]] || fail "Create your site does not open with the four sizes of a solar site"

create rack grid $((RACK_KW * 1000)) "rack_kw=${RACK_KW}"
create shared grid 4500 "limit=4.5"
create solar_battery solar_battery "" "pv=${PV}" "inverter=${INV}" "battery=${BATT}" "reserve=${RESERVE}"
create room grid 2944 "amps=16" "volts=230" "supply=single_phase" "share=80"
says "16 A × 230 V × 80% = 2.9 kW for your GPUs and servers" \
  || fail "Settings does not show the sum of the room's breaker: $(text | sed -n 's/.*\(Share of the breaker.\{0,200\}\).*/\1/p')"
[[ "$(stored site.breaker_amps) $(stored site.voltage) $(stored site.supply) $(stored site.breaker_share)" == "16 230 single_phase 80" ]] \
  || fail "the room's four inputs are stored as \"$(site)\""
[[ "$(value amps) $(value volts) $(value share)" == "16 230 80" ]] \
  || fail "Settings opens the room with \"$(value amps) $(value volts) $(value share)\", want 16 230 80"
ok "2: a room with 16 A, 230 V, single-phase, 80% stores 2,944 W, and the page shows the sum"
create venue grid 17736 "amps=32" "volts=400" "supply=three_phase" "share=80"
says "1.732 × 400 V × 32 A × 80% = 17.7 kW for your GPUs and servers" || fail "Settings does not show the sum of the venue's breaker"
ok "3: a venue with 32 A, 400 V, three-phase, 80% stores 17,736 W"
ok "1: each of the five places can be chosen on Create your site and stores its place and kind"

# A breaker that cannot be: refused, and nothing stored.
before=$(site)
status GET /settings >/dev/null
for bad in "amps=0 volts=230 share=80" "amps=16 volts=-1 share=80" "amps=16 volts=230 share=0" "amps=16 volts=230 share=101"; do
  # shellcheck disable=SC2086 # one NAME=VALUE a word
  code=$(save_site /settings "name=${NAME}" "place=room" "supply=single_phase" ${bad})
  [[ "${code}" == 400 ]] || fail "Save changes for a room with ${bad}: status ${code}, want 400"
  [[ "$(site)" == "${before}" ]] || fail "a refused form with ${bad} changed the site to \"$(site)\""
done
ok "2: a breaker with no amps, volts below zero or a share outside 1 to 100 is refused"

echo "== Check 6: a run on a room, then the room becomes a shared connection"
settings_form "place=room" "amps=16" "volts=230" "supply=single_phase" "share=80"
run_to_end
ROOM_RUN=$(last_run id)
[[ "$(last_run "site_place || ' ' || site_kind || ' ' || connection_limit_w")" == "room grid 2944" ]] \
  || fail "the room's run was kept as \"$(last_run "site_place || ' ' || site_kind || ' ' || connection_limit_w")\", want \"room grid 2944\""
code=$(status GET /)
[[ "${code}" == 200 ]] || fail "GET / after the room's run: status ${code}, want 200"
says "Room or closet" || fail "the Overview does not label the run \"Room or closet\": $(text | cut -c1-300)"
says "Stayed under the breaker" \
  || fail "the room's result does not say \"Stayed under the breaker\" ($(last_run "over_limit_readings || ' of ' || limit_readings") readings over): $(text | cut -c1-400)"
settings_form "place=shared" "limit=2.944"
code=$(status GET /)
[[ "${code}" == 200 ]] || fail "GET / after the change to a shared connection: status ${code}, want 200"
[[ "$(last_run id)" == "${ROOM_RUN}" && "$(last_run site_place)" == room ]] || fail "the change of place changed the kept run"
says "Room or closet" && says "Stayed under the breaker" \
  || fail "after the change to a shared connection the earlier run is not labelled \"Room or closet\": $(text | cut -c1-300)"
grep -q 'data-run-kind[^>]*>Shared connection<' "${WORK}/body" && fail "the earlier run is labelled \"Shared connection\""
says "Connection limit" || fail "the Overview's tiles do not name the site's limit \"Connection limit\" after the change"
ok "6: the room's run is kept, labelled \"Room or closet\", after the site became a shared connection"

echo "== Check 4: a rack with ${RACK_KW} kW runs a replay"
settings_form "place=rack" "rack_kw=${RACK_KW}"
code=$(status GET /replay)
says "Rack power" || fail "the Replay page of a rack does not name the limit \"Rack power\""
run_to_end
code=$(status GET /)
[[ "${code}" == 200 ]] || fail "GET / after the rack's run: status ${code}, want 200"
says "Data centre rack" || fail "the Overview does not label the run \"Data centre rack\""
says "Stayed under the rack's power" \
  || fail "the rack's result does not say \"Stayed under the rack's power\" ($(last_run "over_limit_readings || ' of ' || limit_readings") readings over): $(text | cut -c1-400)"
[[ "$(last_run "over_limit_readings = 0 AND limit_readings > 0")" == t ]] \
  || fail "the rack's run was kept with $(last_run "over_limit_readings || ' of ' || limit_readings") readings over its power"
ok "4: a rack with ${RACK_KW} kW ran a replay: $(last_run "over_limit_readings || ' of ' || limit_readings") readings over, \"Stayed under the rack's power\""

echo "== Check 5: the solar site of before places, and make demo"
restore
"${CTL[@]}" set site.place= site.kind= >/dev/null || fail "could not remove the site's place and kind"
if [[ "${WATTPLANE_CONSOLE_PLACES_SOLAR:-}" == skip ]]; then
  echo "check-console-places: make demo left out: WATTPLANE_CONSOLE_PLACES_SOLAR=skip"
else
  hack/demo/demo.sh || fail "with no place and no kind stored, make demo fails"
  ok "5: with no place and no kind stored, make demo passes"
fi

echo "check-console-places: OK"
