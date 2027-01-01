#!/usr/bin/env bash
# Checks the console's flow on real GPUs, on the cluster made by
# hack/kind-up.sh: that no limit reaches a GPU until a person presses "Set
# limits", and that every limit goes back to its default in the ways the
# console and the chart offer. The console is used over HTTP the way a
# browser would, and every limit is read from the driver, NVIDIA's
# nvml-mock, with nvidia-smi.
#
# The kind cluster's agents report simulated power, so the console is in
# Simulation there and none of this can be reached. For this check the
# node agent chart is installed with its own values, which start the
# agents in recommend mode, and with the test-only key
# config.test_report_real_power: the agents then say their GPU power is
# real, and nothing else about them changes. Never set that key on a real
# server.
#
#   1  with the chart installed in recommend mode and the site wanting
#      every GPU at its lowest limit, the console says "Simulated site, real GPUs (test
#      switch)", no limit changes for 30 seconds, a recommendation is
#      stored for every GPU, and Replay starts nothing
#   2  "Set limits" makes every GPU enforce its wanted limit
#   3  a restarted agent pod, and a rollout of the agents, leave every
#      limit as it was
#   4  "Stop setting limits" with "Back to default limits" brings every
#      GPU to its default, and the console then goes back to recommending
#   5  "helm uninstall" leaves every GPU at its default limit
#
# It ends with the limits at their defaults, agent.limit_mode not stored,
# the supply back, and the agents that ran before it running again.
#
# About 5 minutes. Needs kubectl, helm and curl, and the cluster up (make
# kind-up).
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18099}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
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
check_fleet check-console-modes l40s
HELM=(helm --kube-context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARD_PID=""
HAD_MANIFEST_AGENTS=""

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
    "SELECT n.name AS node, n.limit_mode, n.simulated_power, g.gpu_index, g.default_limit_mw, g.desired_limit_mw, g.enforced_limit_mw, g.limit_error
       FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 4"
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
cleanup() {
  local status=$?
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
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
  echo "check-console-modes: FAILED: $1" >&2
  show_gpus >&2 || true
  smi >&2 || true
  "${PSQL[@]}" -c "SELECT key, value FROM settings ORDER BY 1" >&2 || true
  "${KCTL[@]}" -n wattplane logs "daemonset/${RELEASE}" -c node-agent --tail 30 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-console --tail 30 >&2 || true
  exit 1
}
ok() {
  echo "check-console-modes: OK: $1"
}
# status METHOD PATH [curl arguments] prints the HTTP status of a request
# made with the cookies of this check, and leaves the body in ${WORK}/body
# and the headers in ${WORK}/headers.
status() {
  local method="$1" path="$2"
  shift 2
  curl -sS -o "${WORK}/body" -D "${WORK}/headers" -w '%{http_code}' \
    -b "${JAR}" -c "${JAR}" -X "${method}" "$@" "${BASE}${path}"
}
location() {
  tr -d '\r' <"${WORK}/headers" | awk 'tolower($1) == "location:" {print $2}'
}
token() {
  grep -o 'name="token" value="[^"]*"' "${WORK}/body" | head -1 | sed 's/.*value="//; s/"$//'
}
text() {
  sed "s/<[^>]*>/ /g; s/&#39;/'/g; s/&#43;/+/g; s/&amp;/\&/g" "${WORK}/body" | tr -s ' \n\r\t' ' '
}
says() {
  text | grep -qF "$1"
}
# expect_smi WHAT WATTS waits until the driver enforces WATTS on every GPU.
expect_smi() {
  local what="$1" want="$2" got=""
  for _ in $(seq 1 60); do
    got=$(smi 2>/dev/null | awk -v want="${want}" '$3 == want { n++ } END { print n + 0 }')
    [[ "${got}" == "${WANT_GPUS}" ]] && break
    sleep 2
  done
  smi
  [[ "${got}" == "${WANT_GPUS}" ]] || fail "${what}: the driver enforces ${want} W on ${got} GPUs, want ${WANT_GPUS}"
  ok "${what}"
}
# hold_smi WHAT WATTS SECONDS checks that the driver enforces WATTS on
# every GPU for SECONDS, looking every 2 seconds.
hold_smi() {
  local what="$1" want="$2" seconds="$3" got=""
  for _ in $(seq 1 $((seconds / 2))); do
    got=$(smi | awk -v want="${want}" '$3 == want { n++ } END { print n + 0 }')
    [[ "${got}" == "${WANT_GPUS}" ]] || fail "${what}: the driver enforces ${want} W on ${got} GPUs, want ${WANT_GPUS}"
    sleep 2
  done
  ok "${what}"
}
# expect_reported WHAT CONDITION waits until every GPU has a fresh sample
# that meets the SQL CONDITION on gpus g joined with nodes n.
expect_reported() {
  local what="$1" condition="$2" got=0
  for _ in $(seq 1 60); do
    got=$(sql "SELECT count(*) FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL
      AND g.sampled_at > now() - interval '10 seconds' AND (${condition})" 2>/dev/null || echo 0)
    [[ "${got}" == "${WANT_GPUS}" ]] && break
    sleep 2
  done
  [[ "${got}" == "${WANT_GPUS}" ]] || fail "${what}: true of ${got} GPUs, want ${WANT_GPUS}"
  ok "${what}"
}
# stored_mode prints the stored agent.limit_mode, or nothing.
stored_mode() {
  sql "SELECT value FROM settings WHERE key = 'agent.limit_mode'"
}
# gpus_page reads the GPUs page and prints which bar it shows: recommend
# or setting.
gpus_page() {
  local code
  code=$(status GET /gpus)
  [[ "${code}" == 200 ]] || fail "GET /gpus: status ${code}, want 200"
  grep -o 'data-limits="[a-z]*"' "${WORK}/body" | head -1 | sed 's/.*="//; s/"$//'
}
# expect_bar WANT waits until the GPUs page shows that bar.
expect_bar() {
  local got=""
  for _ in $(seq 1 30); do
    got=$(gpus_page)
    [[ "${got}" == "$1" ]] && return 0
    sleep 2
  done
  fail "the GPUs page shows the bar \"${got}\", want \"$1\": $(text | cut -c1-400)"
}

for tool in kubectl helm curl; do
  command -v "${tool}" >/dev/null || { echo "check-console-modes: ${tool} is not installed" >&2; exit 1; }
done
"${KCTL[@]}" -n wattplane get deployment/wattplane-console >/dev/null 2>&1 \
  || { echo "check-console-modes: the cluster is not up: run make kind-up FLEET=l40s first" >&2; exit 1; }
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'")" == 0 ]] \
  || { echo "check-console-modes: a replay is running: stop it first" >&2; exit 1; }

echo "== The agent chart, with only the address and the token"
helm template "${RELEASE}" "${CHART}" --namespace wattplane \
  --set inventory.address=inventory.example:9090 --set site.token=wp_lint >"${WORK}/default.yaml"
grep -q '^    limit_mode: recommend$' "${WORK}/default.yaml" \
  || fail "the chart's own values do not start in recommend mode"
ok "with only the address and the token, the chart's config file says limit_mode: recommend"

# One set of agents at a time: this check runs the chart's.
if "${KCTL[@]}" -n wattplane get "daemonset/${MANIFEST_AGENTS}" >/dev/null 2>&1; then
  HAD_MANIFEST_AGENTS=yes
  "${KCTL[@]}" delete -f deploy/kind/wattplane.yaml -l "${AGENT_LABEL}" --wait >/dev/null
fi
if "${HELM[@]}" -n wattplane status "${RELEASE}" >/dev/null 2>&1; then
  "${HELM[@]}" -n wattplane uninstall "${RELEASE}" --wait --timeout 5m >/dev/null
fi

# No sun and the battery at its reserve: the site controller wants every
# GPU at its lowest limit, which is not its default.
settings agent.limit_mode= controller.margin= gpu.safe_limit=
scenario at_reserve
# What only kind needs, the chart's own recommend mode said out loud, and
# the test-only key that makes the agents say their power is real.
"${HELM[@]}" install "${RELEASE}" "${CHART}" --namespace wattplane \
  --set "inventory.address=${INVENTORY}" --set "site.token=${TOKEN}" \
  -f "${VALUES}" --set config.limit_mode=recommend --set config.test_report_real_power=true >/dev/null
"${KCTL[@]}" -n wattplane rollout status "daemonset/${RELEASE}" --timeout 3m >/dev/null

"${KCTL[@]}" -n wattplane port-forward service/wattplane-console "${PORT}:8090" >"${WORK}/forward.log" 2>&1 &
FORWARD_PID=$!
for _ in $(seq 1 30); do
  curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && break
  sleep 1
done
curl -fsS "${BASE}/healthz" >/dev/null || { cat "${WORK}/forward.log" >&2; fail "the console does not answer /healthz through the forwarded port"; }
status GET /sign-in >/dev/null
code=$(status POST /sign-in --data-urlencode "token=$(token)" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
[[ "${code}" == 303 ]] || fail "sign-in: status ${code}, want 303"

echo "== Check 1: recommend mode sets nothing"
expect_reported "${WANT_GPUS} GPUs report real power, in recommend mode, from agents that can set limits" \
  "n.limit_mode = 1 AND NOT n.simulated_power AND n.can_set_limits"
read -r MIN_W DEFAULT_W < <("${PSQL[@]}" -AtF' ' -c \
  "SELECT min(min_limit_mw) / 1000, max(default_limit_mw) / 1000 FROM gpus WHERE removed_at IS NULL")
[[ "${MIN_W}" -lt "${DEFAULT_W}" ]] || fail "the lowest limit (${MIN_W} W) is not below the default (${DEFAULT_W} W)"
expect_smi "1: before anything, every GPU is at its default limit of ${DEFAULT_W} W" "${DEFAULT_W}"
expect_reported "1: the site controller wants every GPU at ${MIN_W} W" "g.desired_limit_mw = ${MIN_W} * 1000"
hold_smi "1: recommend mode: no limit changes for 30 seconds" "${DEFAULT_W}" 30
pending=$(sql "SELECT count(DISTINCT gpu_uuid) FROM recommendations WHERE status = 'pending' AND recommended_limit_mw = ${MIN_W} * 1000")
[[ "${pending}" == "${WANT_GPUS}" ]] || fail "a recommendation of ${MIN_W} W is stored for ${pending} GPUs, want ${WANT_GPUS}"
ok "1: a recommendation of ${MIN_W} W is stored for each of the ${WANT_GPUS} GPUs"
expect_bar recommend
grep -q 'data-mode' "${WORK}/body" && says "Simulated site, real GPUs (test switch)" || fail "the GPUs page does not carry the tag \"Simulated site, real GPUs (test switch)\": $(text | cut -c1-300)"
says "Recommend only" && says "Nothing is set on these GPUs." && grep -q 'href="/gpus/set-limits"' "${WORK}/body" \
  || fail "the GPUs page does not say \"Recommend only\" and \"Nothing is set on these GPUs.\" with the link to Set limits: $(text | cut -c1-400)"
grep -q 'data-wants' "${WORK}/body" || fail "the GPUs page does not say what WattPlane wants: $(text | cut -c1-400)"
ok "1: the GPUs page carries \"Simulated site, real GPUs (test switch)\", says \"Recommend only\" and \"Nothing is set on these GPUs.\", and offers \"Set limits\""
# Replay sets limits, so it starts nothing until they are set.
status POST /sites/open --data-urlencode "token=$(status GET /sites >/dev/null; token)" \
  --data-urlencode "site=$(grep -o 'data-site="[0-9]*"' "${WORK}/body" | head -1 | tr -dc 0-9)" >/dev/null
code=$(status GET /replay)
[[ "${code}" == 200 ]] && grep -q 'data-gate' "${WORK}/body" \
  || fail "the Replay page has no line in place of \"Start replay\" while limits are recommended only: status ${code}: $(text | cut -c1-400)"
gate=$(tr '\n' ' ' <"${WORK}/body" | grep -o '<span data-gate[^>]*>[^<]*' | sed 's/<[^>]*>//')
code=$(status POST /replay/start --data-urlencode "token=$(token)" --data-urlencode "speed=288")
[[ "${code}" != 303 ]] || fail "Start replay was taken while limits are recommended only"
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'")" == 0 ]] || fail "a replay runs while limits are recommended only"
hold_smi "1: Replay says \"${gate}\" and starts nothing: every GPU still at ${DEFAULT_W} W" "${DEFAULT_W}" 6

echo "== Check 2: Set limits"
code=$(status GET /gpus/set-limits)
[[ "${code}" == 200 ]] || fail "GET /gpus/set-limits: status ${code}, want 200"
echo "check-console-modes: the page before any limit reaches a GPU says:"
text | sed 's/.*Sign out//' | cut -c1-700 | sed 's/^/  /'
hold_smi "2: opening the page changes nothing" "${DEFAULT_W}" 4
code=$(status POST /gpus/set-limits --data-urlencode "token=$(token)")
[[ "${code}" == 303 && "$(location)" == /gpus ]] || fail "Set limits: status ${code} to \"$(location)\", want 303 to /gpus: $(text | cut -c1-300)"
[[ "$(stored_mode)" == autonomous ]] || fail "after Set limits agent.limit_mode is \"$(stored_mode)\", want autonomous"
expect_smi "2: after \"Set limits\" every GPU enforces its wanted limit of ${MIN_W} W" "${MIN_W}"
expect_reported "2: every GPU reports the limit WattPlane wants as enforced" "g.enforced_limit_mw = g.desired_limit_mw AND n.limit_mode = 2"
expect_bar setting
grep -q 'href="/gpus/stop-limits"' "${WORK}/body" || fail "the GPUs page does not offer \"Stop setting limits\": $(text | cut -c1-400)"
ok "2: the GPUs page says that WattPlane is setting limits and offers \"Stop setting limits\""

echo "== Check 3: a restart leaves every limit as it was"
# With "Leave limits as they are" the agents go back to recommending, so
# nothing would set a limit again that a restart had put to its default.
code=$(status GET "/gpus/stop-limits?choice=leave")
[[ "${code}" == 200 ]] || fail "GET /gpus/stop-limits?choice=leave: status ${code}, want 200"
code=$(status POST /gpus/stop-limits --data-urlencode "token=$(token)" --data-urlencode "choice=leave")
[[ "${code}" == 303 && "$(location)" == /gpus ]] || fail "Stop setting limits, leave: status ${code} to \"$(location)\", want 303 to /gpus: $(text | cut -c1-300)"
[[ "$(stored_mode)" == recommend ]] || fail "after \"Leave limits as they are\" agent.limit_mode is \"$(stored_mode)\", want recommend"
expect_reported "3: \"Leave limits as they are\": the agents recommend again" "n.limit_mode = 1"
hold_smi "3: \"Leave limits as they are\": every GPU still at ${MIN_W} W" "${MIN_W}" 6
pod=$("${KCTL[@]}" -n wattplane get pods -l "${AGENT_PODS}" -o 'jsonpath={.items[0].metadata.name}')
"${KCTL[@]}" -n wattplane delete pod "${pod}" --wait=true >/dev/null 2>&1 || fail "could not restart the agent pod ${pod}"
"${KCTL[@]}" -n wattplane rollout status "daemonset/${RELEASE}" --timeout 3m >/dev/null
hold_smi "3: after the agent pod ${pod} was restarted: every GPU still at ${MIN_W} W" "${MIN_W}" 10
"${KCTL[@]}" -n wattplane rollout restart "daemonset/${RELEASE}" >/dev/null
"${KCTL[@]}" -n wattplane rollout status "daemonset/${RELEASE}" --timeout 3m >/dev/null
expect_reported "3: the restarted agents report" "n.limit_mode = 1 AND n.registered_at > now() - interval '3 minutes'"
hold_smi "3: after a rollout of the agents: every GPU still at ${MIN_W} W" "${MIN_W}" 10

echo "== Check 4: Back to default limits"
code=$(status GET "/gpus/stop-limits?choice=default")
[[ "${code}" == 200 ]] && says "Back to default limits" || fail "GET /gpus/stop-limits?choice=default: status ${code}: $(text | cut -c1-300)"
code=$(status POST /gpus/stop-limits --data-urlencode "token=$(token)" --data-urlencode "choice=default")
[[ "${code}" == 303 && "$(location)" == /gpus ]] || fail "Stop setting limits, back to default: status ${code} to \"$(location)\", want 303 to /gpus: $(text | cut -c1-300)"
expect_smi "4: after \"Back to default limits\" every GPU is at its default limit of ${DEFAULT_W} W" "${DEFAULT_W}"
got=""
for _ in $(seq 1 30); do
  got=$(stored_mode)
  [[ "${got}" == recommend ]] && break
  sleep 2
done
[[ "${got}" == recommend ]] || fail "after every GPU was back at its default agent.limit_mode is \"${got}\", want recommend"
expect_bar recommend
# The site still wants the lowest limit: nothing acts on it.
hold_smi "4: the console then recommends again, and every GPU stays at ${DEFAULT_W} W" "${DEFAULT_W}" 10

echo "== Check 5: helm uninstall"
code=$(status GET /gpus/set-limits)
code=$(status POST /gpus/set-limits --data-urlencode "token=$(token)")
[[ "${code}" == 303 ]] || fail "Set limits, the second time: status ${code}, want 303: $(text | cut -c1-300)"
expect_smi "5: limits set again: every GPU at ${MIN_W} W" "${MIN_W}"
"${HELM[@]}" -n wattplane uninstall "${RELEASE}" --wait --timeout 5m
left=$("${KCTL[@]}" -n wattplane get pods -l app.kubernetes.io/instance="${RELEASE}" -o name | wc -l)
[[ "${left}" == 0 ]] || fail "after helm uninstall ${left} pods of the release are left"
expect_smi "5: after helm uninstall every GPU is at its default limit of ${DEFAULT_W} W" "${DEFAULT_W}"

echo "check-console-modes: OK"
