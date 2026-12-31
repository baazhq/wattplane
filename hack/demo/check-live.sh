#!/usr/bin/env bash
# Checks a real site (docs/console.md, "A real site") on the cluster made
# by hack/kind-up.sh, the way hack/demo/check-install.sh checks the
# install: the wattplane-server chart in a namespace of its own, and the
# agents' chart installed with the command its console shows: first with
# the install's own token, and again with the site's token each time the
# check has made a real site, since a real site has GPU servers of its
# own. The agents start in recommend mode and with the test-only key
# config.test_report_real_power: they then say their GPU power is real,
# and nothing else about them changes. Never set that key on a real
# server.
#
#   1  a simulated site is made through New site and opens on Replay
#   2  with no replay running, a rack is made as a real site: the console
#      opens its Live page, which shows "Fixed limit" and the rack's
#      power, and /replay and /results lead to /live
#   3  GET /status of the site controller has the source "fixed" and a
#      budget equal to the rack's power
#   4  the first site cannot be opened, no site can be made and no replay
#      starts: the console refuses each. The inventory manager, called
#      directly while the real site is live, opens the first site, makes
#      a site and starts a replay, and the real site keeps its GPU
#      servers and its limits: no GPU server is on the simulated side
#   5  after "Set limits" every GPU has the limit the plan gives it, and
#      deleting the site is refused, by the inventory manager too
#   6  after "Stop setting limits" the site is deleted, and the first
#      site opens again
#   7  the check starts evcc (EVCC_IMAGE, the release the docs name) on
#      evcc's demo devices, with numbers a running site could show, and
#      gives the chart its address (evcc.url) and a link (evcc.link):
#      New site's box says "Connected" and "Open evcc" leads to the link,
#      a real solar site is made, GET /status has the source "evcc" and
#      what evcc said, and Live shows its four figures. The site's clock
#      is put in the hour from 13:00: the battery does not hold the
#      night's energy that "Battery ready by" 16:00 asks for, so the
#      reading's rule is night_saving and Events says "Saving for the
#      night."
#   8  the stopped inverter. For this step evcc reads the chart's
#      simulator through its SunSpec hybrid inverter entry, which gives
#      no size for the battery: Live says "Battery is not set." until the
#      Site page stores one. With limits set, the check stops the
#      simulator: within supply_stale_after plus 30 s Live says "evcc has no reading from the inverter.", and every GPU
#      goes to its safe limit. The simulator is started again, and Events
#      has "Readings are back"
#   9  the chart's own evcc (evcc.enabled=true): clears evcc.url, upgrades
#      with evcc.enabled=true, waits for deployment/<release>-evcc to become
#      ready on GET /api/state, and checks the controller sees url_set true
#      with no solar or battery yet
#
# At the end the namespace is removed and the manifest's agents are put
# back. About 8 minutes. Needs kubectl, helm, curl and go, and the cluster
# up with its agents (make kind-check, or hack/kind-up.sh agents). The
# nodes pull evcc's image, or have it loaded: kind load docker-image.
#
# For any fleet: the numbers come from the fleet's file under
# deploy/kind/fleets, of the cluster that is up.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18097}"
BASE="http://127.0.0.1:${PORT}"
# The forwarded ports of the site controller's /status and of the
# inventory manager's gRPC API.
STATUS_PORT=$((PORT + 100))
GRPC_PORT=$((PORT + 200))
NS="wattplane-live"
RELEASE="wattplane"
# The release and namespace of the console's install command.
AGENT_RELEASE="wattplane-agent"
AGENT_NS="wattplane"
EMAIL="owner@example.com"
PASSWORD="check-live-password"
FIRST_SITE="First site"
REAL_SITE="Lab rack"
SOLAR_SITE="Rooftop"
# evcc as the check starts it: the release WattPlane is checked against,
# refreshing every EVCC_INTERVAL seconds.
EVCC_IMAGE="${EVCC_IMAGE:-evcc/evcc:0.321.1}"
EVCC_INTERVAL=5
# The site controller's supply_stale_after, in seconds, as the chart has it.
STALE_AFTER=15
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-live any
# From the fleet's file: its GPUs, and what the servers draw
# without their GPUs.
BASE_W=$((SERVERS * NODE_BASE_W))
# The real rack: less than the fleet draws at full power, so the plan
# lowers GPUs, and more than it draws at its lowest.
RACK_KW="${CHECK_LIVE_RACK_KW}"
RACK_MW=$((RACK_KW * 1000 * 1000))
((RACK_KW * 1000 < FLEET_FULL_W && RACK_KW * 1000 > FLEET_LOWEST_W)) \
  || { echo "check-live: a rack of ${RACK_KW} kW is not between the fleet's lowest ${FLEET_LOWEST_W} W and its full ${FLEET_FULL_W} W" >&2; exit 1; }
