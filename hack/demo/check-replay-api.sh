#!/usr/bin/env bash
# Starts and stops a replay on the mock inverter of the cluster made by
# hack/kind-up.sh over its HTTP routes, with no restart of it, and checks:
#
#   1. GET /traces lists the recorded day, and GET /site the site the
#      simulator was configured with;
#   2. POST /replay starts the recorded day at speed 144, and /state shows
#      the site time moving at that pace: 144 seconds for each second;
#   3. the site controller reads the replayed site: the site_time it stores
#      is the replay's;
#   4. POST /hold with every GPU at 350 W gives dark time, and with no
#      limit it finds the limit wattplane-sim -best-hold prints;
#   5. POST /replay/stop ends the replay: the scenario midday_surplus is
#      served again, and the controller's readings carry no site time.
#
# Needs kubectl, and the cluster up with its node agents (make kind-check) with the simulator on
# its scenarios, as make kind-check leaves it.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
# The recorded day, a file in the image, and its date.
TRACE="aemo-solar-2019-09-07.csv"
SPEED=144
# From deploy/kind: the fleet, and the controller's reserve margin.
GPUS=8
BASE_W=500
MIN_W=100
FULL_W=350
MARGIN_PCT=10
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-replay-api l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
SIM="/api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy"

WORK=$(mktemp -d)
STARTED=""
cleanup() {
  [[ -n "${STARTED}" ]] && post /replay/stop '{}' >/dev/null 2>&1 || true
  rm -rf "${WORK}"
}
trap cleanup EXIT

# get PATH prints the simulator's answer to a GET.
get() {
  "${KCTL[@]}" get --raw "${SIM}$1"
}
# post PATH BODY prints the simulator's answer to a POST of a JSON body.
post() {
  printf '%s' "$2" >"${WORK}/body.json"
  "${KCTL[@]}" create --raw "${SIM}$1" -f "${WORK}/body.json"
}
# field NAME prints one field of an answer read on standard input.
field() {
  sed -n "s/^ *\"$1\": \"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}\$/\1/p" | head -1
}
fail() {
  echo "check-replay-api: FAILED: $1" >&2
  get /state >&2 || true
  "${PSQL[@]}" -c "SELECT id, recorded_at, site_time, error, pv_mw, battery_mw, load_mw, min_soc_pct
    FROM supply_readings ORDER BY id DESC LIMIT 10" >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-sim --tail 20 >&2 || true
  exit 1
}
# latest_site_date prints the day of the site_time on the controller's
# newest good supply reading, or nothing if it carries none.
latest_site_date() {
  "${PSQL[@]}" -Atc "SELECT to_char(site_time AT TIME ZONE 'Australia/Brisbane', 'YYYY-MM-DD') FROM supply_readings
    WHERE id = (SELECT max(id) FROM supply_readings WHERE error IS NULL)"
}

"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-sim --timeout 3m >/dev/null
before=$(get /state) || fail "the simulator does not answer GET /state"
[[ "$(field running <<<"${before}")" == "false" ]] || fail "a replay is running before the check starts"

echo "== Check: the traces and the site"
traces=$(get /traces) || fail "GET /traces failed"
grep -q "\"name\": \"${TRACE}\"" <<<"${traces}" || fail "GET /traces does not list ${TRACE}"
grep -q '"full_output_hours"' <<<"${traces}" || fail "GET /traces gives no facts"
series=$(get "/traces/${TRACE}/series?points=24") || fail "GET /traces/${TRACE}/series failed"
[[ "$(field points <<<"${series}")" == "24" ]] || fail "the series does not have the 24 points asked for"
site=$(get /site) || fail "GET /site failed"
[[ "$(field pv_peak_w <<<"${site}")" == "10000" ]] || fail "GET /site does not give the configured solar peak of 10000 W"
echo "check-replay-api: OK: ${TRACE} is listed, with its facts and its series, and the site is the configured one"

echo "== Check: POST /replay starts the recorded day at speed ${SPEED}"
STARTED=1
started=$(post /replay "{\"trace\": \"${TRACE}\", \"speed\": ${SPEED}}") || fail "POST /replay failed"
[[ "$(field running <<<"${started}")" == "true" && "$(field name <<<"${started}")" == "${TRACE}" \
  && "$(field speed <<<"${started}")" == "${SPEED}" ]] || fail "POST /replay did not answer with a running replay of ${TRACE} at speed ${SPEED}: ${started}"
