#!/usr/bin/env bash
# Replays a night of the real day on the cluster made by hack/kind-up.sh,
# with the battery paced to last until the day's time, 07:30 (the setting
# controller.battery_until), and checks:
#
#   1. the site never goes dark;
#   2. through the night, until three hours before that time, the firm GPUs,
#      and the GPUs on average, stay above 100 W, their lowest limit. The
#      flexible GPUs give way first, so they do sit at 100 W for the hours
#      when the paced budget cannot bring the firm ones to full power;
#   3. the charge at that time is above the reserve;
#   4. the budget the controller worked out is stored with every reading of
#      the night, and the night's decisions carry the reason battery_paced;
#   5. wattplane-ctl exports the run with its GPU samples and node power,
#      its report shows no dark time, and the HTML report is written. The
#      only readings over their budget are those of the last three hours
#      whose budget is below the fleet's lowest draw;
#   6. firm before flexible: in the evening there are readings with the firm
#      GPUs at 350 W and the flexible ones below; at no reading is a firm
#      GPU below 350 W while a flexible one is above 100 W; and through the
#      night, until three hours before that time, the firm GPUs are above
#      the flexible ones;
#   7. from the day's first sun to that time no firm GPU's limit falls: the
#      battery's share does not run out while the sun is still weak.
#
# The last three hours are left out of 2 and 6, and let into 5, because the
# simulated site loses energy (deploy/kind/wattplane.yaml: the inverter's
# efficiency and own use, the battery's round trip) and the plan does not
# count that. The usable energy runs out a little before the time, the
# budget falls under the fleet's lowest draw of 1,300 W, and every GPU sits
# at 100 W until the sun is up. The reserve margin (reserve_margin_pct of
# the controller's config) is what the battery then draws on, so the site
# stays up.
#
# The day is testdata/traces/aemo-solar-2019-09-07.csv, a recorded one
# (docs/datasets.md). Its time, 07:30, is in hack/demo/day.sh: the
# quarter hour after its sun first carries the fleet's full draw of 3,300 W.
# The replay starts at 14:00 and 07:30 is 17.5 site hours on: a little over
# 7 minutes at speed 144. Then it removes the setting and puts the scenarios
# back. Needs kubectl, the cluster up with its node agents (make kind-check) and the demo
# pods (hack/demo/check-workloads.sh), so that the GPUs draw their limits.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
# The recorded day and its controller.battery_until, from the one place
# that names them.
# shellcheck source=hack/demo/day.sh
source hack/demo/day.sh
DAY="${DEMO_DAY}"
UNTIL="${DEMO_BATTERY_UNTIL}"
# The night is the hours before UNTIL, from 19:00, when the sun is gone.
NIGHT="12 hours"
# The end of the night, where the plan's usable energy may have run out.
TAIL="3 hours"
# From the ConfigMaps: the replay's inverter and the site's time zone.
RATED_AC_W=5000
ZONE="Australia/Brisbane"
# The GPUs' lowest and highest limit.
FLOOR_W=100
FULL_W=350
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-pacing l40s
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
  RESTORED=1
  settings controller.battery_until= || true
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

