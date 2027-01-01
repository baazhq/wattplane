#!/usr/bin/env bash
# Checks the install for a real cluster (docs/install.md) on the cluster
# made by hack/kind-up.sh: the wattplane-server chart in a namespace of its own,
# beside the site of the kind manifest, and the agents' chart installed
# with the command its console shows.
#
#   1. both charts pass helm lint and are packaged (make chart);
#   2. the chart installs with nothing but the console's account, and every
#      program becomes ready, on a bundled Postgres with a volume;
#   3. no ConfigMap holds the account, a key or a token, and the console
#      starts with no site;
#   4. the console signs in with the password given to the chart, makes a
#      first site, and its install command names the agents' chart and this install's inventory
#      manager;
#   5. that command, run as it is shown, brings every GPU server: in
#      recommend mode, with no limit changed;
#   6. the site controller reads the simulator and records the supply;
#   7. "helm upgrade" with no values keeps the password, the keys and the
#      tokens, and the agents keep reporting;
#   8. "helm uninstall" of both removes them, and leaves the database's
#      volume and the two kept Secrets.
#
# At the end the namespace is removed and the manifest's agents are put
# back. About 6 minutes. Needs kubectl, curl and helm, and the cluster up
# with its agents (make kind-check, or hack/kind-up.sh agents).
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18096}"
BASE="http://127.0.0.1:${PORT}"
NS="wattplane-install"
RELEASE="wattplane"
# The release and namespace of the console's install command.
AGENT_RELEASE="wattplane-agent"
AGENT_NS="wattplane"
EMAIL="owner@example.com"
PASSWORD="check-install-password"
# From deploy/kind/fleets/l40s.env.
WANT_GPUS=8
WANT_SERVERS=2
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-install l40s
HELM=(helm --kube-context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n "${NS}" exec "${RELEASE}-postgres-0" -- psql -U wattplane -d wattplane)
# What only kind needs: the image hack/kind-up.sh built and loaded, and
# the agents' chart from the repository, since nothing is published.
KIND_VALUES=(--set image.repository=wattplane --set image.tag=dev --set image.pullPolicy=Never
  --set console.agentChart=./deploy/charts/wattplane-node-agent)

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARD_PID=""
SWAPPED=""

cleanup() {
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  "${HELM[@]}" -n "${AGENT_NS}" uninstall "${AGENT_RELEASE}" --wait >/dev/null 2>&1 || true
  "${HELM[@]}" -n "${NS}" uninstall "${RELEASE}" --wait >/dev/null 2>&1 || true
  "${KCTL[@]}" delete namespace "${NS}" --wait >/dev/null 2>&1 || true
  if [[ -n "${SWAPPED}" ]]; then
    "${KCTL[@]}" apply -f deploy/kind/wattplane.yaml -l wattplane.baaz.dev/component=node-agent >/dev/null || true
    "${KCTL[@]}" -n wattplane rollout status daemonset/wattplane-node-agent --timeout 3m >/dev/null || true
  fi
  rm -rf "${WORK}"
}
trap cleanup EXIT

sql() {
  "${PSQL[@]}" -At -c "$1"
}
fail() {
  echo "check-install: FAILED: $1" >&2
  "${KCTL[@]}" -n "${NS}" get pods,pvc -o wide >&2 || true
  for d in inventory-manager controller console; do
    "${KCTL[@]}" -n "${NS}" logs "deployment/${RELEASE}-${d}" --tail 10 >&2 || true
  done
  "${KCTL[@]}" -n "${AGENT_NS}" logs "daemonset/${AGENT_RELEASE}" -c node-agent --tail 10 >&2 || true
  exit 1
}
ready() {
  "${KCTL[@]}" -n "${NS}" rollout status "statefulset/${RELEASE}-postgres" --timeout 4m >/dev/null || fail "Postgres did not become ready"
  for d in inventory-manager sim controller console; do
    "${KCTL[@]}" -n "${NS}" rollout status "deployment/${RELEASE}-${d}" --timeout 4m >/dev/null || fail "${d} did not become ready"
  done
}
forward() {
  curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && return 0
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  "${KCTL[@]}" -n "${NS}" port-forward "service/${RELEASE}-console" "${PORT}:8090" >"${WORK}/forward.log" 2>&1 &
  FORWARD_PID=$!
  for _ in $(seq 1 30); do
    curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && return 0
    sleep 1
  done
  fail "the console does not answer /healthz through the forwarded port"
}
status() {
  local method="$1" path="$2"
  shift 2
  forward
  curl -sS -o "${WORK}/body" -w '%{http_code}' -b "${JAR}" -c "${JAR}" -X "${method}" "$@" "${BASE}${path}"
}
token() {
  grep -o 'name="token" value="[^"]*"' "${WORK}/body" | head -n 1 | sed 's/.*value="//; s/"$//'
}
command() {
  sed -n '/<pre id="install-command"/,/<\/pre>/p' "${WORK}/body" \
    | sed 's/<[^>]*>//g; s/&#43;/+/g; s/&lt;/</g; s/&gt;/>/g; s/&#34;/"/g; s/&#39;/'"'"'/g; s/&amp;/\&/g'
}
sign_in() {
  rm -f "${JAR}"
  status GET /sign-in >/dev/null
  status POST /sign-in --data-urlencode "token=$(token)" \
    --data-urlencode "email=${EMAIL}" --data-urlencode "password=$1"
}
# secrets prints every value the chart keeps, to compare across an upgrade.
secrets() {
  "${KCTL[@]}" -n "${NS}" get secret "${RELEASE}-database" "${RELEASE}-budget-token" "${RELEASE}-console" \
    -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.data}{"\n"}{end}'
}
# limits prints every GPU's enforced limit, as the agents report it.
limits() {
  sql "SELECT n.name, g.gpu_index, g.enforced_limit_mw FROM gpus g JOIN nodes n ON n.id = g.node_id
    WHERE g.removed_at IS NULL ORDER BY 1, 2"
}

