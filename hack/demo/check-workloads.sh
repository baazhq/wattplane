#!/usr/bin/env bash
# Applies deploy/kind/demo-workloads.yaml to the cluster made by
# hack/kind-up.sh and checks that the fake GPUs are busy: every GPU reports
# 100% utilization and draws exactly its enforced limit, at the lowest limit
# with no supply and at the highest with strong sun. Then that each GPU
# carries its pod and the class on the pod's label: four firm, four flexible.
#
# Needs kubectl, and the cluster up with its node agents (make kind-check).
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
# From deploy/kind/fleets/l40s.env.
WANT_GPUS=8
# The range of limits an L40S accepts, in watts.
LOW_W=100
HIGH_W=350
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-workloads l40s
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

scenario() {
  "${KCTL[@]}" -n wattplane exec deployment/wattplane-sim -- \
    /usr/local/bin/wattplane-ctl scenario "$1" >/dev/null
}
show_gpus() {
  "${PSQL[@]}" -c \
    "SELECT n.name AS node, g.gpu_index, g.utilization_pct, g.power_draw_mw, g.enforced_limit_mw, g.min_limit_mw, g.max_limit_mw
       FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 2"
}
fail() {
  echo "check-workloads: FAILED: $1" >&2
  show_gpus >&2 || true
  "${KCTL[@]}" -n demo get pods -o wide >&2 || true
  "${KCTL[@]}" -n demo describe pods >&2 | tail -40 || true
  exit 1
}
# expect_gpus WHAT CONDITION waits until every GPU has a fresh reading that
# meets the SQL CONDITION on the gpus table, for up to two minutes.
expect_gpus() {
  local what="$1" condition="$2" got=0
  echo "== Check: ${what}"
  for _ in $(seq 1 60); do
    got=$("${PSQL[@]}" -Atc "SELECT count(*) FROM gpus WHERE removed_at IS NULL
      AND sampled_at > now() - interval '10 seconds' AND (${condition})" 2>/dev/null || echo 0)
    [[ "${got}" == "${WANT_GPUS}" ]] && break
    sleep 2
  done
  show_gpus
  [[ "${got}" == "${WANT_GPUS}" ]] || fail "${what}: true of ${got} GPUs, want ${WANT_GPUS}"
  echo "check-workloads: OK: ${what}"
}

# The mixed sample pods of make kind-up hold the GPUs: the all-busy set
# takes their place.
"${KCTL[@]}" -n demo delete pod --ignore-not-found --wait=true \
  -l wattplane.baaz.dev/demo-set=mixed >/dev/null 2>&1 || true
"${KCTL[@]}" apply -f deploy/kind/demo-workloads.yaml
"${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 3m \
  || fail "the demo pods are not all running"

BUSY="utilization_pct = 100 AND power_draw_mw = enforced_limit_mw"

scenario at_reserve
expect_gpus "no supply: every GPU at 100% and drawing ${LOW_W} W" \
  "${BUSY} AND enforced_limit_mw = ${LOW_W} * 1000"

scenario midday_surplus
expect_gpus "strong sun: every GPU at 100% and drawing ${HIGH_W} W" \
  "${BUSY} AND enforced_limit_mw = ${HIGH_W} * 1000"

# The agents read each pod's class from its label and report it with the
# GPU's samples.
expect_gpus "every GPU has its pod: four firm, four flexible" \
  "pod_namespace = 'demo' AND pod_name LIKE 'work-%' AND workload_class IN (1, 2)
   AND (SELECT count(*) FROM gpus f WHERE f.removed_at IS NULL AND f.workload_class = 1) = 4"
"${PSQL[@]}" -c "SELECT n.name AS node, g.gpu_index, g.pod_namespace, g.pod_name,
    CASE g.workload_class WHEN 1 THEN 'firm' WHEN 2 THEN 'flexible' END AS class
  FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 2"
mismatch=$("${PSQL[@]}" -Atc "SELECT count(*) FROM gpus WHERE removed_at IS NULL
  AND (workload_class = 1) <> (pod_name IN ('work-1', 'work-2', 'work-3', 'work-4'))")
[[ "${mismatch}" == 0 ]] || fail "${mismatch} GPUs have a class that is not their pod's label"
echo "check-workloads: OK: each GPU carries the class of its pod's label"

echo "check-workloads: OK: every GPU is busy and draws its limit, ${LOW_W} W on at_reserve and ${HIGH_W} W on midday_surplus"
