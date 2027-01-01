#!/usr/bin/env bash
# Checks the install command of the web console on the cluster made by
# hack/kind-up.sh, by running it:
#
#   1. the node agent's chart passes helm lint;
#   2. "Add your GPU servers" and Settings show the same install command,
#      with the site's token, whose SHA-256 is what the inventory manager
#      keeps;
#   3. with the manifest's node agents removed, the page's command, run
#      with deploy/kind/node-agent-values.yaml for what only kind needs,
#      brings both servers back: every GPU reports, takes its limit and
#      reads its base power from the BMC;
#   4. with another token the agents are refused, and no server reports;
#   5. the manifest's node agents are put back.
#
# About 3 minutes. Needs kubectl, curl, helm and sha256sum, and the cluster
# up (make kind-check).
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18095}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
# From deploy/kind/fleets/l40s.env.
WANT_GPUS=8
WANT_SERVERS=2
CHART="deploy/charts/wattplane-node-agent"
VALUES="deploy/kind/node-agent-values.yaml"
# The release of the console's install command.
RELEASE="wattplane-agent"
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-agent-chart l40s
HELM=(helm --kube-context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARD_PID=""
SWAPPED=""

# put_back removes the chart's agents and puts the manifest's back.
put_back() {
  "${HELM[@]}" -n wattplane uninstall "${RELEASE}" --wait >/dev/null 2>&1 || true
  "${KCTL[@]}" apply -f deploy/kind/wattplane.yaml -l wattplane.baaz.dev/component=node-agent >/dev/null
  "${KCTL[@]}" -n wattplane rollout status daemonset/wattplane-node-agent --timeout 3m >/dev/null
}
cleanup() {
  if [[ -n "${SWAPPED}" ]]; then
    put_back || true
  fi
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  rm -rf "${WORK}"
}
trap cleanup EXIT

sql() {
  "${PSQL[@]}" -At -c "$1"
}
fail() {
  echo "check-agent-chart: FAILED: $1" >&2
  "${PSQL[@]}" -c "SELECT cluster, name, last_seen_at, base_power_source, base_power_read_at FROM nodes ORDER BY 1, 2" >&2 || true
  "${KCTL[@]}" -n wattplane get pods -o wide >&2 || true
  "${KCTL[@]}" -n wattplane logs "daemonset/${RELEASE}" -c node-agent --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-console --tail 20 >&2 || true
  exit 1
}

# forward starts the forwarded port, again if it has gone.
forward() {
  curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && return 0
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  "${KCTL[@]}" -n wattplane port-forward service/wattplane-console "${PORT}:8090" >"${WORK}/forward.log" 2>&1 &
  FORWARD_PID=$!
  for _ in $(seq 1 30); do
    curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && return 0
    sleep 1
  done
  cat "${WORK}/forward.log" >&2
  fail "the console does not answer /healthz through the forwarded port"
}
# status METHOD PATH [curl arguments] prints the HTTP status of a request
# made with the cookies of this check, and leaves the body in ${WORK}/body.
status() {
  local method="$1" path="$2"
  shift 2
  forward
  curl -sS -o "${WORK}/body" -w '%{http_code}' -b "${JAR}" -c "${JAR}" -X "${method}" "$@" "${BASE}${path}"
}
token() {
  grep -o 'name="token" value="[^"]*"' "${WORK}/body" | head -1 | sed 's/.*value="//; s/"$//'
}
# command prints the install command on the page in ${WORK}/body, as a
# person would copy it.
command() {
  sed -n '/<pre id="install-command"/,/<\/pre>/p' "${WORK}/body" \
    | sed 's/<[^>]*>//g; s/&#43;/+/g; s/&lt;/</g; s/&gt;/>/g; s/&#34;/"/g; s/&#39;/'"'"'/g; s/&amp;/\&/g'
}
# reporting prints how many nodes reported in the last 5 seconds.
reporting() {
  sql "SELECT count(*) FROM nodes WHERE last_seen_at > now() - interval '5 seconds'"
}
# wait_reporting N waits up to two minutes for N nodes to report.
wait_reporting() {
  local got=""
  for _ in $(seq 1 60); do
    got=$(reporting)
    [[ "${got}" == "$1" ]] && return 0
    sleep 2
  done
  fail "${got} servers report, want $1"
}

"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m >/dev/null
wait_reporting "${WANT_SERVERS}"

echo "== Check: the node agent's chart passes helm lint"
helm lint "${CHART}" --set inventory.address=inventory.example:9090 --set site.token=wp_lint >/dev/null \
  || fail "helm lint ${CHART}"
echo "check-agent-chart: OK: helm lint"

echo "== Check: Add your GPU servers and Settings show the install command with the site's token"
rm -f "${JAR}"
status GET /sign-in >/dev/null
code=$(status POST /sign-in --data-urlencode "token=$(token)" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
[[ "${code}" == "303" ]] || fail "sign-in: status ${code}, want 303"
code=$(status GET /gpus/add)
[[ "${code}" == "200" ]] || fail "GET /gpus/add: status ${code}, want 200"
command >"${WORK}/command"
[[ -s "${WORK}/command" ]] || fail "Add your GPU servers shows no install command: $(sed 's/<[^>]*>/ /g' "${WORK}/body" | tr -s ' \n' ' ' | grep -o 'Install command.\{0,300\}')"
echo "-- the command:"
cat "${WORK}/command"
status GET /settings >/dev/null
diff <(command) "${WORK}/command" >/dev/null || fail "Settings shows another install command: $(command)"

SITE_TOKEN=$(grep -o -- '--set site\.token=[^ ]*' "${WORK}/command" | sed 's/.*=//')
[[ "${SITE_TOKEN}" =~ ^wp_[0-9A-Za-z]{20}$ ]] || fail "the command's token is \"${SITE_TOKEN}\", want wp_ and 20 letters or digits"
grep -qF -- "--set inventory.address=wattplane-inventory-manager.wattplane:9090" "${WORK}/command" \
  || fail "the command does not name the inventory manager of the console's config file"
grep -qF -- "./${CHART}" "${WORK}/command" || fail "the command does not name the chart of the console's config file"
# Nothing in it but what a command of this shape has, so it can be run.
! grep -q '[^-A-Za-z0-9 ./:_=\\]' "${WORK}/command" || fail "the command has characters it should not"
[[ "$(sql "SELECT encode(token_hash, 'hex') FROM site_tokens")" == "$(printf '%s' "${SITE_TOKEN}" | sha256sum | cut -d' ' -f1)" ]] \
  || fail "the inventory manager does not keep the SHA-256 of the command's token"
echo "check-agent-chart: OK: the command carries the site's token"

echo "== Check: the page's command brings the servers back in place of the manifest's agents"
SWAPPED="yes"
"${KCTL[@]}" -n wattplane delete daemonset wattplane-node-agent --wait >/dev/null
"${KCTL[@]}" -n wattplane wait --for=delete pod -l app=wattplane-node-agent --timeout 2m >/dev/null || true
sleep 6
wait_reporting 0
eval "$(tr '\n' ' ' <"${WORK}/command" | sed 's/\\ / /g')" \
  --kube-context "kind-${CLUSTER}" -f "${VALUES}" --wait --timeout 3m >/dev/null \
  || fail "the install command failed"
wait_reporting "${WANT_SERVERS}"
got=0
for _ in $(seq 1 60); do
  got=$(sql "SELECT count(*) FROM gpus WHERE removed_at IS NULL AND sampled_at > now() - interval '10 seconds'
    AND desired_limit_mw IS NOT NULL AND enforced_limit_mw = desired_limit_mw")
  [[ "${got}" == "${WANT_GPUS}" ]] && break
  sleep 2
done
[[ "${got}" == "${WANT_GPUS}" ]] || fail "${got} GPUs report and hold their limit with the chart's agents, want ${WANT_GPUS}"
got=$(sql "SELECT count(*) FROM nodes WHERE base_power_source = 2 AND base_power_read_at > now() - interval '30 seconds'")
[[ "${got}" == "${WANT_SERVERS}" ]] || fail "${got} servers read their base power from the BMC with the chart's agents, want ${WANT_SERVERS}"
echo "check-agent-chart: OK: ${WANT_GPUS} GPUs on ${WANT_SERVERS} servers report through the chart's agents"

echo "== Check: with another token the agents are refused"
"${HELM[@]}" -n wattplane upgrade "${RELEASE}" "./${CHART}" --reuse-values \
  --set site.token=wp_notthetokenofthissite --wait --timeout 3m >/dev/null || fail "helm upgrade with another token failed"
sleep 6
wait_reporting 0
"${KCTL[@]}" -n wattplane logs "daemonset/${RELEASE}" -c node-agent --tail 50 2>/dev/null | grep -q "Unauthenticated" \
  || fail "the agents with another token do not log that they were refused"
echo "check-agent-chart: OK: another token is refused"

echo "== Check: the manifest's agents come back"
put_back
SWAPPED=""
wait_reporting "${WANT_SERVERS}"
echo "check-agent-chart: OK: the manifest's agents report again"

echo "check-agent-chart: OK"