echo "== Check: both charts pass helm lint and are packaged"
hack/chart.sh >/dev/null || fail "hack/chart.sh"
echo "check-install: OK: make chart"

echo "== Check: the chart installs with nothing but the console's account"
"${KCTL[@]}" delete namespace "${NS}" --wait >/dev/null 2>&1 || true
"${HELM[@]}" install "${RELEASE}" deploy/charts/wattplane-server --namespace "${NS}" --create-namespace \
  --set "console.email=${EMAIL}" --set "console.password=${PASSWORD}" "${KIND_VALUES[@]}" >/dev/null \
  || fail "helm install"
ready
[[ "$("${KCTL[@]}" -n "${NS}" get pvc "data-${RELEASE}-postgres-0" -o jsonpath='{.status.phase}')" == "Bound" ]] \
  || fail "the database has no bound volume"
echo "check-install: OK: Postgres, the inventory manager, the simulator, the site controller and the console are ready"

echo "== Check: no ConfigMap holds a secret, and there is no site"
SECRET_VALUES=$("${KCTL[@]}" -n "${NS}" get secret "${RELEASE}-database" "${RELEASE}-budget-token" "${RELEASE}-console" \
  -o go-template='{{range .items}}{{range $k, $v := .data}}{{$v | base64decode}}{{"\n"}}{{end}}{{end}}')
MAPS=$("${KCTL[@]}" -n "${NS}" get configmap -l app.kubernetes.io/instance="${RELEASE}" -o yaml)
while IFS= read -r value; do
  [[ -z "${value}" ]] && continue
  ! grep -qF -- "${value}" <<<"${MAPS}" || fail "a ConfigMap holds a value of a Secret"
done <<<"${SECRET_VALUES}"
! grep -qF -- "${PASSWORD}" <<<"${SECRET_VALUES}" || fail "a Secret holds the password itself, want only its hash"
grep -q 'seed_demo_sites: false' <<<"${MAPS}" || fail "the console's config file does not turn seed_demo_sites off"
! grep -q 'simulate_power' <<<"${MAPS}" || fail "a config file of this chart names simulate_power"
[[ "$(sql "SELECT count(*) FROM sites")" == "0" ]] || fail "the console made a site at its start"
echo "check-install: OK: the account, the keys and the tokens are only in Secrets"

echo "== Check: the console signs in, and its install command is right for this cluster"
code=$(sign_in "${PASSWORD}")
[[ "${code}" == "303" ]] || fail "sign-in: status ${code}, want 303"
code=$(sign_in "not-the-password")
[[ "${code}" != "303" ]] || fail "sign-in with another password was taken"
sign_in "${PASSWORD}" >/dev/null
# A new installation has no site, and the pages of a site need one.
for _ in $(seq 1 30); do
  status GET /sites/new >/dev/null
  code=$(status POST /sites/new --data-urlencode "token=$(token)" --data-urlencode "name=First site" \
    --data-urlencode "place=solar_battery" --data-urlencode "pv=6" --data-urlencode "inverter=5" \
    --data-urlencode "battery=20" --data-urlencode "reserve=15")
  [[ "${code}" == "303" ]] && break
  sleep 2
done
[[ "${code}" == "303" ]] || fail "POST /sites/new: status ${code}, want 303"
[[ "$(sql "SELECT count(*) FROM sites")" == "1" ]] || fail "the new site is not stored"
# The console may still be finding the inventory manager, which started
# after it.
for _ in $(seq 1 30); do
  code=$(status GET /gpus/add)
  [[ "${code}" == "200" ]] || fail "GET /gpus/add: status ${code}, want 200"
  command >"${WORK}/command"
  [[ -s "${WORK}/command" ]] && break
  sleep 2
done
[[ -s "${WORK}/command" ]] || fail "Add your GPU servers shows no install command"
echo "-- the command:"
cat "${WORK}/command"
grep -qF -- "--set inventory.address=${RELEASE}-inventory-manager.${NS}:9090" "${WORK}/command" \
  || fail "the command does not name this install's inventory manager"
grep -qF -- "./deploy/charts/wattplane-node-agent" "${WORK}/command" || fail "the command does not name the agents' chart"
echo "check-install: OK: the command names the chart and ${RELEASE}-inventory-manager.${NS}:9090"