# The pod is the one that served the scenarios: nothing was restarted.
restarts=$("${KCTL[@]}" -n wattplane get pods -l app=wattplane-sim -o jsonpath='{.items[*].status.containerStatuses[*].restartCount}')
[[ "${restarts}" == "0" ]] || fail "the simulator's container restarted (${restarts})"

t1=$(field site_time <<<"$(get /state)"); r1=$("${PSQL[@]}" -Atc "SELECT extract(epoch FROM clock_timestamp())")
sleep 20
t2=$(field site_time <<<"$(get /state)"); r2=$("${PSQL[@]}" -Atc "SELECT extract(epoch FROM clock_timestamp())")
"${PSQL[@]}" -Atc "SELECT extract(epoch FROM '${t2}'::timestamptz - '${t1}'::timestamptz) / (${r2} - ${r1})
  BETWEEN ${SPEED} * 0.9 AND ${SPEED} * 1.1" | grep -qx t \
  || fail "the site time went from ${t1} to ${t2} in the real seconds from ${r1} to ${r2}: not ${SPEED} seconds for each second"
echo "check-replay-api: OK: the site time went from ${t1} to ${t2}, ${SPEED} seconds for each second"

echo "== Check: the site controller reads the replayed site"
got=""
for _ in $(seq 1 30); do
  got=$(latest_site_date)
  [[ "${got}" == 2019-09-* ]] && break
  sleep 2
done
[[ -n "${got}" ]] || fail "the controller's newest reading carries no site time a minute after the replay started"
[[ "${got}" == 2019-09-* ]] || fail "the controller's newest reading has the site date ${got}, not the replay's"
echo "check-replay-api: OK: the controller's newest reading has the site date ${got}"

echo "== Check: POST /hold"
fleet="\"trace\": \"${TRACE}\", \"gpus\": ${GPUS}, \"base_w\": ${BASE_W}, \"min_w\": ${MIN_W}, \"max_w\": ${FULL_W}, \"margin_pct\": ${MARGIN_PCT}"
full=$(post /hold "{${fleet}, \"limit_w\": ${FULL_W}}") || fail "POST /hold at ${FULL_W} W failed"
dark=$(field dark_hours <<<"${full}")
awk -v d="${dark}" 'BEGIN { exit !(d > 0) }' || fail "holding ${FULL_W} W gives ${dark} dark hours, want more than none: ${full}"
best=$(post /hold "{${fleet}}") || fail "POST /hold with no limit failed"
limit=$(field limit_w <<<"${best}")
printed=$("${KCTL[@]}" -n wattplane exec deployment/wattplane-sim -- /usr/local/bin/wattplane-sim \
  -config=/etc/wattplane/config/demo-day.yaml -best-hold -gpus "${GPUS}" -base-w "${BASE_W}" \
  -min-w "${MIN_W}" -max-w "${FULL_W}" -margin-pct "${MARGIN_PCT}") || fail "wattplane-sim -best-hold failed"
[[ -n "${limit}" && "${limit}" == "${printed}" ]] \
  || fail "POST /hold found ${limit} W, wattplane-sim -best-hold prints ${printed} W: ${best}"
[[ "$(field dark_hours <<<"${best}")" == "0" ]] || fail "the best fixed limit has dark time: ${best}"
echo "check-replay-api: OK: ${FULL_W} W is dark for ${dark} h; the best fixed limit is ${limit} W, as -best-hold prints"

echo "== Check: POST /replay/stop serves the scenario again"
stopped=$(post /replay/stop '{}') || fail "POST /replay/stop failed"
STARTED=""
[[ "$(field running <<<"${stopped}")" == "false" && "$(field scenario <<<"${stopped}")" == "midday_surplus" ]] \
  || fail "POST /replay/stop did not answer with the scenario midday_surplus: ${stopped}"
[[ "$(field id <<<"$(get /scenario)")" == "midday_surplus" ]] || fail "GET /scenario is not midday_surplus after the stop"
got="x"
for _ in $(seq 1 30); do
  got=$(latest_site_date)
  [[ -z "${got}" ]] && break
  sleep 2
done
[[ -z "${got}" ]] || fail "a minute after the stop the controller's newest reading still carries the site date ${got}"
echo "check-replay-api: OK: the scenario midday_surplus is served again, and the controller reads it"

echo "check-replay-api: OK"