ARMED=1
echo "== The battery paced until ${UNTIL}: replay of the real day from 14:00"
settings "controller.battery_until=${UNTIL}"
sim_config "${DAY}"
# The readings are counted from the controller's first good one of the
# replayed site.
for _ in $(seq 1 30); do
  since=$("${PSQL[@]}" -Atc "SELECT recorded_at FROM supply_readings
    WHERE id = (SELECT max(id) FROM supply_readings) AND error IS NULL AND rated_ac_mw = ${RATED_AC_W} * 1000")
  [[ -n "${since}" ]] && break
  sleep 2
done
[[ -n "${since}" ]] || fail "the site controller has no good reading of the replayed site after a minute"

# The night ends at the first ${UNTIL} after the replay's start, on the site's
# clock.
end=$("${PSQL[@]}" -Atc "SELECT (date_trunc('day', site_time AT TIME ZONE '${ZONE}') + interval '1 day' + time '${UNTIL}') AT TIME ZONE '${ZONE}'
  FROM supply_readings WHERE recorded_at >= '${since}' AND site_time IS NOT NULL ORDER BY id LIMIT 1")
[[ -n "${end}" ]] || fail "the readings of the replayed site have no site_time"
# And starts at 19:00 the evening before.
WINDOW="r.recorded_at >= '${since}' AND r.error IS NULL
  AND r.site_time > '${end}'::timestamptz - interval '${NIGHT}' AND r.site_time <= '${end}'"
# The night without its last three hours.
BODY="${WINDOW} AND r.site_time <= '${end}'::timestamptz - interval '${TAIL}'"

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

# 2. Until the night's last three hours the limits in force keep the firm
# GPUs, and the GPUs on average, above their lowest limit, and all night
# every decision is made under the paced budget. A GPU's limit in force at a reading is its latest decision
# up to that reading.
IN_FORCE="SELECT r.id, r.site_time, g.uuid, g.workload_class AS class, l.new_limit_mw AS limit_mw, l.stale
  FROM supply_readings r CROSS JOIN gpus g
  CROSS JOIN LATERAL (SELECT d.new_limit_mw, d.stale FROM decisions d
    WHERE d.gpu_uuid = g.uuid AND d.supply_reading_id <= r.id ORDER BY d.id DESC LIMIT 1) l
  WHERE g.removed_at IS NULL AND r.error IS NULL AND r.recorded_at >= '${since}'"
# One row for each reading: the lowest and highest limit of each class.
BY_READING="SELECT id, site_time, avg(limit_mw) AS mean_mw, bool_or(stale) AS stale,
    min(limit_mw) FILTER (WHERE class = 1) AS firm_low, max(limit_mw) FILTER (WHERE class = 1) AS firm_high,
    min(limit_mw) FILTER (WHERE class <> 1) AS flex_low, max(limit_mw) FILTER (WHERE class <> 1) AS flex_high
  FROM (${IN_FORCE}) f GROUP BY id, site_time"
echo "== Check: the firm GPUs, and the GPUs on average, stay above ${FLOOR_W} W until ${TAIL} before ${UNTIL}"
"${PSQL[@]}" -c "SELECT d.reason, CASE d.workload_class WHEN 1 THEN 'firm' WHEN 2 THEN 'flexible' END AS class,
    count(*) AS decisions, min(d.new_limit_mw) / 1000 AS lowest_w, max(d.new_limit_mw) / 1000 AS highest_w
  FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id WHERE ${WINDOW} GROUP BY 1, 2 ORDER BY 1, 2"
read -r decisions other < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*), count(*) FILTER (WHERE d.reason <> 'battery_paced')
  FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id WHERE ${WINDOW}")
[[ "${decisions}" -ge 4 ]] || fail "${decisions} decisions in the night"
[[ "${other}" == 0 ]] || fail "${other} decisions of the night do not carry the reason battery_paced"
read -r nights lowest_firm lowest_mean lowest < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*), coalesce(min(b.firm_low) / 1000, 0),
    coalesce(floor(min(b.mean_mw) / 1000), 0), coalesce(min(b.flex_low) / 1000, 0)
  FROM (${BY_READING}) b JOIN supply_readings r ON r.id = b.id WHERE ${BODY}")
[[ "${nights}" -ge 75 && "${lowest_firm}" -gt "${FLOOR_W}" && "${lowest_mean}" -gt "${FLOOR_W}" && "${lowest}" -ge "${FLOOR_W}" ]] \
  || fail "in ${nights} readings of the night, to ${TAIL} before ${UNTIL}, the firm GPUs fell to ${lowest_firm} W, the mean to ${lowest_mean} W, the flexible GPUs to ${lowest} W; want the first two above ${FLOOR_W} W"
