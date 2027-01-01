#!/usr/bin/env bash
# Switches the mock inverter of the cluster made by hack/kind-up.sh from its
# scenarios to replaying the sample day (deploy/kind/wattplane.yaml, the
# ConfigMap wattplane-sim, replay.yaml), and checks:
#
#   1. the simulator's /state shows the site time moving at the replay's
#      speed, 144 seconds for each second: 24 hours in 10 minutes;
#   2. the battery's charge moves;
#   3. the site controller reads the simulator without errors, and what it
#      stores is what the simulator says;
#   4. the site_time the controller stores in Postgres, on the supply
#      reading and on the inverter's, is the simulator's site time, and
#      advances 144 seconds for each real second.
#
# Then it puts the scenarios back, and checks:
#
#   5. with the scenarios, whose inverter reports no time, site_time is NULL.
#
# Needs kubectl, and the cluster up
# (make kind-check).
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
# From the ConfigMap's replay.yaml.
SPEED=144
RATED_AC_W=5000
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-replay l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

# sim_config FILE restarts the mock inverter on FILE of its ConfigMap.
sim_config() {
  "${KCTL[@]}" -n wattplane patch deployment wattplane-sim --type=json -p \
    "[{\"op\": \"replace\", \"path\": \"/spec/template/spec/containers/0/args\", \"value\": [\"-config=/etc/wattplane/config/$1\"]}]" >/dev/null
  "${KCTL[@]}" -n wattplane rollout status deployment/wattplane-sim --timeout 3m >/dev/null
}
# state prints the simulator's /state, one field on a line.
state() {
  "${KCTL[@]}" get --raw /api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy/state
}
# field NAME prints one field of a /state read on standard input.
field() {
  sed -n "s/^ *\"$1\": \"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}\$/\1/p"
}
restore() {
  RESTORED=1
  sim_config sim.yaml || true
  "${KCTL[@]}" -n wattplane exec deployment/wattplane-sim -- \
    /usr/local/bin/wattplane-ctl scenario midday_surplus >/dev/null || true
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
  exit "${status}"
}
trap on_exit EXIT
fail() {
  echo "check-replay: FAILED: $1" >&2
  state >&2 || true
  "${PSQL[@]}" -c "SELECT id, recorded_at, read_at, site_time, error, pv_mw, battery_mw, load_mw, min_soc_pct, rated_ac_mw
    FROM supply_readings ORDER BY id DESC LIMIT 10" >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-sim --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  restore
  exit 1
}

ARMED=1
echo "== Replay of the sample day at speed ${SPEED}"
sim_config replay.yaml
# The controller was connected to the pod that served the scenarios. Its
# readings are counted from its first good one of the replayed site, which
# has another inverter rating than the scenarios' site.
since=""
for _ in $(seq 1 30); do
  since=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM supply_readings
    WHERE id = (SELECT max(id) FROM supply_readings) AND error IS NULL AND rated_ac_mw = ${RATED_AC_W} * 1000")
  [[ -n "${since}" ]] && break
  sleep 2
done
[[ -n "${since}" ]] || fail "the site controller has no good reading of the replayed site after a minute"

first=$(state) || fail "the simulator does not answer GET /state"
echo "${first}"
[[ "$(field source <<<"${first}")" == "made up" && "$(field speed <<<"${first}")" == "${SPEED}" ]] \
  || fail "/state does not show the sample trace at speed ${SPEED}"

# 1. The site time moves at the replay's speed. Both moments are taken from
# the simulator's own clock and Postgres's, a few milliseconds apart.
echo "== Check: the site time moves ${SPEED} seconds for each second"
t1=$(field site_time <<<"$(state)"); r1=$("${PSQL[@]}" -Atc "SELECT extract(epoch FROM clock_timestamp())")
sleep 30
t2=$(field site_time <<<"$(state)"); r2=$("${PSQL[@]}" -Atc "SELECT extract(epoch FROM clock_timestamp())")
read -r moved pace < <("${PSQL[@]}" -AtF' ' -c "SELECT extract(epoch FROM '${t2}'::timestamptz - '${t1}'::timestamptz)::int,
  round(extract(epoch FROM '${t2}'::timestamptz - '${t1}'::timestamptz) / (${r2} - ${r1}), 1)")
echo "site time ${t1} to ${t2}: ${moved} site seconds, ${pace} for each real second"
"${PSQL[@]}" -Atc "SELECT ${pace} BETWEEN ${SPEED} * 0.9 AND ${SPEED} * 1.1" | grep -qx t \
  || fail "the site time moved ${pace} seconds for each second, want about ${SPEED}"
echo "check-replay: OK: the site time moves ${pace} seconds for each second: 24 hours in $("${PSQL[@]}" -Atc "SELECT round(86400 / ${pace} / 60, 1)") minutes"

# 2. The charge moves. The run starts at 14:00 with a full battery, and the
# sun covers the fleet for a few site hours more, so this takes a minute or
# two.
echo "== Check: the battery's charge moves"
charge=100
for _ in $(seq 1 90); do
  now=$(state)
  charge=$(field charge_pct <<<"${now}")
  [[ "${charge}" != "100" ]] && break
  sleep 2
done
echo "${now}"
[[ "${charge}" != "100" ]] || fail "the charge is still 100% at site time $(field site_time <<<"${now}")"
echo "check-replay: OK: the charge is ${charge}% at site time $(field site_time <<<"${now}")"

# 3. The controller read the simulator all along, and stored what it says.
echo "== Check: the site controller reads the simulator without errors"
"${PSQL[@]}" -c "SELECT r.id, r.recorded_at, r.error, r.pv_mw, r.battery_mw, r.load_mw, i.soc_pct, i.battery_state, r.rated_ac_mw
  FROM supply_readings r LEFT JOIN inverter_readings i ON i.supply_reading_id = r.id
  WHERE r.recorded_at >= '${since}' ORDER BY r.id DESC LIMIT 5"
read -r good bad wrong < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*) FILTER (WHERE error IS NULL),
  count(*) FILTER (WHERE error IS NOT NULL),
  count(*) FILTER (WHERE error IS NULL AND rated_ac_mw <> ${RATED_AC_W} * 1000)
  FROM supply_readings WHERE recorded_at >= '${since}'")
