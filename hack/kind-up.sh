#!/usr/bin/env bash
# Brings up wattplane on a local kind cluster with fake GPUs, then checks
# that every GPU is in Postgres with a reading, and that a limit wanted for
# a GPU is set on it and read back.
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
# The limit the check asks every GPU to take, inside the L40S range.
CHECK_LIMIT_MW=200000
# From deploy/kind/fake-gpu-operator-values.yaml and cluster.yaml.
GPUS_PER_NODE=4
GPU_NODES=2
WANT_GPUS=$((GPUS_PER_NODE * GPU_NODES))
KCTL=(kubectl --context "kind-${CLUSTER}")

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
"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-inventory-manager --timeout 3m
# Restart the agents so a rerun picks up a rebuilt image.
"${KCTL[@]}" -n wattplane rollout restart daemonset/wattplane-node-agent
"${KCTL[@]}" -n wattplane rollout status daemonset/wattplane-node-agent --timeout 3m

echo "== Check: ${WANT_GPUS} GPUs in Postgres, each with a fresh reading"
query="SELECT count(*) FROM gpus WHERE removed_at IS NULL AND sampled_at > now() - interval '10 seconds'"
got=0
for _ in $(seq 1 60); do
  got=$("${KCTL[@]}" -n wattplane exec deployment/postgres -- \
    psql -U wattplane -d wattplane -Atc "${query}" 2>/dev/null || echo 0)
  [[ "${got}" == "${WANT_GPUS}" ]] && break
  sleep 2
done

"${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane -c \
  "SELECT n.cluster, n.name AS node, g.gpu_index, g.uuid, g.model, g.power_draw_mw, g.enforced_limit_mw
     FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 2, 3"

if [[ "${got}" != "${WANT_GPUS}" ]]; then
  echo "kind-up: FAILED: ${got} GPUs with a fresh reading, want ${WANT_GPUS}" >&2
  "${KCTL[@]}" -n wattplane logs daemonset/wattplane-node-agent --tail 30 >&2 || true
  "${KCTL[@]}" -n gpu-operator get pods -o wide >&2 || true
  exit 1
fi
echo "kind-up: OK: ${got} GPUs with a fresh reading"

# Until the site controller runs here (roadmap step 0.5), the check stands in
# for it: it writes the wanted limit and the controller's heartbeat straight
# into Postgres. The agents then set the limit through NVML and report what
# the GPUs enforce.
echo "== Check: every GPU takes a limit of ${CHECK_LIMIT_MW} mW"
want_limit="UPDATE gpus SET desired_limit_mw = ${CHECK_LIMIT_MW}, desired_limit_set_at = now() WHERE removed_at IS NULL;
  UPDATE control_state SET controller_seen_at = now()"
query="SELECT count(*) FROM gpus WHERE removed_at IS NULL AND enforced_limit_mw = ${CHECK_LIMIT_MW}
  AND sampled_at > now() - interval '10 seconds'"
got=0
for _ in $(seq 1 30); do
  "${KCTL[@]}" -n wattplane exec deployment/postgres -- \
    psql -U wattplane -d wattplane -qc "${want_limit}" >/dev/null
  sleep 2
  got=$("${KCTL[@]}" -n wattplane exec deployment/postgres -- \
    psql -U wattplane -d wattplane -Atc "${query}" 2>/dev/null || echo 0)
  [[ "${got}" == "${WANT_GPUS}" ]] && break
done

"${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane -c \
  "SELECT n.name AS node, g.gpu_index, g.min_limit_mw, g.max_limit_mw, g.desired_limit_mw, g.enforced_limit_mw
     FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 2"
"${KCTL[@]}" -n wattplane logs daemonset/wattplane-node-agent --tail 15 || true

if [[ "${got}" != "${WANT_GPUS}" ]]; then
  echo "kind-up: FAILED: ${got} GPUs enforce ${CHECK_LIMIT_MW} mW, want ${WANT_GPUS}" >&2
  "${KCTL[@]}" -n nvml-mock get pods -o wide >&2 || true
  exit 1
fi

# The limit must be in the driver, not only in what the agent reports.
for pod in $("${KCTL[@]}" -n nvml-mock get pods -l app.kubernetes.io/name=nvml-mock -o name); do
  "${KCTL[@]}" -n nvml-mock exec "${pod}" -- \
    nvidia-smi --query-gpu=index,power.limit --format=csv,noheader | tee /dev/stderr \
    | awk -F', ' -v want="$((CHECK_LIMIT_MW / 1000))" '{ split($2, w, "."); if (w[1] != want) bad = 1 } END { exit bad }' \
    || { echo "kind-up: FAILED: nvidia-smi on ${pod} does not show ${CHECK_LIMIT_MW} mW" >&2; exit 1; }
done
echo "kind-up: OK: ${got} GPUs enforce ${CHECK_LIMIT_MW} mW, set through NVML"