# And the load the inverter saw in those hours was more than the fleet's
# floor. In the last three it is never below the floor.
read -r floor_mw low_load low_tail < <("${PSQL[@]}" -AtF' ' -c "SELECT
    (SELECT sum(base_power_mw) FROM nodes) + (SELECT sum(min_limit_mw) FROM gpus WHERE removed_at IS NULL),
    (SELECT min(r.load_mw) FROM supply_readings r WHERE ${BODY}),
    (SELECT min(r.load_mw) FROM supply_readings r WHERE ${WINDOW})")
[[ "${low_load}" -gt "${floor_mw}" ]] || fail "the load fell to ${low_load} mW in the night, before its last ${TAIL}; the fleet's floor is ${floor_mw} mW"
[[ "${low_tail}" -ge "${floor_mw}" ]] || fail "the load fell to ${low_tail} mW in the night; the fleet's floor is ${floor_mw} mW"
echo "check-pacing: OK: to ${TAIL} before ${UNTIL} the firm GPUs at ${lowest_firm} W or more, the mean at ${lowest_mean} W or more, the load never below $((low_load / 1000)) W; all night the load never below $((low_tail / 1000)) W"

# 3. The charge at the end of the night.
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
# The plan does not count what the inverter and the battery lose, so at the
# end of the night its budget can fall under the fleet's lowest draw, which
# no limit can follow. Those readings are over their budget, and no others.
over=$(sed -n 's/^readings over budget  *\([0-9][0-9]*\) .*/\1/p' <<<"${numbers}")
read -r under early < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*),
    count(*) FILTER (WHERE r.site_time <= '${end}'::timestamptz - interval '${TAIL}')
  FROM supply_readings r WHERE r.recorded_at >= '${since}' AND r.error IS NULL AND r.budget_mw < ${floor_mw}")
[[ -n "${over}" && "${over}" -le "${under}" ]] \
  || fail "the report shows ${over:-no count of} readings over budget; ${under} readings have a budget below the fleet's lowest draw of ${floor_mw} mW"
[[ "${early}" == 0 ]] || fail "${early} readings before the last ${TAIL} of the night have a budget below the fleet's lowest draw of ${floor_mw} mW"
grep -Eq '^  firm +[0-9]' <<<"${numbers}" && grep -Eq '^  flexible +[0-9]' <<<"${numbers}" \
  || fail "the report does not give the GPU energy of each class"
grep -Eq '^site hours covered +1[7-9]\.' <<<"${numbers}" || fail "the report does not cover the 17 site hours of the run"
"${CTL[@]}" report -html /tmp/wattplane-export/report.html /tmp/wattplane-export/paced-night \
  || fail "wattplane-ctl report -html failed"
echo "check-pacing: OK: ${samples} GPU samples and ${power} node power readings exported; the report shows no dark time, and ${over} readings over budget, none but the ${under} of the night's last ${TAIL} whose budget is below the fleet's lowest draw"

# 6. Firm before flexible, on the limits in force at each reading. Readings
# where a GPU still holds the safe limit of a supply that could not be read
# are left out: the safe limit is one value for every GPU. That is the
# moment the simulator restarts.
echo "== Check: firm GPUs are lowered last and raised first"
"${PSQL[@]}" -c "SELECT DISTINCT ON (date_trunc('hour', b.site_time))
    to_char(b.site_time AT TIME ZONE '${ZONE}', 'DD HH24:MI') AS at_the_site,
    b.firm_low / 1000 AS firm_low_w, b.firm_high / 1000 AS firm_high_w,
    b.flex_low / 1000 AS flexible_low_w, b.flex_high / 1000 AS flexible_high_w
  FROM (${BY_READING}) b WHERE b.site_time <= '${end}' ORDER BY date_trunc('hour', b.site_time), b.id"