echo "== Check: the command brings every GPU server, in recommend mode"
SWAPPED="yes"
"${HELM[@]}" -n "${AGENT_NS}" uninstall "${AGENT_RELEASE}" --wait >/dev/null 2>&1 || true
"${KCTL[@]}" -n wattplane delete daemonset wattplane-node-agent --wait --ignore-not-found >/dev/null
"${KCTL[@]}" -n wattplane wait --for=delete pod -l app=wattplane-node-agent --timeout 2m >/dev/null || true
# The command as shown, with what only kind needs: nvml-mock in place of
# the driver, simulated power, the mock BMC. The limit mode is the chart's
# own, recommend, as on a real cluster.
eval "$(tr '\n' ' ' <"${WORK}/command" | sed 's/\\ / /g')" \
  --kube-context "kind-${CLUSTER}" -f deploy/kind/node-agent-values.yaml \
  --set config.limit_mode=recommend --wait --timeout 3m >/dev/null \
  || fail "the install command failed"
got=""
for _ in $(seq 1 60); do
  got=$(sql "SELECT count(*) FROM gpus WHERE removed_at IS NULL AND sampled_at > now() - interval '10 seconds'")
  [[ "${got}" == "${WANT_GPUS}" ]] && break
  sleep 2
done
[[ "${got}" == "${WANT_GPUS}" ]] || fail "${got} GPUs report, want ${WANT_GPUS}"
[[ "$(sql "SELECT count(*) FROM nodes WHERE limit_mode = 1 AND can_set_limits")" == "${WANT_SERVERS}" ]] \
  || fail "not every server is in recommend mode and able to set limits: $(sql "SELECT name, limit_mode, can_set_limits FROM nodes")"
before=$(limits)
sleep 20
[[ "$(limits)" == "${before}" ]] || fail "a limit changed in recommend mode"
echo "check-install: OK: ${WANT_GPUS} GPUs on ${WANT_SERVERS} servers report, and no limit changed in 20 seconds"

echo "== Check: the site controller reads the simulator"
# The whole log is read before it is searched: grep -q stops reading at
# the first match, and kubectl then fails on a closed pipe.
controller_log=$("${KCTL[@]}" -n "${NS}" logs "deployment/${RELEASE}-controller") || fail "the site controller's log cannot be read"
grep -q "inverters=${RELEASE}-sim.${NS}:5020" <<<"${controller_log}" \
  || fail "the site controller does not read the chart's simulator"
first=$(sql "SELECT count(*) FROM supply_readings")
sleep 8
second=$(sql "SELECT count(*) FROM supply_readings")
(( second > first )) || fail "the site controller records no supply reading (${first}, then ${second})"
echo "check-install: OK: supply readings ${first}, then ${second}"

echo "== Check: helm upgrade with no values keeps the password, the keys and the tokens"
kept=$(secrets)
command >/dev/null
"${HELM[@]}" -n "${NS}" upgrade "${RELEASE}" deploy/charts/wattplane-server "${KIND_VALUES[@]}" >/dev/null || fail "helm upgrade"
ready
[[ "$(secrets)" == "${kept}" ]] || fail "helm upgrade changed a Secret"
# The console restarted, since the values of its account changed: the
# forwarded port leads to a pod that is gone.
[[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
FORWARD_PID=""
code=$(sign_in "${PASSWORD}")
[[ "${code}" == "303" ]] || fail "sign-in after the upgrade: status ${code}, want 303"
status GET /gpus/add >/dev/null
diff <(command) "${WORK}/command" >/dev/null || fail "the install command changed with the upgrade"
got=$(sql "SELECT count(*) FROM nodes WHERE last_seen_at > now() - interval '10 seconds'")
[[ "${got}" == "${WANT_SERVERS}" ]] || fail "${got} servers report after the upgrade, want ${WANT_SERVERS}"
echo "check-install: OK: same Secrets, same sign-in, same command, ${WANT_SERVERS} servers reporting"

echo "== Check: helm uninstall removes both, and leaves the database's volume and the kept Secrets"
"${HELM[@]}" -n "${AGENT_NS}" uninstall "${AGENT_RELEASE}" --wait --timeout 3m >/dev/null || fail "helm uninstall of the agents"
"${HELM[@]}" -n "${NS}" uninstall "${RELEASE}" --wait --timeout 3m >/dev/null || fail "helm uninstall"
[[ -z "$("${KCTL[@]}" -n "${NS}" get deployment,statefulset,configmap -l app.kubernetes.io/instance="${RELEASE}" -o name)" ]] \
  || fail "helm uninstall left workloads or config files"
"${KCTL[@]}" -n "${NS}" get pvc "data-${RELEASE}-postgres-0" >/dev/null || fail "the database's volume is gone"
"${KCTL[@]}" -n "${NS}" get secret "${RELEASE}-database" "${RELEASE}-console" >/dev/null || fail "a kept Secret is gone"
echo "check-install: OK: the volume, ${RELEASE}-database and ${RELEASE}-console stay"

echo "check-install: OK"
