#!/usr/bin/env bash
# Checks, on the cluster made by hack/kind-up.sh, that the node agent's
# chart is safe on real GPUs: it starts by setting nothing, and limits are
# put back to their defaults in the three ways docs/install.md names,
# and in no other. The driver here is NVIDIA's nvml-mock, and every limit
# is read from it with nvidia-smi, not only from what the agents report.
#
#   1. The chart's own values start the agents in recommend mode. Installed
#      so, with no sun and nothing in the battery, no GPU's limit changes
#      for 30 seconds, and a recommendation is stored for every GPU.
#   2. With agent.limit_mode=autonomous every GPU enforces its wanted
#      limit, the lowest it accepts.
#   3. A restart does not restore: after a rollout of the agents, and after
#      an agent pod is killed, every limit is as it was.
#   4. agent.limit_mode=restore brings every GPU to its default limit, and
#      the agents then leave them there.
#   5. By hand: "wattplane-node-agent -restore-limits" in each agent's pod
#      brings that server's GPUs to their defaults.
#   6. "helm uninstall" leaves every GPU at its default limit.
#   7. "helm uninstall --no-hooks" cannot tell the agents why they stop:
#      every limit stays as it was.
#
# It ends with the limits at their defaults, agent.limit_mode not stored,
# the sun back, and the agents that ran before it running again.
#
# About 6 minutes. Needs kubectl and helm, and the cluster up (make
# kind-up).
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
# From deploy/kind/fleets/l40s.env.
WANT_GPUS=8
CHART="deploy/charts/wattplane-node-agent"
VALUES="deploy/kind/node-agent-values.yaml"
# The release of the console's install command.
RELEASE="wattplane-agent"
# The manifest's node agents.
MANIFEST_AGENTS="wattplane-node-agent"
AGENT_LABEL="wattplane.baaz.dev/component=node-agent"
# The pods of the chart's agents.
AGENT_PODS="app.kubernetes.io/instance=${RELEASE},app.kubernetes.io/name=node-agent"
# From deploy/kind/wattplane.yaml: the token the kind cluster's inventory
# manager takes from agents before any site exists.
TOKEN="kind-only-agent-token"
INVENTORY="wattplane-inventory-manager.wattplane:9090"
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-restore l40s
HELM=(helm --kube-context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

WORK=$(mktemp -d)
HAD_MANIFEST_AGENTS=""
LOGS_PID=""

settings() {
  "${KCTL[@]}" -n wattplane exec deployment/wattplane-inventory-manager -- \
    /usr/local/bin/wattplane-ctl set "$@" >/dev/null
}
scenario() {
  "${KCTL[@]}" -n wattplane exec deployment/wattplane-sim -- \
    /usr/local/bin/wattplane-ctl scenario "$1" >/dev/null
}
sql() {
  "${PSQL[@]}" -At -c "$1"
}
show_gpus() {
  "${PSQL[@]}" -c \
    "SELECT n.name AS node, n.limit_mode, g.gpu_index, g.default_limit_mw, g.desired_limit_mw, g.enforced_limit_mw, g.limit_error
       FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 3"
}
# smi prints "node index watts" for every GPU, as the driver has it.
smi() {
  local pod
  for pod in $("${KCTL[@]}" -n nvml-mock get pods -l app.kubernetes.io/name=nvml-mock -o name); do
    "${KCTL[@]}" -n nvml-mock exec "${pod}" -- \
      nvidia-smi --query-gpu=index,power.limit --format=csv,noheader \
      | awk -F', ' -v pod="${pod##*/}" '{ split($2, w, "."); print pod, $1, w[1] }'
  done
}
install() {
  "${HELM[@]}" install "${RELEASE}" "${CHART}" --namespace wattplane \
    --set "inventory.address=${INVENTORY}" --set "site.token=${TOKEN}" \
    -f "${VALUES}" "$@" >/dev/null
  "${KCTL[@]}" -n wattplane rollout status "daemonset/${RELEASE}" --timeout 3m >/dev/null
}
cleanup() {
  local status=$?
  [[ -n "${LOGS_PID}" ]] && kill "${LOGS_PID}" 2>/dev/null || true
  # Leave nothing held down, whatever happened above.
  if "${HELM[@]}" -n wattplane status "${RELEASE}" >/dev/null 2>&1; then
    "${HELM[@]}" -n wattplane uninstall "${RELEASE}" --wait --timeout 5m >/dev/null 2>&1 || true
  fi
  settings agent.limit_mode= controller.margin= gpu.safe_limit= 2>/dev/null || true
  scenario midday_surplus 2>/dev/null || true
  if [[ -n "${HAD_MANIFEST_AGENTS}" ]]; then
    "${KCTL[@]}" apply -f deploy/kind/wattplane.yaml -l "${AGENT_LABEL}" >/dev/null || true
    "${KCTL[@]}" -n wattplane rollout status "daemonset/${MANIFEST_AGENTS}" --timeout 3m >/dev/null || true
  fi
  rm -rf "${WORK}"
  exit "${status}"
}
trap cleanup EXIT

fail() {
  echo "check-restore: FAILED: $1" >&2
  show_gpus >&2 || true
  smi >&2 || true
  "${PSQL[@]}" -c "SELECT key, value FROM settings ORDER BY 1" >&2 || true
  "${KCTL[@]}" -n wattplane logs "daemonset/${RELEASE}" -c node-agent --tail 30 >&2 || true
  "${KCTL[@]}" -n wattplane get pods -o wide >&2 || true
  exit 1
}

# expect_smi WHAT WATTS waits until the driver enforces WATTS on every GPU.
expect_smi() {
  local what="$1" want="$2" got=""
  echo "== Check: ${what}"
  for _ in $(seq 1 60); do
    got=$(smi 2>/dev/null | awk -v want="${want}" '$3 == want { n++ } END { print n + 0 }')
    [[ "${got}" == "${WANT_GPUS}" ]] && break
    sleep 2
  done
  smi
  [[ "${got}" == "${WANT_GPUS}" ]] || fail "${what}: the driver enforces ${want} W on ${got} GPUs, want ${WANT_GPUS}"
  echo "check-restore: OK: ${what}"
}
# hold_smi WHAT WATTS SECONDS checks that the driver enforces WATTS on
# every GPU for SECONDS, looking every 2 seconds.
hold_smi() {
  local what="$1" want="$2" seconds="$3" got=""
  echo "== Check: ${what}"
  for _ in $(seq 1 $((seconds / 2))); do
    got=$(smi | awk -v want="${want}" '$3 == want { n++ } END { print n + 0 }')
    [[ "${got}" == "${WANT_GPUS}" ]] || fail "${what}: the driver enforces ${want} W on ${got} GPUs, want ${WANT_GPUS}"
    sleep 2
  done
  echo "check-restore: OK: ${what}"
}
# expect_reported WHAT CONDITION waits until every GPU has a fresh sample
# that meets the SQL CONDITION on gpus g joined with nodes n.
expect_reported() {
  local what="$1" condition="$2" got=0
  echo "== Check: ${what}"
  for _ in $(seq 1 60); do
    got=$(sql "SELECT count(*) FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL
      AND g.sampled_at > now() - interval '10 seconds' AND (${condition})" 2>/dev/null || echo 0)
    [[ "${got}" == "${WANT_GPUS}" ]] && break
    sleep 2
  done
  [[ "${got}" == "${WANT_GPUS}" ]] || fail "${what}: true of ${got} GPUs, want ${WANT_GPUS}"
  echo "check-restore: OK: ${what}"
}
# expect_mode MODE waits until every agent has registered in MODE, as
# nodes.limit_mode has it: 1 recommend, 2 autonomous, 3 restore.
expect_mode() {
  local got=""
  for _ in $(seq 1 30); do
    got=$(sql "SELECT count(*) FROM nodes WHERE limit_mode = $1 AND last_seen_at > now() - interval '10 seconds'")
    [[ "${got}" == 2 ]] && return 0
    sleep 2
  done
  fail "limit mode $1: registered by ${got} agents, want 2"
}
# lowered sets limits, waits until every GPU is at its lowest limit, and
# goes back to recommend mode, which leaves the limits where they are.
lowered() {
  settings agent.limit_mode=autonomous
  expect_smi "limits set: every GPU at its lowest limit of ${MIN_W} W" "${MIN_W}"
  settings agent.limit_mode=recommend
  expect_mode 1
}

for tool in kubectl helm; do
  command -v "${tool}" >/dev/null || { echo "check-restore: ${tool} is not installed" >&2; exit 1; }
done
"${KCTL[@]}" -n wattplane get deployment/wattplane-inventory-manager >/dev/null 2>&1 \
  || { echo "check-restore: the cluster is not up: run make kind-up FLEET=l40s first" >&2; exit 1; }

echo "== The chart starts in recommend mode"
helm lint "${CHART}" --set inventory.address=inventory.example:9090 --set site.token=wp_lint >/dev/null
helm template "${RELEASE}" "${CHART}" --namespace wattplane \
  --set inventory.address=inventory.example:9090 --set site.token=wp_lint >"${WORK}/default.yaml"
grep -q '^    limit_mode: recommend$' "${WORK}/default.yaml" \
  || { echo "check-restore: FAILED: the chart's own values do not start in recommend mode" >&2; exit 1; }
echo "check-restore: OK: with only the address and the token, the chart's config file says limit_mode: recommend"

# One set of agents at a time: this check runs the chart's.
if "${KCTL[@]}" -n wattplane get "daemonset/${MANIFEST_AGENTS}" >/dev/null 2>&1; then
  HAD_MANIFEST_AGENTS=yes
  "${KCTL[@]}" delete -f deploy/kind/wattplane.yaml -l "${AGENT_LABEL}" --wait >/dev/null
fi
if "${HELM[@]}" -n wattplane status "${RELEASE}" >/dev/null 2>&1; then
  "${HELM[@]}" -n wattplane uninstall "${RELEASE}" --wait --timeout 5m >/dev/null
fi

# 1. Recommend mode sets nothing. No sun and the battery at its reserve:
# the site controller wants every GPU at its lowest limit.
settings agent.limit_mode= controller.margin= gpu.safe_limit=
scenario at_reserve
install --set config.limit_mode=recommend
expect_reported "${WANT_GPUS} GPUs report, in recommend mode, with their limit range from the driver" \
  "n.limit_mode = 1 AND g.limit_range_source = 1 AND n.can_set_limits"
read -r MIN_W DEFAULT_W < <("${PSQL[@]}" -AtF' ' -c \
  "SELECT min(min_limit_mw) / 1000, max(default_limit_mw) / 1000 FROM gpus WHERE removed_at IS NULL")
[[ "${MIN_W}" -lt "${DEFAULT_W}" ]] || fail "the lowest limit (${MIN_W} W) is not below the default (${DEFAULT_W} W)"
expect_smi "before anything: every GPU at its default limit of ${DEFAULT_W} W" "${DEFAULT_W}"
expect_reported "the site controller wants every GPU at ${MIN_W} W" "g.desired_limit_mw = ${MIN_W} * 1000"
hold_smi "recommend mode: no limit changes for 30 seconds" "${DEFAULT_W}" 30
pending=$(sql "SELECT count(DISTINCT gpu_uuid) FROM recommendations WHERE status = 'pending' AND recommended_limit_mw = ${MIN_W} * 1000")
[[ "${pending}" == "${WANT_GPUS}" ]] || fail "a recommendation of ${MIN_W} W is stored for ${pending} GPUs, want ${WANT_GPUS}"
echo "check-restore: OK: a recommendation of ${MIN_W} W is stored for each of the ${WANT_GPUS} GPUs"

# 2. Setting limits.
lowered

# 3. A restart does not restore. In recommend mode nothing would set the
# limits again, so a limit that went to its default would stay there.
"${KCTL[@]}" -n wattplane rollout restart "daemonset/${RELEASE}" >/dev/null
"${KCTL[@]}" -n wattplane rollout status "daemonset/${RELEASE}" --timeout 3m >/dev/null
expect_reported "the restarted agents report" "n.limit_mode = 1 AND n.registered_at > now() - interval '3 minutes'"
hold_smi "after a rollout of the agents: every GPU still at ${MIN_W} W" "${MIN_W}" 10
pod=$("${KCTL[@]}" -n wattplane get pods -l "${AGENT_PODS}" -o 'jsonpath={.items[0].metadata.name}')
"${KCTL[@]}" -n wattplane delete pod "${pod}" --grace-period=0 --force >/dev/null 2>&1 || fail "could not kill the agent pod ${pod}"
"${KCTL[@]}" -n wattplane rollout status "daemonset/${RELEASE}" --timeout 3m >/dev/null
hold_smi "after an agent pod was killed: every GPU still at ${MIN_W} W" "${MIN_W}" 10

# 4. The restore mode.
settings agent.limit_mode=restore
expect_smi "agent.limit_mode=restore: every GPU at its default limit of ${DEFAULT_W} W" "${DEFAULT_W}"
restored=$("${KCTL[@]}" -n wattplane logs -l "${AGENT_PODS}" \
  -c node-agent --tail 200 --prefix | grep -c "limit set from ${MIN_W} W to the default of ${DEFAULT_W} W" || true)
[[ "${restored}" == "${WANT_GPUS}" ]] || fail "the agents logged ${restored} restores, want ${WANT_GPUS}"
"${KCTL[@]}" -n wattplane logs -l "${AGENT_PODS}" \
  -c node-agent --tail 200 | grep "to the default of" | head -2
expect_mode 3
# The controller still wants the lowest limit: restore mode acts on none.
hold_smi "restore mode: the agents then leave every GPU at ${DEFAULT_W} W" "${DEFAULT_W}" 10

# 5. By hand.
lowered
for pod in $("${KCTL[@]}" -n wattplane get pods -l "${AGENT_PODS}" -o name); do
  "${KCTL[@]}" -n wattplane exec "${pod}" -c node-agent -- \
    /usr/local/bin/wattplane-node-agent -config /etc/wattplane/config/node-agent.yaml -restore-limits \
    || fail "wattplane-node-agent -restore-limits failed in ${pod}"
done
expect_smi "wattplane-node-agent -restore-limits: every GPU at its default limit of ${DEFAULT_W} W" "${DEFAULT_W}"

# 6. Uninstall. The agents' last lines are followed before they go.
lowered
"${KCTL[@]}" -n wattplane logs -f -l "${AGENT_PODS}" \
  -c node-agent --tail 0 --prefix >"${WORK}/uninstall.log" 2>/dev/null &
LOGS_PID=$!
"${HELM[@]}" -n wattplane uninstall "${RELEASE}" --wait --timeout 5m
wait "${LOGS_PID}" 2>/dev/null || true
LOGS_PID=""
grep "stopping:" "${WORK}/uninstall.log" || true
left=$("${KCTL[@]}" -n wattplane get pods -l app.kubernetes.io/instance="${RELEASE}" -o name | wc -l)
[[ "${left}" == 0 ]] || fail "after helm uninstall ${left} pods of the release are left"
expect_smi "helm uninstall: every GPU at its default limit of ${DEFAULT_W} W" "${DEFAULT_W}"

# 7. Without the chart's hook the agents get no plain answer, and so
# change nothing.
install --set config.limit_mode=recommend
lowered
"${HELM[@]}" -n wattplane uninstall "${RELEASE}" --no-hooks --wait --timeout 5m
hold_smi "helm uninstall --no-hooks: every GPU still at ${MIN_W} W" "${MIN_W}" 6

# Leave every GPU at its default: install once more and uninstall.
install --set config.limit_mode=recommend
"${HELM[@]}" -n wattplane uninstall "${RELEASE}" --wait --timeout 5m >/dev/null
expect_smi "at the end: every GPU at its default limit of ${DEFAULT_W} W" "${DEFAULT_W}"

echo "check-restore: OK: the chart starts in recommend mode; restore mode, -restore-limits and helm uninstall put every limit back; a restart does not"
