#!/usr/bin/env bash
# Three real sites on one WattPlane, beside the simulated side, on the
# cluster made by hack/kind-up.sh: the wattplane-server chart in a
# namespace of its own, and four GPU servers set apart by the node label
# that Add GPU servers names for a cluster that sites share. The agents'
# chart is installed once for each real site, with the command of that
# site's own page (its token and its node selector), and once more for
# the simulated side.
#
#   Site A  "Solar yard", Solar + battery, read through an evcc that the
#           check starts on evcc's demo devices, as check 7 of
#           hack/demo/check-live.sh does
#   Site B  "Lab rack", a rack with a typed limit
#   Site C  "Expo hall", a venue, which gets an external cap
#
# It needs four GPU servers: one for each real site and one left on the
# simulated side. The h100 fleet has four as it comes (make kind-up).
# The l40s fleet has two: bring it up with make kind-up FLEET=l40s
# SERVERS=4.
#
# The real sites' agents start in recommend mode and with the test-only
# key config.test_report_real_power: they then say their GPU power is
# real, and nothing else about them changes. Never set that key on a
# real server.
#
#   1  the three sites are made in the console and each gets its server.
#      Limits are set on all three: every site's limits are for its own
#      GPUs alone. wattplane-ctl lists the sites, and with --site shows
#      one site's settings and GPUs
#   2  A's evcc is stopped: A's GPUs reach their safe limit, with the
#      reason, and the limits of B and C are as they were. evcc comes
#      back and so do A's limits
#   3  C is capped with C's cap token: only C's GPUs are lowered
#   4  limits are stopped on B and B is deleted: A and C run on, and B's
#      agents are refused
#   5  a replay on the simulated side runs to its end while A and C are
#      live. Its limits are for the simulated side's GPUs alone, and no
#      limit of A or C changes because of it
#
# At the end the namespace is removed and the manifest's agents are put
# back. The all-busy sample pods are left on the GPUs, as make
# console-replay leaves them. About 12 minutes. Needs kubectl, helm, curl
# and go, the cluster up with its agents (make kind-check, or
# hack/kind-up.sh agents), and evcc's image on the nodes: they pull it,
# or have it loaded with kind load docker-image.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18099}"
BASE="http://127.0.0.1:${PORT}"
STATUS_PORT=$((PORT + 100))
GRPC_PORT=$((PORT + 200))
NS="wattplane-three"
RELEASE="wattplane"
AGENT_NS="wattplane"
EMAIL="owner@example.com"
PASSWORD="demo-sites-password"
FIRST_SITE="First site"
SOLAR_SITE="Solar yard"
RACK_SITE="Lab rack"
VENUE_SITE="Expo hall"
# The label the page of a cluster that sites share names.
SITE_LABEL="wattplane-site"
# evcc as the check starts it: the release WattPlane is checked against.
EVCC_IMAGE="${EVCC_IMAGE:-evcc/evcc:0.321.1}"
EVCC_INTERVAL=5
# The site controller's supply_stale_after, in seconds, as the chart has it.
STALE_AFTER=15
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet demo-sites any
((SERVERS >= 4)) || {
  echo "demo-sites: the ${FLEET} fleet is up with ${SERVERS} GPU servers, and three real sites beside the simulated side need four." >&2
  echo "demo-sites: run make kind-down, then make kind-up FLEET=${FLEET} SERVERS=4" >&2
  exit 1
}
# One GPU server for each site: what it draws at its lowest, at full
# power, and halfway between the two.
ONE_GPUS="${GPUS_PER_SERVER}"
ONE_LOWEST_W=$((NODE_BASE_W + ONE_GPUS * GPU_MIN_W))
ONE_FULL_W=$((NODE_BASE_W + ONE_GPUS * GPU_MAX_W))
MID_W=$(((ONE_LOWEST_W + ONE_FULL_W) / 2 / 100 * 100))
MID_KW=$(awk "BEGIN {printf \"%g\", ${MID_W} / 1000}")
# A: an inverter that gives halfway, so the plan lowers GPUs, under a sun
# of one and a half times full power with the battery taking a quarter.
EVCC_PV_W=$(((ONE_FULL_W * 3 / 2 + 99) / 100 * 100))
EVCC_BATTERY_W=$(((ONE_FULL_W / 4 + 99) / 100 * 100))
EVCC_SOC=64
EVCC_KWH=32
# B: a rack of halfway. C: a breaker that gives full power and more, and
# a cap of halfway.
VENUE_AMPS=$((10 * ((ONE_FULL_W + 500 + 2299) / 2300)))
VENUE_KW=$(awk "BEGIN {printf \"%g\", ${VENUE_AMPS} * 230 / 1000}")
CAP_W="${MID_W}"
SITE_ZONE="Etc/GMT-2"
# The simulated side's clock, as the kind manifest has it: the recorded
# days are Australian, and their night times are stored on this clock.
SIDE_ZONE="Australia/Brisbane"
EVCC_ADDR="http://evcc.${NS}:7070"
HELM=(helm --kube-context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n "${NS}" exec "${RELEASE}-postgres-0" -- psql -U wattplane -d wattplane)
KIND_VALUES=(--set image.repository=wattplane --set image.tag=dev --set image.pullPolicy=Never
  --set console.agentChart=./deploy/charts/wattplane-node-agent)
