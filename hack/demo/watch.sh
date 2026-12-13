#!/usr/bin/env bash
# Prints one line for each tick of the site controller on the kind cluster:
# the time at the site, the sun, the charge, the budget, what the firm and
# the flexible GPUs draw, and whether the site is dark. For a second
# terminal while make demo runs: make demo-watch. Stop it with Ctrl-C.
#
# A tick is a supply reading the controller stored. The GPU draw is each
# GPU's latest sample at the moment the line is printed.
set -euo pipefail

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
ZONE="Australia/Brisbane"
KCTL=(kubectl --context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

printf '%-9s  %7s  %7s  %-8s  %7s  %10s  %s\n' site_time pv_w charge budget_w firm_w flexible_w dark
last=$("${PSQL[@]}" -Atc "SELECT coalesce(max(id), 0) FROM supply_readings")
while true; do
  # Every reading since the last one printed, oldest first, then the id of
  # the newest.
  rows=$("${PSQL[@]}" -AtF'|' -c "SELECT r.id,
      coalesce(to_char(r.site_time AT TIME ZONE '${ZONE}', 'DD HH24:MI'), '-'),
      r.pv_mw / 1000, round(r.min_soc_pct::numeric, 1) || '%',
      coalesce((r.budget_mw / 1000)::text, coalesce(r.budget_rule, '-')),
      (SELECT (coalesce(sum(power_draw_mw), 0) / 1000)::bigint FROM gpus WHERE removed_at IS NULL AND workload_class = 1),
      (SELECT (coalesce(sum(power_draw_mw), 0) / 1000)::bigint FROM gpus WHERE removed_at IS NULL AND workload_class IS DISTINCT FROM 1),
      CASE WHEN r.load_mw = 0 AND bool_or(i.battery_state = 2) THEN 'DARK' ELSE '' END
    FROM supply_readings r LEFT JOIN inverter_readings i ON i.supply_reading_id = r.id
    WHERE r.id > ${last} AND r.error IS NULL GROUP BY r.id ORDER BY r.id" 2>/dev/null || true)
  while IFS='|' read -r id site pv charge budget firm flexible dark; do
    [[ -n "${id}" ]] || continue
    printf '%-9s  %7s  %7s  %-8s  %7s  %10s  %s\n' "${site}" "${pv}" "${charge}" "${budget}" "${firm}" "${flexible}" "${dark}"
    last="${id}"
  done <<<"${rows}"
  sleep 2
done
