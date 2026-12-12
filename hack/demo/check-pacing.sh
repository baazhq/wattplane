#!/usr/bin/env bash
# Replays a night of the sample day on the cluster made by hack/kind-up.sh,
# with the battery paced to last until 07:30 (the setting
# controller.battery_until), and checks:
#
#   1. the site never goes dark;
#   2. all night the GPUs stay above 100 W, their lowest limit;
#   3. the charge at 07:30 is above the reserve;
#   4. the budget the controller worked out is stored with every reading of
#      the night, and the night's decisions carry the reason battery_paced;
#   5. wattplane-ctl exports the run with its GPU samples and node power,
#      its report shows no dark time, and the HTML report is written.
#
# The replay starts at 14:00 and 07:30 is 17.5 site hours on: a little over
# 7 minutes at speed 144. Then it removes the setting and puts the
# scenarios back. Needs kubectl, the cluster up (make kind-up) and the demo
# pods (hack/demo/check-workloads.sh), so that the GPUs draw their limits.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
UNTIL="07:30"
# From the ConfigMaps: the replay's inverter and the site's time zone.
RATED_AC_W=5000
ZONE="Australia/Brisbane"
# The GPUs' lowest limit.
FLOOR_W=100
KCTL=(kubectl --context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

settings() {
  "${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- \
    /usr/local/bin/wattplane-ctl set "$@" >/dev/null
}
sim_config() {
  "${KCTL[@]}" -n wattplane patch deployment wattplane-sim --type=json -p \
    "[{\"op\": \"replace\", \"path\": \"/spec/template/spec/containers/0/args\", \"value\": [\"-config=/etc/wattplane/config/$1\"]}]" >/dev/null
  "${KCTL[@]}" -n wattplane rollout status deployment/wattplane-sim --timeout 3m >/dev/null
}
state() {
  "${KCTL[@]}" get --raw /api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy/state
}
field() {
  sed -n "s/^ *\"$1\": \"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}\$/\1/p"
}
# night prints the readings of the night so far, one for each site hour.
night() {
  "${PSQL[@]}" -c "SELECT DISTINCT ON (date_trunc('hour', r.site_time))
      to_char(r.site_time AT TIME ZONE '${ZONE}', 'DD HH24:MI') AS at_the_site, r.pv_mw / 1000 AS pv_w, r.load_mw / 1000 AS load_w,
      round(r.min_soc_pct::numeric, 1) AS charge_pct, round(r.usable_wh::numeric) AS usable_wh,
      r.battery_share_mw / 1000 AS share_w, r.budget_mw / 1000 AS budget_w, r.budget_rule
    FROM supply_readings r WHERE r.recorded_at >= '${since}' AND r.error IS NULL AND r.site_time IS NOT NULL
    ORDER BY date_trunc('hour', r.site_time), r.id"
}
restore() {
  settings controller.battery_until= || true
  sim_config sim.yaml || true
  "${KCTL[@]}" -n wattplane exec deployment/wattplane-sim -- \
    /usr/local/bin/wattplane-ctl scenario midday_surplus >/dev/null || true
}
since=""
fail() {
  echo "check-pacing: FAILED: $1" >&2
  state >&2 || true
  [[ -n "${since}" ]] && night >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-sim --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  restore
  exit 1
}

echo "== The battery paced until ${UNTIL}: replay of the sample day from 14:00"
settings "controller.battery_until=${UNTIL}"
sim_config replay.yaml
# The readings are counted from the controller's first good one of the
# replayed site.
for _ in $(seq 1 30); do
  since=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM supply_readings
    WHERE id = (SELECT max(id) FROM supply_readings) AND error IS NULL AND rated_ac_mw = ${RATED_AC_W} * 1000")
  [[ -n "${since}" ]] && break
  sleep 2
done
[[ -n "${since}" ]] || fail "the site controller has no good reading of the replayed site after a minute"

# The night ends at the first 07:30 after the replay's start, on the site's
# clock.
end=$("${PSQL[@]}" -Atc "SELECT (date_trunc('day', site_time AT TIME ZONE '${ZONE}') + interval '1 day' + time '${UNTIL}') AT TIME ZONE '${ZONE}'
  FROM supply_readings WHERE recorded_at >= '${since}' AND site_time IS NOT NULL ORDER BY id LIMIT 1")
[[ -n "${end}" ]] || fail "the readings of the replayed site have no site_time"
# And starts at 19:00 the evening before, when the sample day's sun is gone.
WINDOW="r.recorded_at >= '${since}' AND r.error IS NULL
  AND r.site_time > '${end}'::timestamptz - interval '12 hours 30 minutes' AND r.site_time <= '${end}'"

# 1. Never dark, watched on the simulator while the night plays.
echo "== Check: the site never goes dark, until ${end}"
reached=""
for _ in $(seq 1 150); do
  now=$(state) || fail "the simulator does not answer GET /state"
  [[ "$(field dark <<<"${now}")" == "false" ]] || fail "the site went dark at site time $(field site_time <<<"${now}")"
  reached=$("${PSQL[@]}" -Atc "SELECT '$(field site_time <<<"${now}")'::timestamptz > '${end}'::timestamptz + interval '10 minutes'")
  [[ "${reached}" == t ]] && break
  sleep 4
done
[[ "${reached}" == t ]] || fail "the replay did not reach ${end} in 10 minutes"
night
# Dark also shows in what the controller stored: the simulator reports an
# empty battery (state 2) only when dark.
read -r readings empty failed < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*) FILTER (WHERE r.error IS NULL),
    count(*) FILTER (WHERE i.battery_state = 2), count(*) FILTER (WHERE r.error IS NOT NULL)
  FROM supply_readings r LEFT JOIN inverter_readings i ON i.supply_reading_id = r.id
  WHERE r.recorded_at >= '${since}' AND (r.site_time IS NULL OR r.site_time <= '${end}')")
[[ "${readings}" -ge 100 && "${empty}" == 0 && "${failed}" -le 3 ]] \
  || fail "${readings} good readings, ${empty} of a dark site, ${failed} failed"
echo "check-pacing: OK: the site never went dark in ${readings} readings"

# 2. All night every decision keeps the GPUs above their lowest limit, and
# is made under the paced budget.
echo "== Check: the GPUs stay above ${FLOOR_W} W all night"
"${PSQL[@]}" -c "SELECT d.reason, count(*) AS decisions, min(d.new_limit_mw) / 1000 AS lowest_w, max(d.new_limit_mw) / 1000 AS highest_w
  FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id WHERE ${WINDOW} GROUP BY 1 ORDER BY 1"
read -r decisions lowest other < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*), coalesce(min(d.new_limit_mw) / 1000, 0),
    count(*) FILTER (WHERE d.reason <> 'battery_paced')
  FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id WHERE ${WINDOW}")