read -r evening passed below < <("${PSQL[@]}" -AtF' ' -c "SELECT
    count(*) FILTER (WHERE b.firm_low = ${FULL_W} * 1000 AND b.flex_high < ${FULL_W} * 1000
      AND b.site_time <= '${end}'::timestamptz - interval '${NIGHT}'),
    count(*) FILTER (WHERE b.firm_low < ${FULL_W} * 1000 AND b.flex_high > ${FLOOR_W} * 1000),
    count(*) FILTER (WHERE b.firm_low <= b.flex_high AND b.flex_high < ${FULL_W} * 1000
      AND b.site_time > '${end}'::timestamptz - interval '${NIGHT}' AND b.site_time <= '${end}'::timestamptz - interval '${TAIL}')
  FROM (${BY_READING}) b WHERE NOT b.stale")
[[ "${evening:-0}" -ge 1 ]] || fail "no reading before the night has the firm GPUs at ${FULL_W} W and the flexible ones below"
[[ "${passed}" == 0 ]] || fail "at ${passed} readings a firm GPU was below ${FULL_W} W while a flexible one was above ${FLOOR_W} W"
[[ "${below}" == 0 ]] || fail "at ${below} readings of the night, before its last ${TAIL}, a firm GPU was not above a flexible one, with the flexible ones below ${FULL_W} W"
echo "check-pacing: OK: ${evening} readings before the night with firm at ${FULL_W} W and flexible below; never a firm GPU short while a flexible one had more than ${FLOOR_W} W; firm above flexible to ${TAIL} before ${UNTIL}"

# 7. No firm limit falls in the morning. The first sun is the first reading
# with PV in the six hours before UNTIL. A battery_until that is too early
# shows here: the battery's share would end while the sun cannot yet carry
# the firm GPUs, and their limits would drop before they rise.
echo "== Check: from the first sun to ${UNTIL} no firm GPU's limit falls"
first_sun=$("${PSQL[@]}" -Atc "SELECT min(r.site_time) FROM supply_readings r
  WHERE r.recorded_at >= '${since}' AND r.error IS NULL AND r.pv_mw > 0
    AND r.site_time > '${end}'::timestamptz - interval '6 hours' AND r.site_time <= '${end}'")
[[ -n "${first_sun}" ]] || fail "no reading with sun in the six hours before ${UNTIL}"
"${PSQL[@]}" -c "SELECT to_char(r.site_time AT TIME ZONE '${ZONE}', 'DD HH24:MI') AS at_the_site, r.pv_mw / 1000 AS pv_w,
    r.battery_share_mw / 1000 AS share_w, r.budget_mw / 1000 AS budget_w,
    count(*) AS firm_changes, min(d.old_limit_mw) / 1000 AS from_w, min(d.new_limit_mw) / 1000 AS to_w
  FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id
  WHERE d.workload_class = 1 AND r.recorded_at >= '${since}'
    AND r.site_time >= '${first_sun}' AND r.site_time <= '${end}'
  GROUP BY r.id ORDER BY r.id"
read -r rises falls < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*) FILTER (WHERE d.new_limit_mw > d.old_limit_mw),
    count(*) FILTER (WHERE d.new_limit_mw < d.old_limit_mw)
  FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id
  WHERE d.workload_class = 1 AND r.recorded_at >= '${since}'
    AND r.site_time >= '${first_sun}' AND r.site_time <= '${end}'")
[[ "${falls}" == 0 ]] || fail "${falls} decisions lowered a firm GPU between the first sun and ${UNTIL}"
[[ "${rises:-0}" -ge 1 ]] || fail "no decision raised a firm GPU between the first sun and ${UNTIL}"
echo "check-pacing: OK: from the first sun, at $("${PSQL[@]}" -Atc "SELECT to_char('${first_sun}'::timestamptz AT TIME ZONE '${ZONE}', 'HH24:MI')"), to ${UNTIL} the firm GPUs' limits only rose: ${rises} raises, no fall"

restore
echo "check-pacing: OK: paced until ${UNTIL}, the battery carried the GPUs through the night; the setting is removed and the scenarios are back"