[[ "${good}" -ge 10 && "${bad}" == 0 && "${wrong}" == 0 ]] \
  || fail "${good} good readings, ${bad} failed, ${wrong} not of the replayed site's ${RATED_AC_W} W inverter"
# The newest reading's charge is the simulator's, to within what moves in
# one tick of the controller.
"${PSQL[@]}" -Atc "SELECT abs(min_soc_pct - $(field charge_pct <<<"$(state)")) < 2 FROM supply_readings
  WHERE error IS NULL ORDER BY id DESC LIMIT 1" | grep -qx t \
  || fail "the charge the controller stored is not the simulator's"
echo "check-replay: OK: ${good} readings of the replayed site, none failed"

# 4. site_time in Postgres is the site's clock. The controller's config names
# the site's time zone, and the readings are shown on that clock.
echo "== Check: site_time in Postgres advances ${SPEED} seconds for each real second"
ZONE=$("${KCTL[@]}" -n wattplane get configmap wattplane-controller -o jsonpath='{.data.controller\.yaml}' \
  | sed -n 's/^ *time_zone: *//p')
[[ "${ZONE}" == "Australia/Brisbane" ]] || fail "site.time_zone in the controller's config is '${ZONE}', want Australia/Brisbane"
# The whole log is read before it is searched: a grep that stops at the
# first match would end kubectl's write and fail the pipe.
started=$("${KCTL[@]}" -n wattplane logs deployment/wattplane-controller | grep -c "site time zone=${ZONE}" || true)
[[ "${started}" -ge 1 ]] || fail "the site controller did not start with the site time zone ${ZONE}"
"${PSQL[@]}" -c "SELECT r.id, r.read_at, r.site_time AT TIME ZONE '${ZONE}' AS site_time_at_the_site,
    i.site_time AT TIME ZONE '${ZONE}' AS inverter_site_time, r.min_soc_pct
  FROM supply_readings r LEFT JOIN inverter_readings i ON i.supply_reading_id = r.id
  WHERE r.recorded_at >= '${since}' AND r.error IS NULL ORDER BY r.id DESC LIMIT 5"
read -r timed untimed differ site_pace < <("${PSQL[@]}" -AtF' ' -c "SELECT count(r.site_time),
    count(*) FILTER (WHERE r.site_time IS NULL),
    count(*) FILTER (WHERE i.site_time IS DISTINCT FROM r.site_time),
    coalesce(round(extract(epoch FROM max(r.site_time) - min(r.site_time))
      / nullif(extract(epoch FROM max(r.read_at) - min(r.read_at)), 0), 1), 0)
  FROM supply_readings r LEFT JOIN inverter_readings i ON i.supply_reading_id = r.id
  WHERE r.recorded_at >= '${since}' AND r.error IS NULL")
[[ "${timed}" -ge 10 && "${untimed}" == 0 ]] \
  || fail "${timed} readings of the replayed site have a site_time and ${untimed} have none"
[[ "${differ}" == 0 ]] || fail "${differ} inverter readings do not have their supply reading's site_time"
"${PSQL[@]}" -Atc "SELECT ${site_pace} BETWEEN ${SPEED} * 0.95 AND ${SPEED} * 1.05" | grep -qx t \
  || fail "site_time advanced ${site_pace} seconds for each second of read_at, want about ${SPEED}"
# The newest site_time is the simulator's site time, to within what the site
# moves in a few ticks of the controller.
"${PSQL[@]}" -Atc "SELECT abs(extract(epoch FROM site_time - '$(field site_time <<<"$(state)")'::timestamptz)) < ${SPEED} * 10
  FROM supply_readings WHERE error IS NULL ORDER BY id DESC LIMIT 1" | grep -qx t \
  || fail "the newest site_time is not the simulator's site time"
echo "check-replay: OK: site_time advanced ${site_pace} seconds for each real second over ${timed} readings"

restore

# 5. The scenarios' inverter reports no time. The controller may still be
# connected to the pod that served the replay, so its readings are counted
# from its first good one of the scenarios' site.
echo "== Check: with the scenarios, site_time is NULL"
mark=""
for _ in $(seq 1 30); do
  mark=$("${PSQL[@]}" -Atc "SELECT id FROM supply_readings
    WHERE id = (SELECT max(id) FROM supply_readings) AND error IS NULL AND rated_ac_mw <> ${RATED_AC_W} * 1000")
  [[ -n "${mark}" ]] && break
  sleep 2
done
[[ -n "${mark}" ]] || fail "the site controller has no good reading of the scenarios' site a minute after the switch back"
sleep 10
read -r plain stamped < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*) FILTER (WHERE r.site_time IS NULL AND i.site_time IS NULL),
    count(*) FILTER (WHERE r.site_time IS NOT NULL OR i.site_time IS NOT NULL)
  FROM supply_readings r LEFT JOIN inverter_readings i ON i.supply_reading_id = r.id
  WHERE r.id >= ${mark} AND r.error IS NULL")
[[ "${plain}" -ge 3 && "${stamped}" == 0 ]] \
  || fail "with the scenarios, ${plain} readings have no site_time and ${stamped} have one"
echo "check-replay: OK: with the scenarios, site_time is NULL in ${plain} readings"

echo "check-replay: OK: the simulator replays the sample day; the scenarios are back"