CTL=(go run ./cmd/wattplane-ctl -inventory "127.0.0.1:${GRPC_PORT}")
SAFE="CASE WHEN g.safe_limit_mw > 0 THEN g.safe_limit_mw ELSE g.min_limit_mw END"

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARDS=()
RELEASES=()
LABELLED=()
SWAPPED=""

cleanup() {
  local pid r node
  for pid in "${FORWARDS[@]}"; do
    kill "${pid}" 2>/dev/null || true
  done
  for r in "${RELEASES[@]}"; do
    "${HELM[@]}" -n "${AGENT_NS}" uninstall "${r}" --wait >/dev/null 2>&1 || true
  done
  for node in "${LABELLED[@]}"; do
    "${KCTL[@]}" label node "${node}" "${SITE_LABEL}-" >/dev/null 2>&1 || true
  done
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
show_gpus() {
  "${PSQL[@]}" -c \
    "SELECT n.site_id, n.name AS node, n.limit_mode, n.simulated_power, g.gpu_index, g.default_limit_mw, g.desired_limit_mw, g.enforced_limit_mw, n.left_at IS NOT NULL AS left
       FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 2, 5"
}
fail() {
  echo "demo-sites: FAILED: $1" >&2
  "${KCTL[@]}" -n "${NS}" get pods -o wide >&2 || true
  "${KCTL[@]}" -n "${AGENT_NS}" get pods -o wide >&2 || true
  show_gpus >&2 || true
  "${PSQL[@]}" -c "SELECT id, real, open FROM sites ORDER BY 1" >&2 || true
  "${PSQL[@]}" -c "SELECT site_id, key, value FROM site_settings ORDER BY 1, 2" >&2 || true
  for d in inventory-manager controller console; do
    "${KCTL[@]}" -n "${NS}" logs "deployment/${RELEASE}-${d}" --tail 10 >&2 || true
  done
  exit 1
}
ok() {
  echo "demo-sites: OK: $1"
}
forward() {
  "${KCTL[@]}" -n "${NS}" port-forward "service/${RELEASE}-$1" "$2:$3" >"${WORK}/forward-$1.log" 2>&1 &
  FORWARDS+=($!)
}
status() {
  local method="$1" path="$2"
  shift 2
  curl -sS -o "${WORK}/body" -D "${WORK}/headers" -w '%{http_code}' -b "${JAR}" -c "${JAR}" -X "${method}" "$@" "${BASE}${path}"
}
location() {
  tr -d '\r' <"${WORK}/headers" | awk 'tolower($1) == "location:" {print $2}'
}
token() {
  grep -o 'name="token" value="[^"]*"' "${WORK}/body" | head -n 1 | sed 's/.*value="//; s/"$//'
}
form_token() {
  status GET /settings >/dev/null
  token
}
text() {
  sed "s/<[^>]*>/ /g; s/&#39;/'/g; s/&#43;/+/g; s/&amp;/\&/g" "${WORK}/body" | tr -s ' \n\r\t' ' '
}
says() {
  text | grep -qF "$1"
}
# command_of ID prints the command of the <pre> with that id on the page.
command_of() {
  awk -v start="<pre id=\"$1\"" 'index($0, start) {on = 1} on {print} on && /<\/pre>/ {exit}' "${WORK}/body" \
    | sed 's/<[^>]*>//g; s/&#43;/+/g; s/&lt;/</g; s/&gt;/>/g; s/&#34;/"/g; s/&#39;/'"'"'/g; s/&amp;/\&/g; 1s/^ *//'
}
# expect WHAT WANT CONDITION waits until WANT GPUs have a fresh sample
# that meets the SQL CONDITION on gpus g joined with nodes n.
expect() {
  local what="$1" want="$2" condition="$3" got=0
  for _ in $(seq 1 90); do
    got=$(sql "SELECT count(*) FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL AND n.left_at IS NULL
      AND g.sampled_at > now() - interval '10 seconds' AND (${condition})" 2>/dev/null || echo 0)
    [[ "${got}" == "${want}" ]] && break
    sleep 2
  done
  [[ "${got}" == "${want}" ]] || fail "${what}: true of ${got} GPUs, want ${want}"
  ok "${what}"
}
# make_site NAME FIELD... makes a real site from New site and prints its
# id: New site leads to the site's own Add GPU servers.
make_site() {
  local name="$1" code id
  shift
  status GET /sites/new >/dev/null
  code=$(status POST /sites/new --data-urlencode "token=$(token)" --data-urlencode "source=live" \
    --data-urlencode "name=${name}" --data-urlencode "time_zone=${SITE_ZONE}" "$@")
  id=$(sql "SELECT max(id) FROM sites WHERE real")
  [[ "${code}" == 303 && -n "${id}" && "$(location)" == "/sites/${id}/gpus/add" ]] \
    || fail "Create \"${name}\": status ${code} to \"$(location)\", want 303 to its Add GPU servers: $(text | cut -c1-400)"
  echo "${id}"
}
# servers_for ID SLUG NODE... gives the real site ID the GPU servers
# NODE..., with the two commands its Add GPU servers page shows for a
# cluster that sites share: the label, and the agents' chart under a
# release of the site's own.
servers_for() {
  local id="$1" slug="$2" code label install release node
  shift 2
  code=$(status GET "/sites/${id}/gpus/add?cluster=shared")
  [[ "${code}" == 200 ]] || fail "GET /sites/${id}/gpus/add?cluster=shared: status ${code}, want 200"
  label=$(command_of label-command)
  install=$(command_of install-command)
  release="wattplane-agent-${slug}"
  [[ "${label}" == "kubectl label node <server> <server> ${SITE_LABEL}=${slug}" ]] \
    || fail "the label command of site ${id} is \"${label}\", want the label ${SITE_LABEL}=${slug}"
  grep -q "helm install ${release} " <<<"${install}" && grep -q -- "--set nodeSelector.${SITE_LABEL}=${slug}" <<<"${install}" \
    && grep -q -- "--set site.token=" <<<"${install}" \
    || fail "the install command of site ${id} has no release ${release}, node selector ${SITE_LABEL}=${slug} or token: ${install}"
  echo "${install}" >"${WORK}/command-${id}"
  for node in "$@"; do
    "${KCTL[@]}" label node "${node}" "${SITE_LABEL}=${slug}" --overwrite >/dev/null || fail "label ${node}"
    LABELLED+=("${node}")
  done
  RELEASES+=("${release}")
  eval "$(tr '\n' ' ' <"${WORK}/command-${id}" | sed 's/\\ / /g')" \
    --kube-context "kind-${CLUSTER}" -f deploy/kind/node-agent-values.yaml \
    --set config.limit_mode=recommend --set config.test_report_real_power=true --wait --timeout 3m >/dev/null \
    || fail "the install command of site ${id} failed"
}
# wanted_of ID prints the limits wanted for the GPUs of the site ID, in
# order.
wanted_of() {
  sql "SELECT string_agg(COALESCE(g.desired_limit_mw, g.default_limit_mw)::text, ' ' ORDER BY n.name, g.gpu_index)
    FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL AND n.left_at IS NULL AND n.site_id = $1"
}
# enforcing WHAT ID NODE waits until every GPU of the site ID, on its
# server NODE, enforces the limit the plan gives it.
enforcing() {
  expect "$1" "${ONE_GPUS}" "n.site_id = $2 AND n.name = '$3' AND n.limit_mode = 2 AND g.enforced_limit_mw = COALESCE(g.desired_limit_mw, g.default_limit_mw)"
}
# set_limits ID NAME presses Set limits on the site's own page.
set_limits() {
  local code
  code=$(status GET "/sites/$1/gpus/set-limits")
  [[ "${code}" == 200 ]] && says "Set limits on $2's ${ONE_GPUS} GPUs" || fail "Set limits of \"$2\": status ${code}: $(text | sed 's/.*Sign out//' | cut -c1-400)"
  code=$(status POST "/sites/$1/gpus/set-limits" --data-urlencode "token=$(token)")
  [[ "${code}" == 303 && "$(location)" == "/sites/$1/gpus" ]] || fail "Set limits on \"$2\": status ${code} to \"$(location)\", want 303 to /sites/$1/gpus"
}
# site_status ID PATTERN waits until GET /status?site=ID of the site
# controller has PATTERN, and leaves the answer in ${WORK}/status.
site_status() {
  for _ in $(seq 1 90); do
    curl -fsS "http://127.0.0.1:${STATUS_PORT}/status?site=$1" >"${WORK}/status" 2>/dev/null || true
    grep -q "$2" "${WORK}/status" && return 0
    sleep 1
  done
  fail "GET /status?site=$1 has no $2: $(grep -o '"source":"[a-z]*"\|"last_read_error":"[^"]*"\|"evcc":{[^}]*}' "${WORK}/status" | tr '\n' ' ')"
}
# lowered_under ID WATTS waits until the limits wanted for the GPUs of
# the site ID, with its server, are under WATTS with a GPU below its
# default. It sets planned, in mW, and lowered.
lowered_under() {
  planned=0 lowered=0
  for _ in $(seq 1 30); do
    read -r planned lowered < <("${PSQL[@]}" -AtF' ' -c \
      "SELECT coalesce(sum(COALESCE(g.desired_limit_mw, g.default_limit_mw)), 0), count(*) FILTER (WHERE g.desired_limit_mw < g.default_limit_mw) FROM gpus g JOIN nodes n ON n.id = g.node_id
        WHERE g.removed_at IS NULL AND n.left_at IS NULL AND n.site_id = $1")
    ((planned > 0 && planned + NODE_BASE_W * 1000 <= $2 * 1000 && lowered > 0)) && return 0
    sleep 2
  done
  fail "the limits of site $1 (${planned} mW) with its server (${NODE_BASE_W} W) are not under $2 W with a GPU lowered (${lowered})"
}
# foreign_limits counts the limits stored by one site's loop for a GPU on
# a server of another.
foreign_limits() {
  sql "SELECT count(*) FROM decisions d JOIN gpus g ON g.uuid = d.gpu_uuid JOIN nodes n ON n.id = g.node_id WHERE d.site_id <> n.site_id AND n.left_at IS NULL"
}

for tool in kubectl helm curl go; do
  command -v "${tool}" >/dev/null || { echo "demo-sites: ${tool} is not installed" >&2; exit 1; }
done
"${KCTL[@]}" -n wattplane get deployment/wattplane-console >/dev/null 2>&1 \
  || { echo "demo-sites: the cluster is not up: run make kind-up first" >&2; exit 1; }
mapfile -t NODES < <("${KCTL[@]}" get nodes -l nvidia.com/gpu.deploy.dcgm-exporter=true -o name | sed 's|^node/||' | sort)
((${#NODES[@]} == SERVERS)) || { echo "demo-sites: the cluster has ${#NODES[@]} GPU servers, and the fleet's file says ${SERVERS}" >&2; exit 1; }
SOLAR_NODE="${NODES[0]}" RACK_NODE="${NODES[1]}" VENUE_NODE="${NODES[2]}"
SIDE_NODES=("${NODES[@]:3}")
SIDE_GPUS=$((${#SIDE_NODES[@]} * ONE_GPUS))

echo "== The workloads: one pod on each GPU, all busy, so that a replay has work to slow down"
hack/demo/usage.sh busy >/dev/null
"${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 3m >/dev/null \
  || { echo "demo-sites: the demo pods are not all running" >&2; exit 1; }

echo "== The chart in a namespace of its own, evcc on its demo devices, and a simulated site"
"${KCTL[@]}" delete namespace "${NS}" --wait >/dev/null 2>&1 || true
"${HELM[@]}" install "${RELEASE}" deploy/charts/wattplane-server --namespace "${NS}" --create-namespace \
  --set "console.email=${EMAIL}" --set "console.password=${PASSWORD}" --set "evcc.url=${EVCC_ADDR}" \
  --set "controller.config.site.time_zone=${SIDE_ZONE}" "${KIND_VALUES[@]}" >/dev/null \
  || fail "helm install"
"${KCTL[@]}" -n "${NS}" create configmap evcc-demo --from-file=evcc.yaml=/dev/stdin >/dev/null <<EOF || fail "the config of evcc"
network:
  port: 7070
interval: ${EVCC_INTERVAL}s
meters:
  - name: solar
    type: template
    template: demo-meter
    usage: pv
    power: ${EVCC_PV_W}
  - name: battery
    type: template
    template: demo-battery
    usage: battery
    power: -${EVCC_BATTERY_W}
    soc: ${EVCC_SOC}
    capacity: ${EVCC_KWH}
site:
  title: ${SOLAR_SITE}
  meters:
    pv:
      - solar
    battery:
      - battery
EOF
"${KCTL[@]}" -n "${NS}" apply -f - >/dev/null <<EOF || fail "start evcc"
apiVersion: apps/v1
kind: Deployment
metadata:
  name: evcc-demo
spec:
  replicas: 1
  selector:
    matchLabels: {app: evcc}
  template:
    metadata:
      labels: {app: evcc}
    spec:
      containers:
        - name: evcc
          image: ${EVCC_IMAGE}
          imagePullPolicy: IfNotPresent
          command: [evcc, -c, /etc/evcc/evcc.yaml, --database, /tmp/evcc.db]
          ports:
            - {name: http, containerPort: 7070}
          readinessProbe:
            httpGet: {path: /api/state, port: http}
            periodSeconds: 2
          volumeMounts:
            - {name: config, mountPath: /etc/evcc}
      volumes:
        - name: config
          configMap: {name: evcc-demo}
EOF
"${KCTL[@]}" -n "${NS}" create service clusterip evcc --tcp=7070:7070 >/dev/null || fail "the Service of evcc"
"${KCTL[@]}" -n "${NS}" rollout status "statefulset/${RELEASE}-postgres" --timeout 4m >/dev/null || fail "Postgres did not become ready"
for d in inventory-manager sim controller console; do
  "${KCTL[@]}" -n "${NS}" rollout status "deployment/${RELEASE}-${d}" --timeout 4m >/dev/null || fail "${d} did not become ready"
done
"${KCTL[@]}" -n "${NS}" rollout status deployment/evcc-demo --timeout 4m >/dev/null || fail "evcc did not become ready: do the nodes have ${EVCC_IMAGE}?"
forward console "${PORT}" 8090
forward controller "${STATUS_PORT}" 8080
forward inventory-manager "${GRPC_PORT}" 9090
for _ in $(seq 1 30); do
  curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && break
  sleep 1
done
curl -fsS "${BASE}/healthz" >/dev/null || fail "the console does not answer /healthz through the forwarded port"
status GET /sign-in >/dev/null
code=$(status POST /sign-in --data-urlencode "token=$(token)" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
[[ "${code}" == 303 ]] || fail "sign-in: status ${code}, want 303"
for _ in $(seq 1 30); do
  status GET /sites/new >/dev/null
  code=$(status POST /sites/new --data-urlencode "token=$(token)" --data-urlencode "source=simulation" \
    --data-urlencode "name=${FIRST_SITE}" --data-urlencode "place=solar_battery" --data-urlencode "pv=6" \
    --data-urlencode "inverter=5" --data-urlencode "battery=20" --data-urlencode "reserve=15")
  [[ "${code}" == 303 ]] && break
  sleep 2
done
[[ "${code}" == 303 && "$(location)" == /replay ]] || fail "Create a simulated site: status ${code} to \"$(location)\", want 303 to /replay"
# The manifest's agents make way for the sites' own.
SWAPPED="yes"
"${KCTL[@]}" -n wattplane delete daemonset wattplane-node-agent --wait --ignore-not-found >/dev/null
"${KCTL[@]}" -n wattplane wait --for=delete pod -l app=wattplane-node-agent --timeout 2m >/dev/null || true

echo "== Check 1: three real sites, each with a GPU server of its own, and limits set on each"
SOLAR_ID=$(make_site "${SOLAR_SITE}" --data-urlencode "place=solar_battery" --data-urlencode "live_inverter=${MID_KW}" \
  --data-urlencode "battery_power=${MID_KW}" --data-urlencode "live_reserve=10" --data-urlencode "evcc_url=${EVCC_ADDR}")
RACK_ID=$(make_site "${RACK_SITE}" --data-urlencode "place=rack" --data-urlencode "rack_kw=${MID_KW}")
VENUE_ID=$(make_site "${VENUE_SITE}" --data-urlencode "place=venue" --data-urlencode "amps=${VENUE_AMPS}" \
  --data-urlencode "volts=230" --data-urlencode "share=100")
servers_for "${SOLAR_ID}" solar-yard "${SOLAR_NODE}"
servers_for "${RACK_ID}" lab-rack "${RACK_NODE}"
servers_for "${VENUE_ID}" expo-hall "${VENUE_NODE}"
# The simulated side: the agents' chart once more, with the command of
# its own page and the label of the servers left to it.
for node in "${SIDE_NODES[@]}"; do
  "${KCTL[@]}" label node "${node}" "${SITE_LABEL}=simulated" --overwrite >/dev/null || fail "label ${node}"
  LABELLED+=("${node}")
done
code=$(status GET /gpus/add)
[[ "${code}" == 200 ]] || fail "GET /gpus/add: status ${code}, want 200"
command_of install-command >"${WORK}/command-side"
[[ -s "${WORK}/command-side" ]] || fail "the simulated side's Add GPU servers shows no install command"
RELEASES+=("wattplane-agent")
eval "$(tr '\n' ' ' <"${WORK}/command-side" | sed 's/\\ / /g')" \
  --kube-context "kind-${CLUSTER}" -f deploy/kind/node-agent-values.yaml \
  --set "nodeSelector.${SITE_LABEL}=simulated" --wait --timeout 3m >/dev/null \
  || fail "the simulated side's install command failed"
for trio in "${SOLAR_ID}|${SOLAR_SITE}|${SOLAR_NODE}" "${RACK_ID}|${RACK_SITE}|${RACK_NODE}" "${VENUE_ID}|${VENUE_SITE}|${VENUE_NODE}"; do
  IFS='|' read -r id name node <<<"${trio}"
  expect "1: the server ${node} reports to \"${name}\": ${ONE_GPUS} GPUs" "${ONE_GPUS}" \
    "n.site_id = ${id} AND n.limit_mode = 1 AND NOT n.simulated_power AND n.name = '${node}'"
done
expect "1: the server(s) ${SIDE_NODES[*]} report to the simulated side, with simulated power" "${SIDE_GPUS}" \
  "n.site_id = 0 AND n.simulated_power AND n.name IN ($(printf "'%s'," "${SIDE_NODES[@]}" | sed 's/,$//'))"
site_status "${SOLAR_ID}" '"evcc":{[^}]*"ok":true'
set_limits "${SOLAR_ID}" "${SOLAR_SITE}"
set_limits "${RACK_ID}" "${RACK_SITE}"
set_limits "${VENUE_ID}" "${VENUE_SITE}"
enforcing "1: every GPU of \"${SOLAR_SITE}\" enforces the limit its plan gives it" "${SOLAR_ID}" "${SOLAR_NODE}"
enforcing "1: every GPU of \"${RACK_SITE}\" enforces the limit its plan gives it" "${RACK_ID}" "${RACK_NODE}"
enforcing "1: every GPU of \"${VENUE_SITE}\" enforces the limit its plan gives it" "${VENUE_ID}" "${VENUE_NODE}"
for pair in "${SOLAR_ID}|${SOLAR_SITE}" "${RACK_ID}|${RACK_SITE}"; do
  IFS='|' read -r id name <<<"${pair}"
  lowered_under "${id}" "${MID_W}"
  echo "demo-sites: \"${name}\": limits of $((planned / 1000)) W in all, under ${MID_W} W with the server's ${NODE_BASE_W} W; ${lowered} GPUs below their default"
done
expect "1: every GPU of \"${VENUE_SITE}\" is at its default limit: the breaker's ${VENUE_KW} kW never holds them back" "${ONE_GPUS}" \
  "n.site_id = ${VENUE_ID} AND g.enforced_limit_mw = g.default_limit_mw"
stored=$(sql "SELECT count(*) FROM decisions")
foreign=$(foreign_limits)
((stored > 0 && foreign == 0)) || fail "of ${stored} limits stored, ${foreign} are for a GPU that is not on a server of the site whose loop gave it"
"${CTL[@]}" sites >"${WORK}/sites.out" 2>"${WORK}/ctl.err" || fail "wattplane-ctl sites: $(tail -n 3 "${WORK}/ctl.err")"
cat "${WORK}/sites.out"
grep -qE "^${RACK_ID} +${RACK_SITE} +rack +real +-site ${RACK_ID}\$" "${WORK}/sites.out" && grep -qE " simulated +none\$" "${WORK}/sites.out" \
  || fail "wattplane-ctl sites does not list \"${RACK_SITE}\" as the real site ${RACK_ID} beside a simulated site"
"${CTL[@]}" --site "${VENUE_ID}" settings >"${WORK}/settings.out" 2>"${WORK}/ctl.err" || fail "wattplane-ctl --site ${VENUE_ID} settings: $(tail -n 3 "${WORK}/ctl.err")"
grep -qE "^site.name +${VENUE_SITE} " "${WORK}/settings.out" || fail "wattplane-ctl --site ${VENUE_ID} settings does not show site.name \"${VENUE_SITE}\": $(grep '^site.name' "${WORK}/settings.out")"
"${CTL[@]}" settings >"${WORK}/settings.out" 2>"${WORK}/ctl.err" || fail "wattplane-ctl settings: $(tail -n 3 "${WORK}/ctl.err")"
grep -qE "^site.name +${FIRST_SITE} " "${WORK}/settings.out" || fail "wattplane-ctl settings with no --site does not show the simulated side's site.name: $(grep '^site.name' "${WORK}/settings.out")"
"${CTL[@]}" --site "${RACK_ID}" gpus >"${WORK}/gpus.out" 2>"${WORK}/ctl.err" || fail "wattplane-ctl --site ${RACK_ID} gpus: $(tail -n 3 "${WORK}/ctl.err")"
# A whole word: one server's name can begin another's.
got=$(grep -cw "${RACK_NODE}" "${WORK}/gpus.out" || true)
others=$(grep -cw "${SOLAR_NODE}\|${VENUE_NODE}\|${SIDE_NODES[0]}" "${WORK}/gpus.out" || true)
[[ "${got}" == "${ONE_GPUS}" && "${others}" == 0 ]] || fail "wattplane-ctl --site ${RACK_ID} gpus lists ${got} GPUs of ${RACK_NODE} and ${others} of other servers, want ${ONE_GPUS} and none"
show_gpus
ok "1: three real sites and the simulated side have a GPU server each, by the command of their own page; ${stored} limits are stored, each for a GPU of the site whose loop gave it; wattplane-ctl lists the sites and with --site shows one site's settings and GPUs"

echo "== Check 2: A's evcc is stopped"
rack_wanted=$(wanted_of "${RACK_ID}") venue_wanted=$(wanted_of "${VENUE_ID}") solar_wanted=$(wanted_of "${SOLAR_ID}")
"${KCTL[@]}" -n "${NS}" scale deployment evcc-demo --replicas 0 >/dev/null || fail "stop evcc"
stopped=$(date +%s)
expect "2: every GPU of \"${SOLAR_SITE}\" is at its safe limit" "${ONE_GPUS}" \
  "n.site_id = ${SOLAR_ID} AND g.enforced_limit_mw = ${SAFE}"
took=$(($(date +%s) - stopped))
site_status "${SOLAR_ID}" '"last_read_error":"evcc_'
reason=$(grep -o '"last_read_error":"[a-z_]*' "${WORK}/status" | sed 's/.*:"//')
status GET "/sites/${SOLAR_ID}/live" >/dev/null
says "Every GPU is at its safe limit." || fail "Live of \"${SOLAR_SITE}\" with evcc stopped: $(text | sed 's/.*Sign out//' | cut -c1-500)"
echo "demo-sites: Live of \"${SOLAR_SITE}\" says: $(text | sed 's/.*Sign out//' | cut -c1-300)"
[[ "$(wanted_of "${RACK_ID}")" == "${rack_wanted}" && "$(wanted_of "${VENUE_ID}")" == "${venue_wanted}" ]] \
  || fail "with A's evcc stopped the limits of B are \"$(wanted_of "${RACK_ID}")\" (were \"${rack_wanted}\") and of C \"$(wanted_of "${VENUE_ID}")\" (were \"${venue_wanted}\")"
enforcing "2: every GPU of \"${RACK_SITE}\" still enforces its plan's limit" "${RACK_ID}" "${RACK_NODE}"
enforcing "2: every GPU of \"${VENUE_SITE}\" still enforces its plan's limit" "${VENUE_ID}" "${VENUE_NODE}"
"${KCTL[@]}" -n "${NS}" scale deployment evcc-demo --replicas 1 >/dev/null || fail "start evcc again"
"${KCTL[@]}" -n "${NS}" rollout status deployment/evcc-demo --timeout 3m >/dev/null || fail "evcc did not come back"
site_status "${SOLAR_ID}" '"evcc":{[^}]*"ok":true'
for _ in $(seq 1 60); do
  [[ "$(wanted_of "${SOLAR_ID}")" == "${solar_wanted}" ]] && break
  sleep 2
done
[[ "$(wanted_of "${SOLAR_ID}")" == "${solar_wanted}" ]] || fail "with evcc back the limits of A are \"$(wanted_of "${SOLAR_ID}")\", and were \"${solar_wanted}\""
enforcing "2: with evcc back every GPU of \"${SOLAR_SITE}\" enforces its plan's limit again" "${SOLAR_ID}" "${SOLAR_NODE}"
ok "2: ${took} s after A's evcc stopped every GPU of \"${SOLAR_SITE}\" was at its safe limit, with the reason ${reason} (supply_stale_after is ${STALE_AFTER} s); the limits of \"${RACK_SITE}\" and \"${VENUE_SITE}\" were as before; with evcc back A's limits are as before"

echo "== Check 3: C is capped with C's cap token"
status GET "/sites/${VENUE_ID}/site" >/dev/null
VENUE_CAP=$(grep -o '<span id="cap-token" hidden>[^<]*' "${WORK}/body" | sed 's/.*>//')
[[ -n "${VENUE_CAP}" ]] || fail "the venue's Site page shows no cap token"
solar_wanted=$(wanted_of "${SOLAR_ID}") rack_wanted=$(wanted_of "${RACK_ID}")
WATTPLANE_BUDGET_TOKEN="${VENUE_CAP}" "${CTL[@]}" budget set "${CAP_W}W" --for 30m --source ems-hall >"${WORK}/cap.out" 2>&1 \
  || fail "wattplane-ctl budget set with the venue's cap token failed: $(grep -v '^#\|warning\|DEPRECATED' "${WORK}/cap.out" | tail -n 3)"
[[ "$(sql "SELECT string_agg(site_id::text, ',') FROM outside_budgets")" == "${VENUE_ID}" ]] \
  || fail "the cap is stored for the sites \"$(sql "SELECT string_agg(site_id::text, ',') FROM outside_budgets")\", want ${VENUE_ID} alone"
lowered_under "${VENUE_ID}" "${CAP_W}"
enforcing "3: every GPU of \"${VENUE_SITE}\" enforces the lower limit" "${VENUE_ID}" "${VENUE_NODE}"
[[ "$(wanted_of "${SOLAR_ID}")" == "${solar_wanted}" && "$(wanted_of "${RACK_ID}")" == "${rack_wanted}" ]] \
  || fail "the cap on C changed the limits of A to \"$(wanted_of "${SOLAR_ID}")\" (were \"${solar_wanted}\") or of B to \"$(wanted_of "${RACK_ID}")\" (were \"${rack_wanted}\")"
status GET "/sites/${VENUE_ID}/live" >/dev/null
says "External cap" && says "from ems-hall" || fail "the venue's Live page does not show the cap: $(text | sed 's/.*Sign out//' | cut -c1-500)"
for id in "${SOLAR_ID}" "${RACK_ID}"; do
  status GET "/sites/${id}/live" >/dev/null
  ! says "External cap" || fail "Live of site ${id} shows the venue's cap"
done
ok "3: the cap of ${CAP_W} W, sent with C's cap token, lowered ${lowered} GPUs of \"${VENUE_SITE}\" to $((planned / 1000)) W in all; the limits of \"${SOLAR_SITE}\" and \"${RACK_SITE}\" are as they were"

echo "== Check 4: limits are stopped on B, and B is deleted"
code=$(status POST "/sites/${RACK_ID}/site/delete" --data-urlencode "token=$(form_token)")
[[ "${code}" == 409 ]] || fail "delete B while its limits are set: status ${code}, want 409"
code=$(status GET "/sites/${RACK_ID}/gpus/stop-limits?choice=default")
[[ "${code}" == 200 ]] && says "Stop setting limits on ${RACK_SITE}'s GPUs" || fail "GET stop-limits of B: status ${code}"
code=$(status POST "/sites/${RACK_ID}/gpus/stop-limits" --data-urlencode "token=$(token)" --data-urlencode "choice=default")
[[ "${code}" == 303 ]] || fail "Stop setting limits on B: status ${code} to \"$(location)\", want 303"
expect "4: every GPU of \"${RACK_SITE}\" is back at its default limit" "${ONE_GPUS}" \
  "n.site_id = ${RACK_ID} AND g.enforced_limit_mw = g.default_limit_mw"
for _ in $(seq 1 60); do
  code=$(status POST "/sites/${RACK_ID}/site/delete" --data-urlencode "token=$(form_token)")
  [[ "${code}" == 303 ]] && break
  sleep 2
done
[[ "${code}" == 303 && "$(location)" == /sites ]] || fail "delete B: status ${code} to \"$(location)\", want 303 to /sites: $(text | sed 's/.*Sign out//' | cut -c1-300)"
solar_wanted=$(wanted_of "${SOLAR_ID}") venue_wanted=$(wanted_of "${VENUE_ID}")
[[ "$(sql "SELECT string_agg(id::text, ',' ORDER BY id) FROM sites WHERE real")" == "${SOLAR_ID},${VENUE_ID}" ]] \
  || fail "after the delete the real sites are \"$(sql "SELECT string_agg(id::text, ',' ORDER BY id) FROM sites WHERE real")\", want ${SOLAR_ID},${VENUE_ID}"
# B's agents: every call of theirs is refused from now on, so no sample
# of their GPUs is fresh, and their log says why.
refused="" fresh=""
for _ in $(seq 1 60); do
  fresh=$(sql "SELECT count(*) FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE n.name = '${RACK_NODE}' AND g.sampled_at > now() - interval '10 seconds'")
  refused=$("${KCTL[@]}" -n "${AGENT_NS}" logs -l app.kubernetes.io/instance=wattplane-agent-lab-rack --tail 20 2>/dev/null | grep -i "unauthenticated\|permission\|token" | tail -n 1 | cut -c1-240 || true)
  [[ "${fresh}" == 0 && -n "${refused}" ]] && break
  sleep 2
done
[[ "${fresh}" == 0 && -n "${refused}" ]] || fail "B's agents are not refused: ${fresh} fresh samples of ${RACK_NODE}, and their log says \"${refused}\""
echo "demo-sites: B's agent says: ${refused}"
enforcing "4: every GPU of \"${SOLAR_SITE}\" enforces its plan's limit" "${SOLAR_ID}" "${SOLAR_NODE}"
enforcing "4: every GPU of \"${VENUE_SITE}\" enforces its plan's limit" "${VENUE_ID}" "${VENUE_NODE}"
[[ "$(wanted_of "${SOLAR_ID}")" == "${solar_wanted}" && "$(wanted_of "${VENUE_ID}")" == "${venue_wanted}" ]] || fail "the limits of A or C changed when B was deleted"
status GET /sites >/dev/null
says "${SOLAR_SITE}" && says "${VENUE_SITE}" && says "${FIRST_SITE}" && ! says "${RACK_SITE}" || fail "Sites after the delete: $(text | sed 's/.*Sign out//' | cut -c1-500)"
ok "4: deleting \"${RACK_SITE}\" is refused while its limits are set; with limits stopped it is deleted, its agents are refused, and \"${SOLAR_SITE}\" and \"${VENUE_SITE}\" run on with their limits"

echo "== Check 5: a replay on the simulated side, while A and C are live"
code=$(status GET /replay)
[[ "${code}" == 200 ]] || fail "GET /replay beside the live sites: status ${code}, want 200"
DAY=$(grep -o 'name="day" value="[^"]*"' "${WORK}/body" | head -n 1 | sed 's/.*value="//; s/"$//')
code=$(status POST /replay/start --data-urlencode "token=$(token)" --data-urlencode "day=${DAY}" --data-urlencode "speed=288")
[[ "${code}" == 303 && "$(location)" == /replay/run ]] || fail "Start replay beside the live sites: status ${code} to \"$(location)\", want 303 to /replay/run: $(text | sed 's/.*Sign out//' | cut -c1-400)"
RUN_ID=$(sql "SELECT id FROM replay_runs ORDER BY id DESC LIMIT 1")
changed=0 seen=0 outcome=running
for _ in $(seq 1 240); do
  outcome=$(sql "SELECT outcome FROM replay_runs WHERE id = ${RUN_ID}")
  [[ "$(wanted_of "${SOLAR_ID}")" == "${solar_wanted}" && "$(wanted_of "${VENUE_ID}")" == "${venue_wanted}" ]] || changed=$((changed + 1))
  seen=$((seen + 1))
  [[ "${outcome}" != running ]] && break
  status GET /replay/run/live >/dev/null
  sleep 3
done
[[ "${outcome}" == finished ]] || fail "the replay ended as \"${outcome}\" ($(sql "SELECT failure FROM replay_runs WHERE id = ${RUN_ID}")), want finished"
((changed == 0)) || fail "the limits wanted for the GPUs of A or C changed ${changed} times of ${seen} during the replay"
read -r run_start run_end < <("${PSQL[@]}" -AtF' ' -c "SELECT extract(epoch FROM started_at), extract(epoch FROM ended_at) FROM replay_runs WHERE id = ${RUN_ID}")
side=$(sql "SELECT count(*) FROM decisions d WHERE d.site_id = 0 AND extract(epoch FROM d.decided_at) BETWEEN ${run_start} AND ${run_end}")
side_wrong=$(sql "SELECT count(*) FROM decisions d JOIN gpus g ON g.uuid = d.gpu_uuid JOIN nodes n ON n.id = g.node_id
  WHERE d.site_id = 0 AND n.site_id <> 0 AND extract(epoch FROM d.decided_at) BETWEEN ${run_start} AND ${run_end}")
((side > 0 && side_wrong == 0)) || fail "during the replay the simulated side stored ${side} limits, ${side_wrong} of them for a GPU that is not its own"
enforcing "5: after the replay every GPU of \"${SOLAR_SITE}\" enforces its plan's limit" "${SOLAR_ID}" "${SOLAR_NODE}"
enforcing "5: after the replay every GPU of \"${VENUE_SITE}\" enforces its plan's limit" "${VENUE_ID}" "${VENUE_NODE}"
ok "5: the replay of ${DAY} ran to its end beside \"${SOLAR_SITE}\" and \"${VENUE_SITE}\": it stored ${side} limits, all for the simulated side's GPUs; the limits wanted for the GPUs of A and C were the same at each of ${seen} looks"

echo "demo-sites: OK"