# The real solar site: an inverter and a battery that carry the fleet at
# full power, and in evcc's demo devices the sun at one and a half times
# that, with the battery taking a quarter of it.
SOLAR_KW=$(((FLEET_FULL_W * 12 / 10 + 999) / 1000))
EVCC_PV_W=$(((FLEET_FULL_W * 3 / 2 + 99) / 100 * 100))
EVCC_BATTERY_W=$(((FLEET_FULL_W / 4 + 99) / 100 * 100))
EVCC_SOC=64
# Where "Open evcc" leads in this check: nothing is opened.
EVCC_LINK=http://evcc.example:7070
EVCC_KWH=$((SOLAR_KW * 8))
# The solar site asks for the battery to be ready for the night by 16:00.
# Whether it is depends on the time of day, so the site's clock is put in
# the hour from 13:00, whenever the check runs: a zone of whole hours
# from UTC. (Etc/GMT-3 is three hours ahead of UTC.)
SITE_OFFSET=$((13 - 10#$(date -u +%H)))
if ((SITE_OFFSET >= 0)); then SITE_ZONE="Etc/GMT-${SITE_OFFSET}"; else SITE_ZONE="Etc/GMT+$((-SITE_OFFSET))"; fi
HELM=(helm --kube-context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n "${NS}" exec "${RELEASE}-postgres-0" -- psql -U wattplane -d wattplane)
# What only kind needs: the image hack/kind-up.sh built and loaded, and
# the agents' chart from the repository, since nothing is published.
KIND_VALUES=(--set image.repository=wattplane --set image.tag=dev --set image.pullPolicy=Never
  --set console.agentChart=./deploy/charts/wattplane-node-agent)

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARDS=()
SWAPPED=""

cleanup() {
  local pid
  for pid in "${FORWARDS[@]}"; do
    kill "${pid}" 2>/dev/null || true
  done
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
# stored KEY prints the stored setting of the site the console follows:
# the real site's own, the one made first, or the simulated side's with
# no real site.
stored() {
  sql "SELECT CASE WHEN EXISTS (SELECT 1 FROM sites WHERE real)
         THEN (SELECT value FROM site_settings WHERE key = '$1' AND site_id = (SELECT min(id) FROM sites WHERE real))
         ELSE (SELECT value FROM settings WHERE key = '$1') END"
}
show_gpus() {
  "${PSQL[@]}" -c \
    "SELECT n.name AS node, n.limit_mode, n.simulated_power, g.gpu_index, g.default_limit_mw, g.desired_limit_mw, g.enforced_limit_mw, g.limit_error
       FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 4"
}
fail() {
  echo "check-live: FAILED: $1" >&2
  "${KCTL[@]}" -n "${NS}" get pods -o wide >&2 || true
  show_gpus >&2 || true
  "${PSQL[@]}" -c "SELECT key, value FROM settings ORDER BY 1" >&2 || true
  "${PSQL[@]}" -c "SELECT site_id, key, value FROM site_settings ORDER BY 1, 2" >&2 || true
  for d in inventory-manager controller console; do
    "${KCTL[@]}" -n "${NS}" logs "deployment/${RELEASE}-${d}" --tail 10 >&2 || true
  done
  for d in evcc-demo evcc-sim; do
    "${KCTL[@]}" -n "${NS}" logs "deployment/${d}" --tail 10 2>/dev/null >&2 || true
  done
  curl -fsS "$(status_url)" 2>/dev/null | grep -o '"last_read_error":"[^"]*"\|"evcc":{[^}]*}' >&2 || true
  "${KCTL[@]}" -n "${AGENT_NS}" logs "daemonset/${AGENT_RELEASE}" -c node-agent --tail 10 >&2 || true
  exit 1
}
ok() {
  echo "check-live: OK: $1"
}
ready() {
  "${KCTL[@]}" -n "${NS}" rollout status "statefulset/${RELEASE}-postgres" --timeout 4m >/dev/null || fail "Postgres did not become ready"
  for d in inventory-manager sim controller console; do
    "${KCTL[@]}" -n "${NS}" rollout status "deployment/${RELEASE}-${d}" --timeout 4m >/dev/null || fail "${d} did not become ready"
  done
}
# forward SERVICE LOCAL REMOTE forwards a local port to a service of the
# install.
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
# form_token prints the token of a page with a form on it.
form_token() {
  status GET /site >/dev/null
  token
}
text() {
  sed "s/<[^>]*>/ /g; s/&#39;/'/g; s/&#43;/+/g; s/&amp;/\&/g" "${WORK}/body" | tr -s ' \n\r\t' ' '
}
says() {
  text | grep -qF "$1"
}
install_command() {
  sed -n '/<pre id="install-command"/,/<\/pre>/p' "${WORK}/body" \
    | sed 's/<[^>]*>//g; s/&#43;/+/g; s/&lt;/</g; s/&gt;/>/g; s/&#34;/"/g; s/&#39;/'"'"'/g; s/&amp;/\&/g'
}
# leads PATH WHERE checks that a page leads to another.
leads() {
  local code
  code=$(status GET "$1")
  [[ "${code}" == 303 && "$(location)" == "$2" ]] || fail "GET $1: status ${code} to \"$(location)\", want 303 to $2"
}
# refused CALL... makes a call straight to the inventory manager, and
# checks that it is refused. It prints the inventory manager's words.
refused() {
  local words
  words=$(go run ./hack/demo/livecalls -inventory "127.0.0.1:${GRPC_PORT}" "$@" 2>"${WORK}/livecalls.err") \
    || fail "the inventory manager did not refuse \"$*\": $(grep -v '^#\|warning\|DEPRECATED' "${WORK}/livecalls.err" | tail -n 3)"
  echo "check-live: the inventory manager refuses \"$*\": ${words}"
}
# taken CALL... makes a call straight to the inventory manager, and checks
# that it is taken. It prints what the call made.
taken() {
  go run ./hack/demo/livecalls -inventory "127.0.0.1:${GRPC_PORT}" -taken "$@" 2>"${WORK}/livecalls.err" \
    || fail "the inventory manager did not take \"$*\": $(grep -v '^#\|warning\|DEPRECATED' "${WORK}/livecalls.err" | tail -n 3)"
}
# install_agents puts the node agents on the GPU servers with the command
# the console shows now, in place of the agents that are there. It leaves
# the command in ${WORK}/command.
install_agents() {
  local code
  : >"${WORK}/command"
  for _ in $(seq 1 30); do
    code=$(status GET /gpus/add)
    [[ "${code}" == 200 ]] || fail "GET /gpus/add: status ${code}, want 200"
    install_command >"${WORK}/command"
    [[ -s "${WORK}/command" ]] && break
    sleep 2
  done
  [[ -s "${WORK}/command" ]] || fail "Add your GPU servers shows no install command"
  SWAPPED="yes"
  "${HELM[@]}" -n "${AGENT_NS}" uninstall "${AGENT_RELEASE}" --wait >/dev/null 2>&1 || true
  "${KCTL[@]}" -n wattplane delete daemonset wattplane-node-agent --wait --ignore-not-found >/dev/null
  "${KCTL[@]}" -n wattplane wait --for=delete pod -l app=wattplane-node-agent --timeout 2m >/dev/null || true
  # The command as shown, with what only kind needs, the chart's own
  # recommend mode said out loud, and the test-only key that makes the
  # agents say their power is real.
  eval "$(tr '\n' ' ' <"${WORK}/command" | sed 's/\\ / /g')" \
    --kube-context "kind-${CLUSTER}" -f deploy/kind/node-agent-values.yaml \
    --set config.limit_mode=recommend --set config.test_report_real_power=true --wait --timeout 3m >/dev/null \
    || fail "the install command failed"
}
# install_for_real_site NAME installs the agents again with the command
# the console shows for the real site just made, which carries that
# site's token, and waits until every GPU server reports to that site. A
# server that still reports to the simulated side is refused at first,
# and its agent tries again by itself.
install_for_real_site() {
  local name="$1" before
  before=$(cat "${WORK}/command")
  install_agents
  [[ "$(cat "${WORK}/command")" != "${before}" ]] \
    || fail "the install command for \"${name}\" is the one shown before the site was made: it does not carry the site's token"
  expect_reported "the agents installed with the command of \"${name}\" report to that site: ${WANT_GPUS} GPUs, real power, recommend mode" \
    "n.limit_mode = 1 AND NOT n.simulated_power AND n.can_set_limits AND n.left_at IS NULL AND n.site_id = (SELECT min(id) FROM sites WHERE real)"
  [[ "$(sql "SELECT count(*) FROM nodes WHERE site_id = 0 AND left_at IS NULL")" == 0 ]] \
    || fail "a GPU server is still on the simulated side after the agents were installed for \"${name}\""
}
# real_site_holds prints what the real site has of GPU servers and
# limits: how many servers, how many GPUs, and for how many of them a
# limit is wanted.
real_site_holds() {
  "${PSQL[@]}" -AtF' ' -c "SELECT count(DISTINCT n.id), count(g.uuid), count(g.desired_limit_mw)
    FROM nodes n JOIN gpus g ON g.node_id = n.id AND g.removed_at IS NULL
    WHERE n.left_at IS NULL AND n.site_id = (SELECT min(id) FROM sites WHERE real)"
}
# expect_reported WHAT CONDITION waits until every GPU has a fresh sample
# that meets the SQL CONDITION on gpus g joined with nodes n.
expect_reported() {
  local what="$1" condition="$2" got=0
  for _ in $(seq 1 90); do
    got=$(sql "SELECT count(*) FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL
      AND g.sampled_at > now() - interval '10 seconds' AND (${condition})" 2>/dev/null || echo 0)
    [[ "${got}" == "${WANT_GPUS}" ]] && break
    sleep 2
  done
  [[ "${got}" == "${WANT_GPUS}" ]] || fail "${what}: true of ${got} GPUs, want ${WANT_GPUS}"
  ok "${what}"
}
running_runs() {
  sql "SELECT count(*) FROM replay_runs WHERE outcome = 'running'"
}
# evcc NAME starts evcc as the Deployment NAME on the evcc.yaml read from
# stdin. The Service "evcc" leads to the one labelled feeds=demo first.
evcc() {
  local name="$1"
  "${KCTL[@]}" -n "${NS}" create configmap "${name}" --from-file=evcc.yaml=/dev/stdin >/dev/null || fail "the config of ${name}"
  "${KCTL[@]}" -n "${NS}" apply -f - >/dev/null <<EOF || fail "start ${name}"
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${name}
spec:
  replicas: 1
  selector:
    matchLabels: {app: evcc, feeds: ${name#evcc-}}
  template:
    metadata:
      labels: {app: evcc, feeds: ${name#evcc-}}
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
          configMap: {name: ${name}}
EOF
}
# status_url prints where the site controller's status of the site the
# check looks at is: GET /status?site=ID for the real site, whose loop is
# its own, and GET /status for the simulated side when there is no real
# site, or when STATUS_SIDE is set.
STATUS_SIDE=""
status_url() {
  local id=""
  if [[ -z "${STATUS_SIDE}" ]]; then
    id=$(sql "SELECT min(id) FROM sites WHERE real" 2>/dev/null || true)
  fi
  echo "http://127.0.0.1:${STATUS_PORT}/status${id:+?site=${id}}"
}
# controller_says WHAT PATTERN waits until GET /status of the site
# controller has PATTERN, and leaves the answer in ${WORK}/status.
controller_says() {
  local what="$1" pattern="$2"
  for _ in $(seq 1 60); do
    curl -fsS "$(status_url)" >"${WORK}/status" 2>/dev/null || true
    grep -q "${pattern}" "${WORK}/status" && return 0
    sleep 1
  done
  fail "${what}: GET /status of the site controller has no ${pattern}: $(grep -o '"source":"[a-z]*"\|"stale":[a-z]*\|"last_read_error":"[^"]*"\|"evcc":{[^}]*}' "${WORK}/status" | tr '\n' ' ')"
}
# show_status prints what the last GET /status said of the site's reading.
show_status() {
  grep -o '"source":"[a-z]*"\|"has_supply":[a-z]*\|"stale":[a-z]*\|"last_read_at":"[^"]*"\|"last_read_error":"[^"]*"\|"evcc":{[^}]*}\|"supply":{[^}]*}' "${WORK}/status" \
    | awk '!seen[$0]++' | sed 's/^/  /'
}
# live_says WHAT SECONDS LINE waits until the Live page says LINE.
live_says() {
  local what="$1" seconds="$2" line="$3"
  for _ in $(seq 1 "${seconds}"); do
    [[ "$(status GET /live)" == 200 ]] && says "${line}" && return 0
    sleep 1
  done
  fail "${what}: after ${seconds} s the Live page does not say \"${line}\": $(text | sed 's/.*Sign out//' | cut -c1-600)"
}
# solar_fields are the fields of a real solar site, on New site and on
# the Site page.
solar_fields() {
  printf '%s\n' --data-urlencode "source=live" --data-urlencode "place=solar_battery" --data-urlencode "name=${SOLAR_SITE}" \
    --data-urlencode "live_inverter=${SOLAR_KW}" --data-urlencode "battery_power=${SOLAR_KW}" --data-urlencode "live_reserve=10" \
    --data-urlencode "battery_until=07:30" --data-urlencode "ready_by=16:00"
}

for tool in kubectl helm curl go; do
  command -v "${tool}" >/dev/null || { echo "check-live: ${tool} is not installed" >&2; exit 1; }
done
"${KCTL[@]}" -n wattplane get deployment/wattplane-console >/dev/null 2>&1 \
  || { echo "check-live: the cluster is not up: run make kind-up first" >&2; exit 1; }

echo "== The chart in a namespace of its own, and its agents on real power by the test switch"
"${KCTL[@]}" delete namespace "${NS}" --wait >/dev/null 2>&1 || true
"${HELM[@]}" install "${RELEASE}" deploy/charts/wattplane-server --namespace "${NS}" --create-namespace \
  --set "console.email=${EMAIL}" --set "console.password=${PASSWORD}" \
  --set "controller.config.site.time_zone=${SITE_ZONE}" "${KIND_VALUES[@]}" >/dev/null \
  || fail "helm install"
ready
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

echo "== Check 1: a simulated site is made through New site and opens on Replay"
# The console may still be finding the inventory manager, which started
# after it.
for _ in $(seq 1 30); do
  code=$(status GET /sites/new)
  [[ "${code}" == 200 ]] && says "Simulated or real" && break
  sleep 2
done
says "Simulated or real" && says "Simulated site" && says "Real site" \
  || fail "New site does not ask \"Simulated or real\": status ${code}: $(text | cut -c1-300)"
for _ in $(seq 1 30); do
  status GET /sites/new >/dev/null
  code=$(status POST /sites/new --data-urlencode "token=$(token)" --data-urlencode "source=simulation" \
    --data-urlencode "name=${FIRST_SITE}" --data-urlencode "place=solar_battery" --data-urlencode "pv=6" \
    --data-urlencode "inverter=5" --data-urlencode "battery=20" --data-urlencode "reserve=15")
  [[ "${code}" == 303 ]] && break
  sleep 2
done
[[ "${code}" == 303 && "$(location)" == /replay ]] || fail "Create a simulated site: status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
[[ "$(stored site.source)" == simulation ]] || fail "the simulated site's site.source is \"$(stored site.source)\", want simulation"
FIRST_ID=$(sql "SELECT id FROM sites ORDER BY id LIMIT 1")
[[ -n "${FIRST_ID}" ]] || fail "the new site is not stored"
code=$(status GET /replay)
[[ "${code}" == 200 ]] || fail "GET /replay on the simulated site: status ${code}, want 200"
leads /live /replay
ok "1: \"${FIRST_SITE}\" is stored as a simulation and opens on Replay; it has no Live page"

# The agents, with the command the console shows.
install_agents
expect_reported "${WANT_GPUS} GPUs report real power, in recommend mode, from agents that can set limits" \
  "n.limit_mode = 1 AND NOT n.simulated_power AND n.can_set_limits"
DEFAULT_W=$(sql "SELECT max(default_limit_mw) / 1000 FROM gpus WHERE removed_at IS NULL")

echo "== Check 2: a rack is made as a real site"
[[ "$(running_runs)" == 0 ]] || fail "a replay is running"
status GET /sites/new >/dev/null
code=$(status POST /sites/new --data-urlencode "token=$(token)" --data-urlencode "source=live" \
  --data-urlencode "name=${REAL_SITE}" --data-urlencode "place=rack" --data-urlencode "rack_kw=${RACK_KW}")
[[ "${code}" == 303 && "$(location)" == /live ]] || fail "Create a real site: status ${code} to \"$(location)\", want 303 to /live: $(text | cut -c1-300)"
[[ "$(stored site.source)|$(stored site.place)|$(stored site.connection_limit)" == "live|rack|$((RACK_KW * 1000))" ]] \
  || fail "the real site is stored as \"$(stored site.source)|$(stored site.place)|$(stored site.connection_limit)\", want \"live|rack|$((RACK_KW * 1000))\""
# The real site has GPU servers of its own: the agents again, with the
# command the console shows for it.
install_for_real_site "${REAL_SITE}"
code=$(status GET /live)
[[ "${code}" == 200 ]] || fail "GET /live: status ${code}, want 200"
says "Fixed limit" && says "Rack power" && says "${RACK_KW} kW" \
  || fail "the Live page does not show \"Fixed limit\" and \"Rack power\" of ${RACK_KW} kW: $(text | cut -c1-500)"
grep -q 'data-mode="live"' "${WORK}/body" && says "Live (test switch)" \
  || fail "the Live page does not carry the tag \"Live (test switch)\": $(text | cut -c1-300)"
grep -q 'data-limits="recommend"' "${WORK}/body" && says "Recommend only" \
  || fail "the Live page does not say \"Recommend only\": $(text | cut -c1-500)"
echo "check-live: the Live page says:"
text | sed 's/.*Sign out//' | cut -c1-600 | sed 's/^/  /'
leads / /live
# A new sign-in, of a browser with no session, opens Live too.
curl -sS -o "${WORK}/sign-in" -c "${WORK}/cookies-2" "${BASE}/sign-in"
code=$(curl -sS -o /dev/null -D "${WORK}/headers" -w '%{http_code}' -b "${WORK}/cookies-2" -X POST \
  --data-urlencode "token=$(grep -o 'name="token" value="[^"]*"' "${WORK}/sign-in" | head -n 1 | sed 's/.*value="//; s/"$//')" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}" "${BASE}/sign-in")
[[ "${code}" == 303 && "$(location)" == /live ]] || fail "sign-in with a real site: status ${code} to \"$(location)\", want 303 to /live"
leads /replay /live
leads /results /live
ok "2: \"${REAL_SITE}\" opens on Live, which shows \"Fixed limit\" and \"Rack power\" ${RACK_KW} kW; sign-in, /, /replay and /results lead to /live"

echo "== Check 3: the site controller follows the fixed limit"
got=""
for _ in $(seq 1 30); do
  curl -fsS "$(status_url)" >"${WORK}/status" 2>/dev/null || true
  got=$(grep -o '"source":"[a-z]*"' "${WORK}/status" | head -n 1 || true)
  [[ "${got}" == '"source":"fixed"' ]] && grep -q "\"available_now_mw\":${RACK_MW}[,}]" "${WORK}/status" && break
  sleep 2
done
[[ "${got}" == '"source":"fixed"' ]] || fail "GET /status of the site controller has ${got:-no source}, want \"source\":\"fixed\""
grep -q "\"available_now_mw\":${RACK_MW}[,}]" "${WORK}/status" \
  || fail "GET /status has no supply of ${RACK_MW} mW: $(grep -o '"supply":{[^}]*}' "${WORK}/status" | cut -c1-400)"
budget=""
for _ in $(seq 1 30); do
  budget=$(sql "SELECT budget_mw FROM supply_readings WHERE site_id = (SELECT min(id) FROM sites WHERE real) ORDER BY id DESC LIMIT 1")
  [[ "${budget}" == "${RACK_MW}" ]] && break
  sleep 2
done
[[ "${budget}" == "${RACK_MW}" ]] || fail "the newest supply reading has a budget of ${budget:-none} mW, want ${RACK_MW}"
ok "3: GET /status has \"source\":\"fixed\" and ${RACK_MW} mW available, and the newest reading's budget is ${RACK_MW} mW"

echo "== Check 4: the console keeps the first site closed, makes no site and starts no replay; the inventory manager, called directly, does each beside the real site"
sites_before=$(sql "SELECT count(*) FROM sites")
holds_before=$(real_site_holds)
read -r servers gpus limits <<<"${holds_before}"
[[ "${gpus}" == "${WANT_GPUS}" && "${servers}" -gt 0 ]] || fail "before check 4 the real site has ${servers} GPU servers and ${gpus} GPUs, want ${WANT_GPUS} GPUs"
code=$(status POST /sites/open --data-urlencode "token=$(form_token)" --data-urlencode "site=${FIRST_ID}")
[[ "${code}" == 409 ]] && says "${REAL_SITE} is a real site and runs these GPUs." \
  || fail "open \"${FIRST_SITE}\": status ${code}, want 409 with the real site's line: $(text | cut -c1-300)"
taken open "${FIRST_ID}" >/dev/null
[[ "$(sql "SELECT open FROM sites WHERE id = ${FIRST_ID}")" == t ]] || fail "the inventory manager did not open \"${FIRST_SITE}\" beside the real site"
echo "check-live: called directly, the inventory manager opens \"${FIRST_SITE}\" while \"${REAL_SITE}\" is live"
leads /sites/new /sites
code=$(status POST /sites/new --data-urlencode "token=$(form_token)" --data-urlencode "source=simulation" \
  --data-urlencode "name=Another" --data-urlencode "place=rack" --data-urlencode "rack_kw=3")
[[ "${code}" == 409 ]] || fail "make a site beside the real one: status ${code}, want 409: $(text | cut -c1-300)"
[[ "$(sql "SELECT count(*) FROM sites")" == "${sites_before}" ]] || fail "the console made a site beside the real one"
made=$(taken create)
[[ "$(sql "SELECT count(*) FROM sites")" == "$((sites_before + 1))" && "$(sql "SELECT open AND NOT real FROM sites WHERE id = ${made}")" == t ]] \
  || fail "the inventory manager did not make a simulated site beside the real one: it printed \"${made}\""
echo "check-live: called directly, the inventory manager makes site ${made} while \"${REAL_SITE}\" is live"
code=$(status POST /replay/start --data-urlencode "token=$(form_token)" --data-urlencode "speed=288")
[[ "${code}" == 303 && "$(location)" == /live ]] || fail "Start replay on the real site: status ${code} to \"$(location)\", want 303 to /live"
[[ "$(sql "SELECT count(*) FROM replay_runs")" == 0 ]] || fail "the console stored a replay run beside the real site"
# No GPU server is on the simulated side, so the replay only has to
# start: the call stops it again.
started=$(taken run)
[[ "$(sql "SELECT count(*) FROM replay_runs WHERE site_id = ${made}")" == 1 ]] \
  || fail "the inventory manager did not start a replay on site ${made}: it printed \"${started}\""
echo "check-live: called directly, the inventory manager starts a replay while \"${REAL_SITE}\" is live: ${started}"
# The simulated side's loop goes on beside the real site's: with a
# simulated site open each of the two stores readings of its own.
side_before=$(sql "SELECT count(*) FROM supply_readings WHERE site_id = 0")
real_before=$(sql "SELECT count(*) FROM supply_readings WHERE site_id = (SELECT min(id) FROM sites WHERE real)")
side_more=0 real_more=0
for _ in $(seq 1 30); do
  side_more=$(($(sql "SELECT count(*) FROM supply_readings WHERE site_id = 0") - side_before))
  real_more=$(($(sql "SELECT count(*) FROM supply_readings WHERE site_id = (SELECT min(id) FROM sites WHERE real)") - real_before))
  ((side_more >= 2 && real_more >= 2)) && break
  sleep 1
done
((side_more >= 2 && real_more >= 2)) \
  || fail "in 30 s the simulated side stored ${side_more} readings and \"${REAL_SITE}\" ${real_more}, want both loops to go on: $(curl -fsS "http://127.0.0.1:${STATUS_PORT}/status" 2>/dev/null | grep -o '"sites":.*' | cut -c1-400)"
echo "check-live: side by side, the simulated side's loop stored ${side_more} readings and the loop of \"${REAL_SITE}\" ${real_more}"
# The real site through all of it: it has the GPU servers and GPUs it
# had, no GPU has lost the limit wanted for it, the controller still
# follows it, and no GPU server is on the simulated side.
read -r servers_after gpus_after limits_after < <(real_site_holds)
[[ "${servers_after}|${gpus_after}" == "${servers}|${gpus}" ]] && ((limits_after >= limits)) \
  || fail "the real site had ${servers} GPU servers, ${gpus} GPUs and ${limits} wanted limits, and has ${servers_after}, ${gpus_after} and ${limits_after} after the direct calls"
[[ "$(sql "SELECT count(*) FROM nodes WHERE site_id = 0 AND left_at IS NULL")" == 0 ]] || fail "a GPU server is on the simulated side"
expect_reported "4: every GPU still reports to \"${REAL_SITE}\" after the direct calls" \
  "n.limit_mode = 1 AND n.left_at IS NULL AND n.site_id = (SELECT min(id) FROM sites WHERE real)"
curl -fsS "$(status_url)" 2>/dev/null | grep -q '"source":"fixed"' \
  || fail "after the direct calls the site controller no longer follows the real site's fixed limit"
# The site the check made is deleted again, and its replay with it: the
# simulated side is left with the first site, closed.
taken delete "${made}" >/dev/null
[[ "$(sql "SELECT count(*) FROM sites")" == "${sites_before}" ]] || fail "a site was made beside the real one"
[[ "$(sql "SELECT count(*) FROM replay_runs")" == 0 ]] || fail "a replay run is stored on the real site"
[[ "$(stored site.source)|$(stored site.name)" == "live|${REAL_SITE}" ]] || fail "the open site is \"$(stored site.name)\", want \"${REAL_SITE}\""
status GET /sites >/dev/null
says "Closed while ${REAL_SITE} is live" || fail "Sites does not say that \"${FIRST_SITE}\" is closed: $(text | cut -c1-400)"
ok "4: in the console \"${FIRST_SITE}\" stays closed, no site is made and no replay starts; called directly, the inventory manager opens \"${FIRST_SITE}\", makes a site and starts a replay, and \"${REAL_SITE}\" keeps its ${servers} GPU servers, ${gpus} GPUs and the limits wanted for them (${limits_after})"

echo "== Check 5: Set limits"
before=$(sql "SELECT count(*) FROM gpus WHERE removed_at IS NULL AND enforced_limit_mw = default_limit_mw")
[[ "${before}" == "${WANT_GPUS}" ]] || fail "before Set limits ${before} GPUs are at their default limit, want ${WANT_GPUS}"
code=$(status GET /gpus/set-limits)
[[ "${code}" == 200 ]] || fail "GET /gpus/set-limits: status ${code}, want 200"
code=$(status POST /gpus/set-limits --data-urlencode "token=$(token)")
[[ "${code}" == 303 ]] || fail "Set limits: status ${code}, want 303: $(text | cut -c1-300)"
[[ "$(stored agent.limit_mode)" == autonomous ]] || fail "after Set limits agent.limit_mode is \"$(stored agent.limit_mode)\", want autonomous"
expect_reported "5: every GPU enforces the limit the plan gives it" \
  "n.limit_mode = 2 AND g.desired_limit_mw > 0 AND g.enforced_limit_mw = g.desired_limit_mw"
show_gpus
# The plan comes down to the rack's power over a few ticks, and a GPU can
# enforce a limit of a tick on the way: the sum is given half a minute.
for _ in $(seq 1 15); do
  read -r planned lowered < <("${PSQL[@]}" -AtF' ' -c \
    "SELECT sum(desired_limit_mw), count(*) FILTER (WHERE desired_limit_mw < default_limit_mw) FROM gpus WHERE removed_at IS NULL")
  (( planned + BASE_W * 1000 <= RACK_MW )) && break
  sleep 2
done
(( planned + BASE_W * 1000 <= RACK_MW )) \
  || fail "the plan's limits (${planned} mW) and the servers (${BASE_W} W) are above the rack's ${RACK_MW} mW"
(( lowered > 0 )) || fail "the plan lowers no GPU below its default of ${DEFAULT_W} W on a rack of ${RACK_KW} kW"
ok "5: the limits add up to $((planned / 1000)) W, which with the servers' ${BASE_W} W is under the rack's $((RACK_KW * 1000)) W; ${lowered} GPUs are below their default"
code=$(status GET /live)
[[ "${code}" == 200 ]] && says "Overshoots" && ! grep -q 'data-limits="recommend"' "${WORK}/body" \
  || fail "the Live page with limits set: status ${code}: $(text | cut -c1-500)"
code=$(status GET /site/delete)
[[ "${code}" == 200 ]] && grep -q 'data-delete-limits' "${WORK}/body" && says "Stop setting limits , then delete the site." \
  || fail "Delete site does not say to stop setting limits first: status ${code}: $(text | cut -c1-400)"
code=$(status POST /site/delete --data-urlencode "token=$(form_token)")
[[ "${code}" == 409 ]] || fail "delete the real site while limits are set: status ${code}, want 409"
refused delete
[[ "$(stored site.source)|$(stored site.name)" == "live|${REAL_SITE}" ]] || fail "the real site is gone"
ok "5: deleting \"${REAL_SITE}\" is refused while limits are set, in the console and in the inventory manager"

echo "== Check 6: Stop setting limits, delete the site, open the first one"
code=$(status GET "/gpus/stop-limits?choice=default")
[[ "${code}" == 200 ]] || fail "GET /gpus/stop-limits?choice=default: status ${code}, want 200"
code=$(status POST /gpus/stop-limits --data-urlencode "token=$(token)" --data-urlencode "choice=default")
[[ "${code}" == 303 ]] || fail "Stop setting limits: status ${code}, want 303: $(text | cut -c1-300)"
got=""
for _ in $(seq 1 60); do
  # The console stores recommend once every GPU is back at its default.
  status GET /gpus >/dev/null
  got=$(stored agent.limit_mode)
  [[ "${got}" == recommend ]] && break
  sleep 2
done
[[ "${got}" == recommend ]] || fail "after \"Stop setting limits\" agent.limit_mode is \"${got}\", want recommend"
expect_reported "6: every GPU is back at its default limit of ${DEFAULT_W} W" "g.enforced_limit_mw = g.default_limit_mw"
code=$(status POST /site/delete --data-urlencode "token=$(form_token)")
[[ "${code}" == 303 && "$(location)" == /sites ]] || fail "delete the real site: status ${code} to \"$(location)\", want 303 to /sites: $(text | cut -c1-300)"
[[ "$(sql "SELECT count(*) FROM sites")" == 1 && -z "$(stored site.source)" ]] || fail "the real site is still stored"
code=$(status POST /sites/open --data-urlencode "token=$(status GET /sites >/dev/null; token)" --data-urlencode "site=${FIRST_ID}")
[[ "${code}" == 303 && "$(location)" == /replay ]] || fail "open \"${FIRST_SITE}\": status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
[[ "$(stored site.source)|$(stored site.name)" == "simulation|${FIRST_SITE}" ]] || fail "the open site is \"$(stored site.name)\", want \"${FIRST_SITE}\""
code=$(status GET /replay)
[[ "${code}" == 200 ]] || fail "GET /replay on \"${FIRST_SITE}\": status ${code}, want 200"
got=""
for _ in $(seq 1 30); do
  got=$(curl -fsS "$(status_url)" 2>/dev/null | grep -o '"source":"[a-z]*"' | head -n 1 || true)
  [[ "${got}" == '"source":"simulator"' ]] && break
  sleep 2
done
[[ "${got}" == '"source":"simulator"' ]] || fail "with \"${FIRST_SITE}\" open the site controller has ${got:-no source}, want \"source\":\"simulator\""
ok "6: \"${REAL_SITE}\" is deleted, \"${FIRST_SITE}\" opens on Replay, and the site controller reads the simulator again"

echo "== Check 7: a real solar site, on an evcc the check starts"
# Before the controller knows of evcc, New site says so.
status GET "/sites/new/evcc" >/dev/null
says "Not connected" || fail "New site's box with no evcc.url does not say \"Not connected\": $(text | cut -c1-300)"
evcc evcc-demo <<EOF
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
# The same evcc on the chart's simulator, for check 8.
evcc evcc-sim <<EOF
network:
  port: 7070
interval: ${EVCC_INTERVAL}s
meters:
  - name: solar
    type: template
    template: sunspec-hybrid
    usage: pv
    modbus: tcpip
    host: ${RELEASE}-sim
    port: 5020
    id: 1
  - name: battery
    type: template
    template: sunspec-hybrid
    usage: battery
    modbus: tcpip
    host: ${RELEASE}-sim
    port: 5020
    id: 1
site:
  title: ${SOLAR_SITE}
  meters:
    pv:
      - solar
    battery:
      - battery
EOF
"${KCTL[@]}" -n "${NS}" create service clusterip evcc --tcp=7070:7070 >/dev/null || fail "the Service of evcc"
"${KCTL[@]}" -n "${NS}" patch service evcc --type merge -p '{"spec":{"selector":{"app":"evcc","feeds":"demo"}}}' >/dev/null
for d in evcc-demo evcc-sim; do
  "${KCTL[@]}" -n "${NS}" rollout status "deployment/${d}" --timeout 4m >/dev/null || fail "${d} did not become ready"
done
# The chart's evcc block: where the evcc that runs answers, and where a
# person's browser opens it.
"${HELM[@]}" -n "${NS}" upgrade "${RELEASE}" deploy/charts/wattplane-server --reuse-values \
  --set "evcc.url=http://evcc.${NS}:7070" --set "evcc.link=${EVCC_LINK}" >/dev/null || fail "helm upgrade with evcc.url"
"${KCTL[@]}" -n "${NS}" rollout status "deployment/${RELEASE}-console" --timeout 3m >/dev/null || fail "the console did not start again"
# The forwarded port led to the console's old pod.
kill "${FORWARDS[0]}" 2>/dev/null || true
sleep 1
forward console "${PORT}" 8090
for _ in $(seq 1 30); do
  curl -fsS -o /dev/null "${BASE}/sign-in" 2>/dev/null && break
  sleep 1
done
"${KCTL[@]}" -n "${NS}" rollout status "deployment/${RELEASE}-controller" --timeout 4m >/dev/null || fail "the controller did not restart"
# The forwarded port led to the controller's old pod.
kill "${FORWARDS[1]}" 2>/dev/null || true
sleep 1
forward controller "${STATUS_PORT}" 8080
controller_says "7: evcc" '"evcc":{[^}]*"ok":true'
grep -q "\"pv_w\":${EVCC_PV_W}[,}]" "${WORK}/status" && grep -q "\"battery_w\":-${EVCC_BATTERY_W}[,}]" "${WORK}/status" \
  && grep -q "\"soc_pct\":${EVCC_SOC}[,}]" "${WORK}/status" && grep -q "\"capacity_wh\":$((EVCC_KWH * 1000))[,}]" "${WORK}/status" \
  || fail "GET /status does not have evcc's ${EVCC_PV_W} W of sun, -${EVCC_BATTERY_W} W of battery, ${EVCC_SOC}% and ${EVCC_KWH} kWh: $(grep -o '"evcc":{[^}]*}' "${WORK}/status")"
grep -q '"source":"simulator"' "${WORK}/status" || fail "with a simulated site open the controller does not read the simulator: $(grep -o '"source":"[a-z]*"' "${WORK}/status")"
ok "7: with \"${FIRST_SITE}\" open the controller reads the simulator, and has asked evcc: $(grep -o '"evcc":{[^}]*}' "${WORK}/status")"
got=""
for _ in $(seq 1 30); do
  status GET "/sites/new/evcc" >/dev/null
  says "Connected" && got=yes && break
  sleep 1
done
[[ -n "${got}" ]] && says "Solar now" && says "Battery size" \
  || fail "New site's box does not say \"Connected\" with \"Solar now\" and \"Battery size\": $(text | cut -c1-300)"
grep -q "href=\"${EVCC_LINK}\"" "${WORK}/body" && says "Open evcc" \
  || fail "New site's box has no \"Open evcc\" that leads to ${EVCC_LINK}, the chart's evcc.link"
echo "check-live: New site's box says: $(text | cut -c1-200)"
status GET /sites/new >/dev/null
mapfile -t fields < <(solar_fields)
code=$(status POST /sites/new --data-urlencode "token=$(token)" "${fields[@]}")
[[ "${code}" == 303 && "$(location)" == /live ]] || fail "Create a real solar site: status ${code} to \"$(location)\", want 303 to /live: $(text | cut -c1-400)"
want="live|solar_battery|$((SOLAR_KW * 1000))|$((SOLAR_KW * 1000))|10|"
got="$(stored site.source)|$(stored site.place)|$(stored site.rated_ac)|$(stored site.battery_max_discharge)|$(stored site.battery_reserve)|$(stored site.battery_capacity)"
[[ "${got}" == "${want}" ]] || fail "the real solar site is stored as \"${got}\", want \"${want}\": evcc gives the battery's size, so none is stored"
# This real site has GPU servers of its own too: the agents again, with
# the command the console shows for it.
install_for_real_site "${SOLAR_SITE}"
controller_says "7: the source" '"source":"evcc"'
controller_says "7: a good reading" '"stale":false'
echo "check-live: GET /status says:"
show_status
live_says "7: Live" 30 "Updated"
says "Solar" && says "$(awk "BEGIN {printf \"%g kW\", ${EVCC_PV_W} / 1000}")" && says "Battery" && says "${EVCC_SOC}%" && says "Lowest battery" \
  && says "GPUs at full power" && ! says "Overshoots" && ! grep -q 'data-no-reading' "${WORK}/body" \
  || fail "the Live page of the solar site: $(text | sed 's/.*Sign out//' | cut -c1-600)"
echo "check-live: the Live page says:"
text | sed 's/.*Sign out//' | cut -c1-600 | sed 's/^/  /'
read -r pv soc size < <("${PSQL[@]}" -AtF' ' -c \
  "SELECT r.pv_mw, round(r.min_soc_pct), (SELECT sum(i.capacity_wh) FROM inverter_readings i WHERE i.supply_reading_id = r.id)
     FROM supply_readings r WHERE r.error IS NULL AND r.site_id = (SELECT min(id) FROM sites WHERE real) ORDER BY r.id DESC LIMIT 1")
[[ "${pv}|${soc}|${size%.*}" == "$((EVCC_PV_W * 1000))|${EVCC_SOC}|$((EVCC_KWH * 1000))" ]] \
  || fail "the newest reading has ${pv} mW of sun, ${soc}% and ${size} Wh, want $((EVCC_PV_W * 1000)), ${EVCC_SOC} and $((EVCC_KWH * 1000))"
ok "7: \"${SOLAR_SITE}\" is a real solar site: the source is \"evcc\", the reading has evcc's ${EVCC_PV_W} W of sun, ${EVCC_SOC}% and ${EVCC_KWH} kWh, and Live shows them"
# The battery does not hold the night's energy, and 16:00 is under three
# hours away: the plan leaves the sun to the battery, and Live says so.
echo "check-live: the site's clock is $(TZ="${SITE_ZONE}" date +%H:%M) (${SITE_ZONE}). The newest stored reading:"
"${PSQL[@]}" -c "SELECT r.id, r.site_time, r.pv_mw, r.battery_mw, r.min_soc_pct, r.available_now_mw, r.budget_mw, r.budget_rule, round(r.night_need_wh) AS night_need_wh,
    (SELECT sum(i.capacity_wh) FROM inverter_readings i WHERE i.supply_reading_id = r.id) AS capacity_wh
  FROM supply_readings r WHERE r.error IS NULL AND r.site_id = (SELECT min(id) FROM sites WHERE real) ORDER BY r.id DESC LIMIT 1"
rule=$(sql "SELECT budget_rule FROM supply_readings WHERE error IS NULL AND site_id = (SELECT min(id) FROM sites WHERE real) ORDER BY id DESC LIMIT 1")
[[ "${rule}" == night_saving ]] || fail "7: the newest reading has the rule \"${rule}\", want night_saving"
live_says "7: the night's line" 30 "Saving for the night. Battery at ${EVCC_SOC}%"
ok "7: the reading's rule is night_saving, and Events on Live says \"Saving for the night. Battery at ${EVCC_SOC}%\""

echo "== Check 8: the stopped inverter"
code=$(status GET /gpus/set-limits)
[[ "${code}" == 200 ]] || fail "GET /gpus/set-limits: status ${code}, want 200"
code=$(status POST /gpus/set-limits --data-urlencode "token=$(token)")
[[ "${code}" == 303 ]] || fail "Set limits: status ${code}, want 303: $(text | cut -c1-300)"
expect_reported "8: with limits set every GPU enforces the limit the plan gives it" \
  "n.limit_mode = 2 AND g.desired_limit_mw > 0 AND g.enforced_limit_mw = g.desired_limit_mw"
# evcc on the simulator: the Service now leads to it.
"${KCTL[@]}" -n "${NS}" patch service evcc --type merge -p '{"spec":{"selector":{"app":"evcc","feeds":"sim"}}}' >/dev/null
# The controller keeps its connection to the first evcc: that one goes.
"${KCTL[@]}" -n "${NS}" delete deployment evcc-demo --wait >/dev/null || fail "stop the first evcc"
live_says "8: a battery of no size" 60 "Battery is not set. Every GPU is at its safe limit."
says "Open Site" || fail "the bar has no \"Open Site\": $(text | sed 's/.*Sign out//' | cut -c1-300)"
controller_says "8: a battery of no size" '"last_read_error":"number_missing: site.battery_capacity'
status GET /site >/dev/null
grep -q 'name="live_battery"' "${WORK}/body" || fail "the Site page does not ask for the battery's size"
mapfile -t fields < <(solar_fields)
code=$(status POST /site --data-urlencode "token=$(token)" "${fields[@]}" --data-urlencode "live_battery=${EVCC_KWH}")
[[ "${code}" == 303 ]] || fail "Save the Site page with a battery of ${EVCC_KWH} kWh: status ${code}: $(text | cut -c1-400)"
[[ "$(stored site.battery_capacity)" == "$((EVCC_KWH * 1000))" ]] || fail "site.battery_capacity is \"$(stored site.battery_capacity)\", want $((EVCC_KWH * 1000))"
controller_says "8: readings through the simulator" '"stale":false'
live_says "8: readings through the simulator" 30 "Updated"
backs=$(text | grep -o "Readings are back" | wc -l)
ok "8: evcc reads the simulator: Live said \"Battery is not set.\" until the Site page stored ${EVCC_KWH} kWh: $(grep -o '"evcc":{[^}]*}' "${WORK}/status")"
expect_reported "8: every GPU enforces the plan's limit again" \
  "n.limit_mode = 2 AND g.desired_limit_mw > 0 AND g.enforced_limit_mw = g.desired_limit_mw"
# The chart's simulator is a 10 kW inverter. A fleet whose servers alone
# draw about that much is planned at each GPU's lowest limit, which is its
# safe limit too: there the limits do not tell the plan from the fallback.
ABOVE_SAFE="g.enforced_limit_mw > CASE WHEN g.safe_limit_mw > 0 THEN g.safe_limit_mw ELSE g.min_limit_mw END"
above=$(sql "SELECT count(*) FROM gpus g WHERE g.removed_at IS NULL AND ${ABOVE_SAFE}")

"${KCTL[@]}" -n "${NS}" scale "deployment/${RELEASE}-sim" --replicas 0 >/dev/null || fail "stop the simulator"
"${KCTL[@]}" -n "${NS}" wait --for=delete pod -l "app.kubernetes.io/component=simulator" --timeout 2m >/dev/null || fail "the simulator did not stop"
stopped=$(date +%s)
# evcc goes on with its last numbers for 15 to 17 s, whatever its
# interval, the reading is too old supply_stale_after later, and the
# controller says so at its next tick. Half a minute is allowed for it.
within=$((STALE_AFTER + 30))
evcc_took="" took=""
for _ in $(seq 1 "${within}"); do
  if [[ -z "${evcc_took}" ]] && curl -fsS "$(status_url)" 2>/dev/null | grep -q '"evcc":{[^}]*"ok":false'; then
    evcc_took=$(($(date +%s) - stopped))
  fi
  if [[ "$(status GET /live)" == 200 ]] && says "evcc has no reading from the inverter. Every GPU is at its safe limit."; then
    took=$(($(date +%s) - stopped))
    break
  fi
  sleep 1
done
[[ -n "${took}" ]] || fail "8: ${within} s after the simulator stopped the Live page does not say that evcc has no reading from the inverter (evcc's numbers went to 0 after ${evcc_took:-no} s): $(text | sed 's/.*Sign out//' | cut -c1-600)"
says "No reading" && says "Last reading" && says "Safe limit" && says "No reading. Every GPU to its safe limit" \
  || fail "the Live page with no reading: $(text | sed 's/.*Sign out//' | cut -c1-600)"
echo "check-live: the Live page says:"
text | sed 's/.*Sign out//' | cut -c1-600 | sed 's/^/  /'
controller_says "8: the stopped inverter" '"last_read_error":"evcc_stale'
echo "check-live: GET /status says:"
show_status
expect_reported "8: every GPU is at its safe limit" \
  "g.enforced_limit_mw = CASE WHEN g.safe_limit_mw > 0 THEN g.safe_limit_mw ELSE g.min_limit_mw END"
ok "8: ${took} s after the simulator stopped (${within} s at the most) Live says \"evcc has no reading from the inverter.\", and every GPU is at its safe limit; evcc's own numbers went to 0 after ${evcc_took:-?} s, with an interval of ${EVCC_INTERVAL} s and supply_stale_after ${STALE_AFTER} s"

"${KCTL[@]}" -n "${NS}" scale "deployment/${RELEASE}-sim" --replicas 1 >/dev/null || fail "start the simulator"
"${KCTL[@]}" -n "${NS}" rollout status "deployment/${RELEASE}-sim" --timeout 4m >/dev/null || fail "the simulator did not start again"
controller_says "8: the simulator again" '"stale":false'
got=0
for _ in $(seq 1 60); do
  status GET /live >/dev/null
  got=$(text | grep -o "Readings are back" | wc -l)
  ((got > backs)) && break
  sleep 1
done
((got > backs)) || fail "Events has no new \"Readings are back\": $(text | sed 's/.*Events//' | cut -c1-500)"
says "Updated" && ! grep -q 'data-no-reading' "${WORK}/body" || fail "the Live page still has no reading: $(text | sed 's/.*Sign out//' | cut -c1-400)"
echo "check-live: Events says: $(text | sed 's/.*Events//' | cut -c1-400)"
if [[ "${above}" == "${WANT_GPUS}" ]]; then
  expect_reported "8: every GPU enforces the plan's limit again" \
    "n.limit_mode = 2 AND g.desired_limit_mw > 0 AND g.enforced_limit_mw = g.desired_limit_mw AND ${ABOVE_SAFE}"
  ok "8: with the simulator back Events has \"Readings are back\", and every GPU is above its safe limit again"
else
  expect_reported "8: every GPU enforces the plan's limit again" \
    "n.limit_mode = 2 AND g.desired_limit_mw > 0 AND g.enforced_limit_mw = g.desired_limit_mw"
  controller_says "8: the plan again" '"stale":false'
  ok "8: with the simulator back Events has \"Readings are back\" and the controller plans on a fresh reading. On this fleet the plan's limit is the safe limit, before the stop too (${above} of ${WANT_GPUS} GPUs were above it): the chart's 10 kW inverter does not carry more"
fi

echo "== Check 9: the chart's own evcc (evcc.enabled=true)"
# The chart's evcc is the simulated side's: what New site offers first.
# The real solar site goes on with the address stored with it.
STATUS_SIDE=yes
"${HELM[@]}" -n "${NS}" upgrade "${RELEASE}" deploy/charts/wattplane-server --reuse-values \
  --set evcc.url= --set evcc.enabled=true --set "evcc.link=${EVCC_LINK}" >/dev/null || fail "helm upgrade with evcc.enabled=true"
"${KCTL[@]}" -n "${NS}" rollout status "deployment/${RELEASE}-evcc" --timeout 4m >/dev/null || fail "chart-managed evcc did not become ready"
"${KCTL[@]}" -n "${NS}" rollout status "deployment/${RELEASE}-controller" --timeout 4m >/dev/null || fail "the controller did not restart for evcc.enabled=true"
# The forwarded port led to the controller's old pod.
kill "${FORWARDS[1]}" 2>/dev/null || true
sleep 1
forward controller "${STATUS_PORT}" 8080
controller_says "9: chart-managed evcc" '"evcc":{[^}]*"url_set":true'
controller_says "9: chart-managed evcc empty state" '"evcc":{[^}]*"has_solar":false[^}]*}'
grep -q '"has_battery":false' "${WORK}/status" \
  || fail "9: GET /status of chart-managed evcc should have no battery: $(grep -o '"evcc":{[^}]*}' "${WORK}/status")"
ok "9: evcc.enabled=true started ${RELEASE}-evcc, served /api/state, and the controller reached it with url_set=true"

echo "check-live: OK"