[[ "${decisions}" -ge 8 && "${lowest}" -gt "${FLOOR_W}" ]] \
  || fail "${decisions} decisions in the night, the lowest limit ${lowest} W, want above ${FLOOR_W} W"
[[ "${other}" == 0 ]] || fail "${other} decisions of the night do not carry the reason battery_paced"
# The limits in force when the night began were decided before it.
read -r before < <("${PSQL[@]}" -Atc "SELECT coalesce(min(new_limit_mw) / 1000, 0) FROM (
    SELECT DISTINCT ON (d.gpu_uuid) d.new_limit_mw FROM decisions d
    WHERE d.supply_reading_id < (SELECT min(r.id) FROM supply_readings r WHERE ${WINDOW})
    ORDER BY d.gpu_uuid, d.id DESC) last")
[[ "${before}" -gt "${FLOOR_W}" ]] || fail "a GPU went into the night at ${before} W"
# And the load the inverter saw all night was more than the fleet's floor.
read -r floor_mw low_load < <("${PSQL[@]}" -AtF' ' -c "SELECT
    (SELECT sum(base_power_mw) FROM nodes) + (SELECT sum(min_limit_mw) FROM gpus WHERE removed_at IS NULL),
    (SELECT min(r.load_mw) FROM supply_readings r WHERE ${WINDOW})")
[[ "${low_load}" -gt "${floor_mw}" ]] || fail "the load fell to ${low_load} mW in the night; the fleet's floor is ${floor_mw} mW"
echo "check-pacing: OK: ${decisions} decisions in the night, none below $((lowest)) W; the load never below $((low_load / 1000)) W"

# 3. The charge at 07:30.
echo "== Check: the charge at ${UNTIL} is above the reserve"
read -r charge reserve < <("${PSQL[@]}" -AtF' ' -c "SELECT round(r.min_soc_pct::numeric, 2), round(r.max_reserve_pct::numeric, 2)
  FROM supply_readings r WHERE ${WINDOW} ORDER BY r.id DESC LIMIT 1")
"${PSQL[@]}" -Atc "SELECT ${charge} > ${reserve}" | grep -qx t \
  || fail "the charge at ${UNTIL} is ${charge}%, the reserve ${reserve}%"
echo "check-pacing: OK: the charge at ${UNTIL} is ${charge}%, above the reserve of ${reserve}%"

# 4. The budget is stored with every reading of the night.
echo "== Check: every reading of the night has its budget"
read -r paced unpaced wrong < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*) FILTER (WHERE r.budget_rule = 'battery_paced'),
    count(*) FILTER (WHERE r.budget_rule IS DISTINCT FROM 'battery_paced'),
    count(*) FILTER (WHERE r.budget_mw IS DISTINCT FROM least(r.rated_ac_mw, r.pv_mw + r.battery_share_mw)
      OR r.battery_share_mw % 10000 <> 0 OR r.usable_wh IS NULL)
  FROM supply_readings r WHERE ${WINDOW}")
[[ "${paced}" -ge 100 && "${unpaced}" == 0 && "${wrong}" == 0 ]] \
  || fail "${paced} readings of the night are battery_paced, ${unpaced} are not, ${wrong} have a budget that is not PV plus the share"
echo "check-pacing: OK: ${paced} readings of the night, each with usable_wh, battery_share_mw, budget_mw and the rule battery_paced"

# 5. The run's history, exported and reported on. The files are written in
# the inventory manager's pod, where wattplane-ctl is.
echo "== Check: the run is exported and reported on"
CTL=("${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- /usr/local/bin/wattplane-ctl)
from=$("${PSQL[@]}" -Atc "SELECT to_char('${since}'::timestamptz AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"')")
exported=$("${CTL[@]}" export -from "${from}" -label paced-night \
  -sim-url http://wattplane-sim.wattplane:8020 -out /tmp/wattplane-export/paced-night) || fail "wattplane-ctl export failed"
echo "${exported}"
read -r samples power < <(sed -n 's/.* \([0-9]*\) GPU samples, \([0-9]*\) node power readings.*/\1 \2/p' <<<"${exported}")
[[ "${samples:-0}" -ge 800 && "${power:-0}" -ge 20 ]] \
  || fail "the export has ${samples:-no} GPU samples and ${power:-no} node power readings; every report should append both"
numbers=$("${CTL[@]}" report /tmp/wattplane-export/paced-night) || fail "wattplane-ctl report failed"
echo "${numbers}"
grep -Eq '^dark time, site hours +0\.00$' <<<"${numbers}" || fail "the report shows dark time"
grep -Eq '^site hours covered +1[7-9]\.' <<<"${numbers}" || fail "the report does not cover the 17.5 site hours of the run"
"${CTL[@]}" report -html /tmp/wattplane-export/report.html /tmp/wattplane-export/paced-night \
  || fail "wattplane-ctl report -html failed"
echo "check-pacing: OK: ${samples} GPU samples and ${power} node power readings exported; the report shows no dark time"

restore
echo "check-pacing: OK: paced until ${UNTIL}, the battery carried the GPUs through the night; the setting is removed and the scenarios are back"
