#!/usr/bin/env bash
# Replays the sample day on the cluster made by hack/kind-up.sh with every
# GPU held at 350 W (the setting controller.hold_limit), the comparison run
# for a site that does not follow its supply, and checks:
#
#   1. every GPU stays at 350 W, and every reading carries the rule "held";
#   2. the battery reaches its reserve in the night and the simulator's
#      /state shows the site dark;
#   3. the exported run's report shows dark time above zero.
#
# The replay starts at 14:00 and the battery is at its reserve around 01:35:
# a little under 5 minutes at speed 144. Then it removes the setting and puts
# the scenarios back. Needs kubectl, the cluster up with its node agents (make kind-check) and the
# demo pods (hack/demo/check-workloads.sh), so that the GPUs draw their
# limits.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
HOLD_W=350
# From the ConfigMaps: the replay's inverter and the site's time zone.
RATED_AC_W=5000
ZONE="Australia/Brisbane"
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-hold l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)
CTL=("${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- /usr/local/bin/wattplane-ctl)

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
# hours prints the readings so far, one for each site hour.
hours() {
  "${PSQL[@]}" -c "SELECT DISTINCT ON (date_trunc('hour', r.site_time))
      to_char(r.site_time AT TIME ZONE '${ZONE}', 'DD HH24:MI') AS at_the_site, r.pv_mw / 1000 AS pv_w, r.load_mw / 1000 AS load_w,
      round(r.min_soc_pct::numeric, 1) AS charge_pct, i.battery_state, r.budget_rule, r.budget_mw
    FROM supply_readings r LEFT JOIN inverter_readings i ON i.supply_reading_id = r.id
    WHERE r.recorded_at >= '${since}' AND r.error IS NULL AND r.site_time IS NOT NULL
    ORDER BY date_trunc('hour', r.site_time), r.id"
}
restore() {
  RESTORED=1
  "${CTL[@]}" set controller.hold_limit= >/dev/null || true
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
  echo "check-hold: FAILED: $1" >&2
  state >&2 || true
  [[ -n "${since}" ]] && hours >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-sim --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  restore
  exit 1
}

ARMED=1
echo "== Every GPU held at ${HOLD_W} W: replay of the sample day from 14:00"
"${CTL[@]}" set "controller.hold_limit=${HOLD_W}" >/dev/null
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

# 2, first half. The site goes dark, watched on the simulator.
echo "== Check: the battery reaches its reserve and the site goes dark"
dark=""
for _ in $(seq 1 150); do
  now=$(state) || fail "the simulator does not answer GET /state"
  if [[ "$(field dark <<<"${now}")" == "true" ]]; then
    dark=$(field site_time <<<"${now}")
    break
  fi
  sleep 4
done
[[ -n "${dark}" ]] || fail "the site did not go dark in 10 minutes"
echo "${now}"
# A few more readings of the dark site.
sleep 20
hours
read -r lowest reserve empty < <("${PSQL[@]}" -AtF' ' -c "SELECT round(min(r.min_soc_pct)::numeric, 2), round(max(r.max_reserve_pct)::numeric, 2),
    count(*) FILTER (WHERE i.battery_state = 2 AND r.load_mw = 0)
  FROM supply_readings r JOIN inverter_readings i ON i.supply_reading_id = r.id
  WHERE r.recorded_at >= '${since}' AND r.error IS NULL")
"${PSQL[@]}" -Atc "SELECT ${lowest} <= ${reserve} + 0.5" | grep -qx t \
  || fail "the lowest charge is ${lowest}%, the reserve ${reserve}%"
[[ "${empty}" -ge 3 ]] || fail "${empty} readings of a dark site in Postgres, want some"
echo "check-hold: OK: the site went dark at site time ${dark}; the charge fell to ${lowest}%, the reserve is ${reserve}%"

# 1. Every GPU stayed at the held limit: in every sample, in every decision,
# and every reading but the first ticks' says "held".
echo "== Check: every GPU stays at ${HOLD_W} W"
read -r samples low high < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*), min(enforced_limit_mw) / 1000, max(enforced_limit_mw) / 1000
  FROM gpu_samples WHERE recorded_at >= '${since}'::timestamptz + interval '10 seconds'")
[[ "${samples}" -ge 800 && "${low}" == "${HOLD_W}" && "${high}" == "${HOLD_W}" ]] \
  || fail "${samples} GPU samples with limits from ${low} W to ${high} W, want every one at ${HOLD_W} W"
read -r held unheld budgets other < <("${PSQL[@]}" -AtF' ' -c "SELECT count(*) FILTER (WHERE r.budget_rule = 'held'),
    count(*) FILTER (WHERE r.budget_rule IS DISTINCT FROM 'held'), count(r.budget_mw),
    (SELECT count(*) FROM decisions d JOIN supply_readings s ON s.id = d.supply_reading_id
      WHERE s.recorded_at >= '${since}'::timestamptz + interval '10 seconds'
        AND (d.reason <> 'held' OR d.new_limit_mw <> ${HOLD_W} * 1000))
  FROM supply_readings r WHERE r.recorded_at >= '${since}' AND r.error IS NULL")
[[ "${held}" -ge 100 && "${unheld}" -le 3 && "${budgets}" -le 3 && "${other}" == 0 ]] \
  || fail "${held} readings say held, ${unheld} do not, ${budgets} have a budget, ${other} decisions are not held at ${HOLD_W} W"
echo "check-hold: OK: ${samples} GPU samples, every one at ${HOLD_W} W; ${held} readings with the rule held"

# 3. The exported run's report shows the dark time.
echo "== Check: the report shows dark time above zero"
from=$("${PSQL[@]}" -Atc "SELECT to_char('${since}'::timestamptz AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"')")
"${CTL[@]}" export -from "${from}" -label fixed-full \
  -sim-url http://wattplane-sim.wattplane:8020 -out /tmp/wattplane-export/fixed-full || fail "wattplane-ctl export failed"
numbers=$("${CTL[@]}" report /tmp/wattplane-export/fixed-full) || fail "wattplane-ctl report failed"
echo "${numbers}"
dark_hours=$(sed -n 's/^dark time, site hours  *\([0-9.]*\)$/\1/p' <<<"${numbers}")
[[ -n "${dark_hours}" && "${dark_hours}" != "0.00" ]] || fail "the report shows no dark time"
echo "check-hold: OK: the report shows ${dark_hours} site hours of dark time"

restore
echo "check-hold: OK: held at ${HOLD_W} W the site went dark in the night; the setting is removed and the scenarios are back"
