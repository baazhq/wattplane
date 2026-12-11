#!/usr/bin/env bash
# Brings up wattplane on a local kind cluster with fake GPUs and a mock
# inverter, then checks one use case end to end:
#
#   1. every GPU is in Postgres with a fresh reading;
#   2. GPU power follows the supply: the site controller reads the mock
#      inverter and decides limits, and the agents set them through NVML;
#   3. a setting changed while everything runs takes effect with no restart;
#   4. with the site controller stopped, every GPU falls to the safe limit,
#      and comes back when the controller does.
#
# Only the supply is simulated. Nothing writes limits or heartbeats into the
# database by hand: they come from the site controller.
#
# Needs docker, kind, kubectl and helm.
#
#   hack/kind-up.sh          create the cluster, deploy and check
#   hack/kind-up.sh down     delete the cluster
set -euo pipefail

cd "$(dirname "$0")/.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
# A release of github.com/run-ai/fake-gpu-operator.
FAKE_GPU_OPERATOR_VERSION="${FAKE_GPU_OPERATOR_VERSION:-0.2.1}"
# A release of NVIDIA's nvml-mock (github.com/NVIDIA/k8s-test-infra). It
# must be 0.5.0 or later: earlier ones cannot set a power limit.
NVML_MOCK_VERSION="${NVML_MOCK_VERSION:-0.9.0}"
# What the mock inverter can supply in every scenario but at_reserve, and
# the base power of each node (-base-power-mw in deploy/kind/wattplane.yaml).
SITE_SUPPLY_W=10000
NODE_BASE_W=200
# From deploy/kind/fake-gpu-operator-values.yaml and cluster.yaml.
GPUS_PER_NODE=4
GPU_NODES=2
WANT_GPUS=$((GPUS_PER_NODE * GPU_NODES))
KCTL=(kubectl --context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

if [[ "${1:-}" == "down" ]]; then
  kind delete cluster --name "${CLUSTER}"
  exit 0
fi

for tool in docker kind kubectl helm; do
  command -v "${tool}" >/dev/null || { echo "kind-up: ${tool} is not installed" >&2; exit 1; }
done

if ! kind get clusters | grep -qx "${CLUSTER}"; then
  kind create cluster --name "${CLUSTER}" --config deploy/kind/cluster.yaml
fi

echo "== Fake GPU operator ${FAKE_GPU_OPERATOR_VERSION}"
for node in $("${KCTL[@]}" get nodes -l '!node-role.kubernetes.io/control-plane' -o name); do
  "${KCTL[@]}" label --overwrite "${node}" run.ai/simulated-gpu-node-pool=default
done
helm --kube-context "kind-${CLUSTER}" upgrade -i gpu-operator \
  oci://ghcr.io/run-ai/fake-gpu-operator/fake-gpu-operator \
  --namespace gpu-operator --create-namespace \
  --version "${FAKE_GPU_OPERATOR_VERSION}" \
  -f deploy/kind/fake-gpu-operator-values.yaml --wait --timeout 5m

echo "== nvml-mock ${NVML_MOCK_VERSION}"
helm --kube-context "kind-${CLUSTER}" upgrade -i nvml-mock \
  oci://ghcr.io/nvidia/k8s-test-infra/chart/nvml-mock \
  --namespace nvml-mock --create-namespace \
  --version "${NVML_MOCK_VERSION}" \
  -f deploy/kind/nvml-mock-values.yaml --wait --timeout 5m
"${KCTL[@]}" -n nvml-mock rollout status daemonset/nvml-mock --timeout 3m

echo "== wattplane image"
docker build -t wattplane:dev .
kind load docker-image wattplane:dev --name "${CLUSTER}"

echo "== wattplane"
"${KCTL[@]}" apply -f deploy/kind/wattplane.yaml
"${KCTL[@]}" -n wattplane rollout status deployment/postgres --timeout 3m
# Restart everything so a rerun picks up a rebuilt image.
"${KCTL[@]}" -n wattplane rollout restart deployment/wattplane-inventory-manager
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-inventory-manager --timeout 3m
"${KCTL[@]}" -n wattplane rollout restart deployment/wattplane-sim deployment/wattplane-controller \
  daemonset/wattplane-node-agent
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-sim --timeout 3m
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-controller --timeout 3m
"${KCTL[@]}" -n wattplane rollout status daemonset/wattplane-node-agent --timeout 3m

# settings KEY=VALUE... stores settings through the inventory manager's API.
settings() {
  "${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- \
    /usr/local/bin/wattplane-ctl set "$@" >/dev/null
}
# scenario ID switches the mock inverter to another scenario.
scenario() {
  "${KCTL[@]}" -n wattplane exec deployment/wattplane-sim -- \
    /usr/local/bin/wattplane-ctl scenario "$1" >/dev/null
}
show_gpus() {
  "${PSQL[@]}" -c \
    "SELECT n.name AS node, g.gpu_index, g.min_limit_mw, g.max_limit_mw, g.desired_limit_mw, g.enforced_limit_mw
       FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 2"
}
fail() {
  echo "kind-up: FAILED: $1" >&2
  show_gpus >&2 || true
  "${PSQL[@]}" -c "SELECT key, value FROM settings ORDER BY 1" >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs daemonset/wattplane-node-agent --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane get pods -o wide >&2 || true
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
  echo "kind-up: OK: ${what}"
}
# expect_nvidia_smi WATTS checks the limit in the driver, not only in what
# the agent reports.
expect_nvidia_smi() {
  local pod
  for pod in $("${KCTL[@]}" -n nvml-mock get pods -l app.kubernetes.io/name=nvml-mock -o name); do
    "${KCTL[@]}" -n nvml-mock exec "${pod}" -- \
      nvidia-smi --query-gpu=index,power.limit --format=csv,noheader | tee /dev/stderr \
      | awk -F', ' -v want="$1" '{ split($2, w, "."); if (w[1] != want) bad = 1 } END { exit bad }' \
      || fail "nvidia-smi on ${pod} does not show $1 W"
  done
}

# A rerun starts from the same place as a first run.
settings controller.margin= gpu.safe_limit=
scenario midday_surplus

expect_gpus "${WANT_GPUS} GPUs in Postgres, each with a fresh reading" "true"

# Use case 1.1, GPU power follows the supply. The battery is at its reserve
# and there is no sun: the site can supply nothing, so the controller moves
# every GPU to the lowest limit it accepts.
scenario at_reserve
expect_gpus "no supply: every GPU at its lowest limit" "enforced_limit_mw = min_limit_mw"

# Strong sun, more than the GPUs can use: every GPU at its highest limit.
scenario midday_surplus
expect_gpus "strong sun: every GPU at its highest limit" "enforced_limit_mw = max_limit_mw"

# A setting changed while everything runs. With a margin held back, the
# supply left for the GPUs is exactly MID_W each, halfway through their
# range. The controller takes the margin on its next tick.
read -r MIN_W MAX_W < <("${PSQL[@]}" -AtF' ' -c \
  "SELECT min(min_limit_mw) / 1000, max(max_limit_mw) / 1000 FROM gpus WHERE removed_at IS NULL")
MID_W=$(((MIN_W + MAX_W) / 2))
SAFE_W=$(((MIN_W + MID_W) / 2))
MARGIN_W=$((SITE_SUPPLY_W - GPU_NODES * NODE_BASE_W - WANT_GPUS * MID_W))
settings "controller.margin=${MARGIN_W}"
expect_gpus "margin of ${MARGIN_W} W set while running: every GPU at ${MID_W} W" "enforced_limit_mw = ${MID_W} * 1000"
expect_nvidia_smi "${MID_W}"

# Every decision is in Postgres, with the supply reading that caused it.
orphans=$("${PSQL[@]}" -Atc "SELECT count(*) FROM decisions WHERE supply_reading_id IS NULL")
decisions=$("${PSQL[@]}" -Atc "SELECT count(*) FROM decisions")
"${PSQL[@]}" -c "SELECT d.reason, count(*) AS decisions, min(d.new_limit_mw) AS new_limit_mw, r.available_now_mw
  FROM decisions d JOIN supply_readings r ON r.id = d.supply_reading_id GROUP BY d.supply_reading_id, d.reason, r.available_now_mw
  ORDER BY d.supply_reading_id"
[[ "${decisions}" -ge $((3 * WANT_GPUS)) && "${orphans}" == 0 ]] \
  || fail "${decisions} decisions stored, ${orphans} of them without a supply reading"
echo "kind-up: OK: ${decisions} decisions stored, each with its supply reading"

# Use case 2.2, safe floor. The safe limit is a setting. With the site
# controller stopped, nothing renews the limits; they run out after 15
# seconds and every agent brings its GPUs down to the safe limit.
settings "gpu.safe_limit=${SAFE_W}"
"${KCTL[@]}" -n wattplane scale deployment/wattplane-controller --replicas=0
expect_gpus "controller stopped: every GPU at the safe limit of ${SAFE_W} W" "enforced_limit_mw = ${SAFE_W} * 1000"
expect_nvidia_smi "${SAFE_W}"

# The controller is back: the limits are in force again.
"${KCTL[@]}" -n wattplane scale deployment/wattplane-controller --replicas=1
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-controller --timeout 3m
expect_gpus "controller back: every GPU at ${MID_W} W again" "enforced_limit_mw = ${MID_W} * 1000"

# Leave the cluster as a first run would find it.
settings controller.margin= gpu.safe_limit=
expect_gpus "settings removed: every GPU at its highest limit" "enforced_limit_mw = max_limit_mw"
"${KCTL[@]}" -n wattplane logs daemonset/wattplane-node-agent --tail 15 || true
echo "kind-up: OK: limits follow the supply and the settings, and fall to the safe limit, set through NVML"
