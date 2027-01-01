#!/usr/bin/env bash
# Checks the console with several real sites on the cluster made by
# hack/kind-up.sh: the wattplane-server chart in a namespace of its own,
# as hack/demo/check-live.sh installs it, and for each real site the
# agents' chart installed with the command that site's own Add GPU
# servers page shows for a cluster that sites share. The GPU servers are
# set apart by the node label that page names: half of them go to the
# first real site and half to the second, and later to the simulated
# side. The real sites' agents start in recommend mode and with the
# test-only key config.test_report_real_power: they then say their GPU
# power is real, and nothing else about them changes. Never set that key
# on a real server.
#
#   1  two real sites are made, a rack and a venue, each from New site,
#      and each gets its GPU servers with the command of its own page:
#      the servers report to that site and to no other
#   2  each page of one site shows its own servers, GPUs, limit,
#      settings and tokens, and no page of one shows a server of the
#      other. The pages of each carry the site in their address, so two
#      tabs show two sites and a reload keeps each. Looking at them
#      changes nothing that is stored
#   3  "Set limits" on the rack: its GPUs take the plan's limits, and the
#      venue stays in Recommend only with every GPU at its default
#   4  a cap sent with the venue's cap token shows on the venue's Live
#      and Site pages and on no page of the rack, and a cap sent with a
#      token that is no site's is refused
#   5  deleting the rack is refused while its limits are set. The venue
#      is deleted from its own Site page: Sites then lists the rack and
#      the simulated site as they were, and the rack's limits stay
#   6  the venue's servers go to the simulated side, and a replay is
#      started in the console while the rack is live. It runs to its
#      end. No limit of the rack's GPUs changes because of it, and the
#      replay's limits touch only the simulated side's GPUs
#
# At the end the namespace is removed and the manifest's agents are put
# back. The all-busy sample pods are left on the GPUs, as make
# console-replay leaves them. About 10 minutes. Needs kubectl, helm, curl
# and go, and the cluster up with its agents (make kind-check, or
# hack/kind-up.sh agents).
#
# For any fleet with two GPU servers or more: the numbers come from the
# fleet's file under deploy/kind/fleets, of the cluster that is up.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18098}"
BASE="http://127.0.0.1:${PORT}"
STATUS_PORT=$((PORT + 100))
GRPC_PORT=$((PORT + 200))
NS="wattplane-sites"
RELEASE="wattplane"
AGENT_NS="wattplane"
EMAIL="owner@example.com"
PASSWORD="check-sites-password"
FIRST_SITE="First site"
RACK_SITE="Lab rack"
VENUE_SITE="Expo hall"
# The label the page of a cluster that sites share names.
SITE_LABEL="wattplane-site"
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet console-realsites any
((SERVERS >= 2)) || { echo "console-realsites: the fleet has ${SERVERS} GPU server, and two sites need two" >&2; exit 1; }
# Half of the GPU servers for each site.
HALF=$((SERVERS / 2))
HALF_GPUS=$((HALF * GPUS_PER_SERVER))
HALF_BASE_W=$((HALF * NODE_BASE_W))
HALF_LOWEST_W=$((HALF_BASE_W + HALF_GPUS * GPU_MIN_W))
HALF_FULL_W=$((HALF_BASE_W + HALF_GPUS * GPU_MAX_W))
# The rack: halfway between what its servers draw at their lowest and at
# full power, so the plan lowers GPUs. The venue's breaker gives what
# its servers draw at full power and more, and its cap is what the rack
# has.
RACK_W=$(((HALF_LOWEST_W + HALF_FULL_W) / 2 / 100 * 100))
RACK_KW=$(awk "BEGIN {printf \"%g\", ${RACK_W} / 1000}")
VENUE_AMPS=$((100 * ((HALF_FULL_W + 1000 + 22999) / 23000)))
VENUE_KW=$((VENUE_AMPS * 230 / 1000))
CAP_W="${RACK_W}"
SITE_ZONE="Etc/GMT-2"
# The simulated side's clock, as the kind manifest has it: the recorded
# days are Australian, and their night times are stored on this clock.
SIDE_ZONE="Australia/Brisbane"
HELM=(helm --kube-context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n "${NS}" exec "${RELEASE}-postgres-0" -- psql -U wattplane -d wattplane)
KIND_VALUES=(--set image.repository=wattplane --set image.tag=dev --set image.pullPolicy=Never
  --set console.agentChart=./deploy/charts/wattplane-node-agent)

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
  echo "console-realsites: FAILED: $1" >&2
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
  echo "console-realsites: OK: $1"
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
# limits_of ID prints the limits wanted and enforced on the GPUs of the
# site ID, in order.
limits_of() {
  sql "SELECT string_agg(g.desired_limit_mw || '/' || g.enforced_limit_mw, ' ' ORDER BY n.name, g.gpu_index)
    FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL AND n.left_at IS NULL AND n.site_id = $1"
}

for tool in kubectl helm curl go; do
  command -v "${tool}" >/dev/null || { echo "console-realsites: ${tool} is not installed" >&2; exit 1; }
done
"${KCTL[@]}" -n wattplane get deployment/wattplane-console >/dev/null 2>&1 \
  || { echo "console-realsites: the cluster is not up: run make kind-up first" >&2; exit 1; }
mapfile -t NODES < <("${KCTL[@]}" get nodes -l nvidia.com/gpu.deploy.dcgm-exporter=true -o name | sed 's|^node/||' | sort)
((${#NODES[@]} == SERVERS)) || { echo "console-realsites: the cluster has ${#NODES[@]} GPU servers, and the fleet's file says ${SERVERS}" >&2; exit 1; }
RACK_NODES=("${NODES[@]:0:HALF}")
VENUE_NODES=("${NODES[@]:HALF:HALF}")

echo "== The workloads: one pod on each GPU, all busy, so that a replay has work to slow down"
hack/demo/usage.sh busy >/dev/null
"${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 3m >/dev/null \
  || { echo "console-realsites: the demo pods are not all running" >&2; exit 1; }

echo "== The chart in a namespace of its own, and a simulated site"
"${KCTL[@]}" delete namespace "${NS}" --wait >/dev/null 2>&1 || true
"${HELM[@]}" install "${RELEASE}" deploy/charts/wattplane-server --namespace "${NS}" --create-namespace \
  --set "console.email=${EMAIL}" --set "console.password=${PASSWORD}" \
  --set "controller.config.site.time_zone=${SIDE_ZONE}" "${KIND_VALUES[@]}" >/dev/null \
  || fail "helm install"
"${KCTL[@]}" -n "${NS}" rollout status "statefulset/${RELEASE}-postgres" --timeout 4m >/dev/null || fail "Postgres did not become ready"
for d in inventory-manager sim controller console; do
  "${KCTL[@]}" -n "${NS}" rollout status "deployment/${RELEASE}-${d}" --timeout 4m >/dev/null || fail "${d} did not become ready"
done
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
FIRST_ID=$(sql "SELECT id FROM sites ORDER BY id LIMIT 1")
# The manifest's agents make way for the sites' own.
SWAPPED="yes"
"${KCTL[@]}" -n wattplane delete daemonset wattplane-node-agent --wait --ignore-not-found >/dev/null
"${KCTL[@]}" -n wattplane wait --for=delete pod -l app=wattplane-node-agent --timeout 2m >/dev/null || true

echo "== Check 1: two real sites, each with the GPU servers its own page's command gives it"
RACK_ID=$(make_site "${RACK_SITE}" --data-urlencode "place=rack" --data-urlencode "rack_kw=${RACK_KW}")
VENUE_ID=$(make_site "${VENUE_SITE}" --data-urlencode "place=venue" --data-urlencode "amps=${VENUE_AMPS}" \
  --data-urlencode "volts=230" --data-urlencode "share=100")
RACK="/sites/${RACK_ID}" VENUE="/sites/${VENUE_ID}"
[[ "$(sql "SELECT open FROM sites WHERE id = ${FIRST_ID}")" == t ]] || fail "making the real sites closed \"${FIRST_SITE}\""
status GET /sites >/dev/null
says "Waiting for servers" && says "Add GPU servers" || fail "Sites does not say that the new sites wait for servers: $(text | sed 's/.*Sign out//' | cut -c1-500)"
servers_for "${RACK_ID}" lab-rack "${RACK_NODES[@]}"
servers_for "${VENUE_ID}" expo-hall "${VENUE_NODES[@]}"
[[ "$(sed -n 's/.*site.token=//p' "${WORK}/command-${RACK_ID}")" != "$(sed -n 's/.*site.token=//p' "${WORK}/command-${VENUE_ID}")" ]] \
  || fail "the two sites show one token for GPU servers"
expect "1: the servers ${RACK_NODES[*]} report to \"${RACK_SITE}\": ${HALF_GPUS} GPUs" "${HALF_GPUS}" \
  "n.site_id = ${RACK_ID} AND n.limit_mode = 1 AND NOT n.simulated_power AND n.name IN ($(printf "'%s'," "${RACK_NODES[@]}" | sed 's/,$//'))"
expect "1: the servers ${VENUE_NODES[*]} report to \"${VENUE_SITE}\": ${HALF_GPUS} GPUs" "${HALF_GPUS}" \
  "n.site_id = ${VENUE_ID} AND n.limit_mode = 1 AND NOT n.simulated_power AND n.name IN ($(printf "'%s'," "${VENUE_NODES[@]}" | sed 's/,$//'))"
[[ "$(sql "SELECT count(*) FROM nodes WHERE left_at IS NULL AND site_id NOT IN (${RACK_ID}, ${VENUE_ID})")" == 0 ]] \
  || fail "a GPU server reports to a site that is neither of the two"
ok "1: \"${RACK_SITE}\" (${RACK_KW} kW rack) and \"${VENUE_SITE}\" (${VENUE_KW} kW venue) each have ${HALF} GPU server(s) of their own, by the command of their own page"

echo "== Check 2: each site's pages show its own, and keep the site in their address"
before=$(sql "SELECT (SELECT count(*) FROM site_settings) || ' ' || (SELECT count(*) FROM settings) || ' ' || (SELECT string_agg(id || ':' || open, ',' ORDER BY id) FROM sites) || ' ' || (SELECT count(*) FROM site_tokens)")
for round in 1 2; do
  for pair in "${RACK}|${RACK_SITE}|${RACK_NODES[0]}|${VENUE_NODES[0]}|${VENUE_SITE}" "${VENUE}|${VENUE_SITE}|${VENUE_NODES[0]}|${RACK_NODES[0]}|${RACK_SITE}"; do
    IFS='|' read -r base own node other_node other <<<"${pair}"
    for page in /live /gpus /site /settings /gpus/add /gpus/set-limits; do
      code=$(status GET "${base}${page}")
      [[ "${code}" == 200 ]] || fail "GET ${base}${page} (round ${round}): status ${code}, want 200"
      says "${own}" || fail "${base}${page} does not name \"${own}\": $(text | cut -c1-300)"
      ! grep -q ">${other_node}<" "${WORK}/body" || fail "${base}${page} shows the server ${other_node} of \"${other}\""
      ! grep -qE 'href="/(live|gpus|site|settings)["/?]' "${WORK}/body" || fail "${base}${page} has a link that does not carry the site in its address"
    done
    status GET "${base}/gpus" >/dev/null
    # One server is "Reporting", two are "Both reporting".
    grep -q ">${node}<" "${WORK}/body" && says "eporting GPUs ${HALF_GPUS} " || fail "${base}/gpus does not list ${node} with ${HALF_GPUS} GPUs: $(text | sed 's/.*Sign out//' | cut -c1-300)"
    status GET "${base}/settings" >/dev/null
    says "${own}'s settings." || fail "${base}/settings does not say \"${own}'s settings.\""
  done
done
status GET "${RACK}/live" >/dev/null
says "Rack power" && says "${RACK_KW} kW" || fail "the rack's Live page does not show its ${RACK_KW} kW: $(text | sed 's/.*Sign out//' | cut -c1-300)"
status GET "${VENUE}/live" >/dev/null
says "${VENUE_KW} kW" && ! says "Rack power" || fail "the venue's Live page does not show its ${VENUE_KW} kW: $(text | sed 's/.*Sign out//' | cut -c1-300)"
status GET "${RACK}/site" >/dev/null
RACK_CAP=$(grep -o '<span id="cap-token" hidden>[^<]*' "${WORK}/body" | sed 's/.*>//')
status GET "${VENUE}/site" >/dev/null
VENUE_CAP=$(grep -o '<span id="cap-token" hidden>[^<]*' "${WORK}/body" | sed 's/.*>//')
[[ -n "${RACK_CAP}" && -n "${VENUE_CAP}" && "${RACK_CAP}" != "${VENUE_CAP}" ]] || fail "the two sites do not show a cap token of their own each"
says "None in force" && says "wattplane-ctl budget set" || fail "the venue's Site page has no part \"External cap\": $(text | sed 's/.*Sign out//' | cut -c1-400)"
status GET /sites >/dev/null
says "Real sites" && says "$((2 * HALF_GPUS)) GPUs, drawing" && says "${RACK_SITE}" && says "${VENUE_SITE}" && says "Simulated sites" && says "${FIRST_SITE}" \
  || fail "Sites: $(text | sed 's/.*Sign out//' | cut -c1-600)"
echo "console-realsites: Sites says: $(text | sed 's/.*Sign out//' | cut -c1-700)"
after=$(sql "SELECT (SELECT count(*) FROM site_settings) || ' ' || (SELECT count(*) FROM settings) || ' ' || (SELECT string_agg(id || ':' || open, ',' ORDER BY id) FROM sites) || ' ' || (SELECT count(*) FROM site_tokens)")
# The cap tokens are made when a Site page first shows them: nothing else
# may have changed.
[[ "${before% *}" == "${after% *}" ]] || fail "looking at the two sites changed what is stored: \"${before}\" became \"${after}\""
ok "2: every page of \"${RACK_SITE}\" and of \"${VENUE_SITE}\" names its own site and servers, twice over, and what is stored is as it was (${after% *})"

echo "== Check 3: Set limits on the rack leaves the venue in Recommend only"
code=$(status GET "${RACK}/gpus/set-limits")
[[ "${code}" == 200 ]] && says "Set limits on ${RACK_SITE}'s ${HALF_GPUS} GPUs" && says "and no other site changes." && says "Every GPU of ${RACK_SITE} falls to" \
  || fail "Set limits of the rack: status ${code}: $(text | sed 's/.*Sign out//' | cut -c1-500)"
code=$(status POST "${RACK}/gpus/set-limits" --data-urlencode "token=$(token)")
[[ "${code}" == 303 && "$(location)" == "${RACK}/gpus" ]] || fail "Set limits: status ${code} to \"$(location)\", want 303 to ${RACK}/gpus"
expect "3: every GPU of \"${RACK_SITE}\" enforces the limit the plan gives it" "${HALF_GPUS}" \
  "n.site_id = ${RACK_ID} AND n.limit_mode = 2 AND g.desired_limit_mw > 0 AND g.enforced_limit_mw = g.desired_limit_mw"
for _ in $(seq 1 15); do
  read -r planned lowered < <("${PSQL[@]}" -AtF' ' -c \
    "SELECT sum(g.desired_limit_mw), count(*) FILTER (WHERE g.desired_limit_mw < g.default_limit_mw) FROM gpus g JOIN nodes n ON n.id = g.node_id
      WHERE g.removed_at IS NULL AND n.left_at IS NULL AND n.site_id = ${RACK_ID}")
  ((planned + HALF_BASE_W * 1000 <= RACK_W * 1000 && lowered > 0)) && break
  sleep 2
done
((planned + HALF_BASE_W * 1000 <= RACK_W * 1000 && lowered > 0)) \
  || fail "the rack's limits (${planned} mW) with its servers (${HALF_BASE_W} W) are not under its ${RACK_W} W with a GPU lowered (${lowered})"
expect "3: every GPU of \"${VENUE_SITE}\" is in recommend mode at its default limit" "${HALF_GPUS}" \
  "n.site_id = ${VENUE_ID} AND n.limit_mode = 1 AND g.enforced_limit_mw = g.default_limit_mw"
[[ "$(sql "SELECT count(*) FROM site_settings WHERE site_id = ${VENUE_ID} AND key = 'agent.limit_mode' AND value = 'autonomous'")" == 0 ]] \
  || fail "Set limits on the rack stored the mode for the venue"
status GET /sites >/dev/null
says "Setting limits" && says "Recommend only" || fail "Sites does not say \"Setting limits\" of one site and \"Recommend only\" of the other: $(text | sed 's/.*Sign out//' | cut -c1-600)"
show_gpus
ok "3: the rack's limits add up to $((planned / 1000)) W, under its ${RACK_W} W with the servers' ${HALF_BASE_W} W, and ${lowered} of its GPUs are below their default; the venue's GPUs are at their default in recommend mode"

echo "== Check 4: a cap sent with the venue's cap token shows on the venue's pages only"
if WATTPLANE_BUDGET_TOKEN="not-a-site-token" go run ./cmd/wattplane-ctl -inventory "127.0.0.1:${GRPC_PORT}" budget set "${CAP_W}W" --for 10m --source ems-none >"${WORK}/cap.out" 2>&1; then
  fail "a cap with a token that is no site's was taken: $(tail -n 2 "${WORK}/cap.out")"
fi
WATTPLANE_BUDGET_TOKEN="${VENUE_CAP}" go run ./cmd/wattplane-ctl -inventory "127.0.0.1:${GRPC_PORT}" budget set "${CAP_W}W" --for 10m --source ems-hall >"${WORK}/cap.out" 2>&1 \
  || fail "wattplane-ctl budget set with the venue's cap token failed: $(grep -v '^#\|warning\|DEPRECATED' "${WORK}/cap.out" | tail -n 3)"
[[ "$(sql "SELECT string_agg(site_id::text, ',') FROM outside_budgets")" == "${VENUE_ID}" ]] \
  || fail "the cap is stored for the sites \"$(sql "SELECT string_agg(site_id::text, ',') FROM outside_budgets")\", want ${VENUE_ID} alone"
CAP_TEXT="$(awk "BEGIN {printf \"%g kW\", ${CAP_W} / 1000}")"
got=""
for _ in $(seq 1 30); do
  status GET "${VENUE}/live" >/dev/null
  says "External cap" && says "from ems-hall" && got=yes && break
  sleep 1
done
[[ -n "${got}" ]] && says "${CAP_TEXT}" && grep -q 'data-capped' "${WORK}/body" \
  || fail "the venue's Live page does not show the cap of ${CAP_TEXT} from ems-hall: $(text | sed 's/.*Sign out//' | cut -c1-600)"
echo "console-realsites: the venue's Live page says: $(text | sed 's/.*Sign out//' | cut -c1-500)"
status GET "${VENUE}/site" >/dev/null
says "In force" && says "${CAP_TEXT}" && says "ems-hall, at" || fail "the venue's Site page does not show the cap in force: $(text | sed 's/.*External cap//' | cut -c1-400)"
status GET "${RACK}/live" >/dev/null
! says "External cap" && ! says "ems-hall" || fail "the rack's Live page shows the venue's cap: $(text | sed 's/.*Sign out//' | cut -c1-500)"
status GET "${RACK}/site" >/dev/null
says "None in force" && ! says "ems-hall" || fail "the rack's Site page shows the venue's cap: $(text | sed 's/.*External cap//' | cut -c1-400)"
ok "4: the cap of ${CAP_TEXT} from ems-hall shows on the Live and Site pages of \"${VENUE_SITE}\" and on neither page of \"${RACK_SITE}\"; a token that is no site's is refused"

echo "== Check 5: the venue is deleted from its own Site page; the rack, with limits set, is not"
code=$(status POST "${RACK}/site/delete" --data-urlencode "token=$(form_token)")
[[ "${code}" == 409 ]] || fail "delete the rack while its limits are set: status ${code}, want 409"
rack_limits=$(limits_of "${RACK_ID}")
status GET "${VENUE}/site" >/dev/null
says "Removes ${VENUE_SITE} and its history. Its GPU servers must then be added to another site." \
  || fail "the venue's Site page does not say what Delete site removes: $(text | sed 's/.*Delete site//' | cut -c1-300)"
code=$(status GET "${VENUE}/site/delete")
[[ "${code}" == 200 ]] && says "Delete ${VENUE_SITE}?" || fail "GET ${VENUE}/site/delete: status ${code}"
code=$(status POST "${VENUE}/site/delete" --data-urlencode "token=$(token)")
[[ "${code}" == 303 && "$(location)" == /sites ]] || fail "delete the venue: status ${code} to \"$(location)\", want 303 to /sites: $(text | cut -c1-300)"
[[ "$(sql "SELECT string_agg(id || ':' || real || ':' || open, ',' ORDER BY id) FROM sites")" == "${FIRST_ID}:false:true,${RACK_ID}:true:false" ]] \
  || fail "after the delete the sites are \"$(sql "SELECT string_agg(id || ':' || real || ':' || open, ',' ORDER BY id) FROM sites")\", want the first site open and the rack"
status GET /sites >/dev/null
says "${RACK_SITE}" && says "Setting limits" && says "${FIRST_SITE}" && ! says "${VENUE_SITE}" \
  || fail "Sites after the delete: $(text | sed 's/.*Sign out//' | cut -c1-500)"
code=$(status GET "${VENUE}/live")
[[ "${code}" == 303 && "$(location)" == /sites ]] || fail "the deleted site's Live page: status ${code} to \"$(location)\", want 303 to /sites"
expect "5: every GPU of \"${RACK_SITE}\" still enforces the plan's limit" "${HALF_GPUS}" \
  "n.site_id = ${RACK_ID} AND n.limit_mode = 2 AND g.enforced_limit_mw = g.desired_limit_mw"
[[ "$(limits_of "${RACK_ID}")" == "${rack_limits}" ]] || fail "the rack's limits changed when the venue was deleted: \"${rack_limits}\" became \"$(limits_of "${RACK_ID}")\""
ok "5: deleting \"${RACK_SITE}\" is refused while its limits are set; \"${VENUE_SITE}\" is deleted from its Site page, and Sites lists \"${RACK_SITE}\" and \"${FIRST_SITE}\" as they were"

echo "== Check 6: a replay started in the console runs to its end beside the live rack"
# The venue's servers go to the simulated side: the agents' chart once
# more, with the command of the simulated side's page and their label.
"${HELM[@]}" -n "${AGENT_NS}" uninstall wattplane-agent-expo-hall --wait >/dev/null || fail "uninstall the venue's agents"
for node in "${VENUE_NODES[@]}"; do
  "${KCTL[@]}" label node "${node}" "${SITE_LABEL}=simulated" --overwrite >/dev/null || fail "label ${node}"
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
expect "6: the servers ${VENUE_NODES[*]} report to the simulated side, with simulated power" "${HALF_GPUS}" \
  "n.site_id = 0 AND n.simulated_power AND n.name IN ($(printf "'%s'," "${VENUE_NODES[@]}" | sed 's/,$//'))"
rack_limits=$(limits_of "${RACK_ID}")
rack_decisions=$(sql "SELECT count(*) FROM decisions WHERE site_id = ${RACK_ID}")
code=$(status GET /replay)
[[ "${code}" == 200 ]] || fail "GET /replay beside the live rack: status ${code}, want 200"
DAY=$(grep -o 'name="day" value="[^"]*"' "${WORK}/body" | head -n 1 | sed 's/.*value="//; s/"$//')
code=$(status POST /replay/start --data-urlencode "token=$(token)" --data-urlencode "day=${DAY}" --data-urlencode "speed=288")
[[ "${code}" == 303 && "$(location)" == /replay/run ]] || fail "Start replay beside the live rack: status ${code} to \"$(location)\", want 303 to /replay/run: $(text | sed 's/.*Sign out//' | cut -c1-400)"
RUN_ID=$(sql "SELECT id FROM replay_runs ORDER BY id DESC LIMIT 1")
changed=0 seen=0
for _ in $(seq 1 240); do
  outcome=$(sql "SELECT outcome FROM replay_runs WHERE id = ${RUN_ID}")
  # Through the whole replay the rack's limits are the plan's own.
  now_limits=$(sql "SELECT string_agg(g.desired_limit_mw::text, ' ' ORDER BY n.name, g.gpu_index)
    FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL AND n.left_at IS NULL AND n.site_id = ${RACK_ID}")
  [[ "${now_limits}" == "$(sed 's|/[0-9]*||g' <<<"${rack_limits}")" ]] || changed=$((changed + 1))
  seen=$((seen + 1))
  [[ "${outcome}" != running ]] && break
  status GET /replay/run/live >/dev/null
  sleep 3
done
[[ "${outcome}" == finished ]] || fail "the replay ended as \"${outcome}\" ($(sql "SELECT failure FROM replay_runs WHERE id = ${RUN_ID}")), want finished"
((changed == 0)) || fail "the limits wanted for the rack's GPUs changed ${changed} times of ${seen} during the replay: they were \"${rack_limits}\""
# Every limit the replay gave is for a GPU of the simulated side, and
# every limit the rack's loop gave in that time for a GPU of the rack.
read -r run_start run_end < <("${PSQL[@]}" -AtF' ' -c "SELECT extract(epoch FROM started_at), extract(epoch FROM ended_at) FROM replay_runs WHERE id = ${RUN_ID}")
side=$(sql "SELECT count(*) FROM decisions d WHERE d.site_id = 0 AND extract(epoch FROM d.decided_at) BETWEEN ${run_start} AND ${run_end}")
side_wrong=$(sql "SELECT count(*) FROM decisions d JOIN gpus g ON g.uuid = d.gpu_uuid JOIN nodes n ON n.id = g.node_id
  WHERE d.site_id = 0 AND n.site_id <> 0 AND extract(epoch FROM d.decided_at) BETWEEN ${run_start} AND ${run_end}")
rack_wrong=$(sql "SELECT count(*) FROM decisions d JOIN gpus g ON g.uuid = d.gpu_uuid JOIN nodes n ON n.id = g.node_id
  WHERE d.site_id = ${RACK_ID} AND n.site_id <> ${RACK_ID}")
rack_more=$(($(sql "SELECT count(*) FROM decisions WHERE site_id = ${RACK_ID}") - rack_decisions))
((side > 0 && side_wrong == 0 && rack_wrong == 0)) \
  || fail "during the replay the simulated side stored ${side} limits, ${side_wrong} of them for a GPU that is not its own; the rack has ${rack_wrong} limits for a GPU that is not its own"
expect "6: after the replay every GPU of \"${RACK_SITE}\" enforces the plan's limit" "${HALF_GPUS}" \
  "n.site_id = ${RACK_ID} AND n.limit_mode = 2 AND g.enforced_limit_mw = g.desired_limit_mw"
[[ "$(limits_of "${RACK_ID}")" == "${rack_limits}" ]] || fail "the rack's limits after the replay are \"$(limits_of "${RACK_ID}")\", and were \"${rack_limits}\""
code=$(status GET /results)
[[ "${code}" == 200 ]] || fail "GET /results after the replay: status ${code}, want 200"
status GET "${RACK}/live" >/dev/null
says "${RACK_SITE}" && says "Rack power" || fail "the rack's Live page after the replay: $(text | sed 's/.*Sign out//' | cut -c1-300)"
ok "6: the replay of ${DAY} ran to its end beside \"${RACK_SITE}\": it stored ${side} limits, all for the simulated side's GPUs; the limits wanted for the rack's GPUs were the same at each of ${seen} looks (${rack_more} more of its own stored), and are enforced"

echo "console-realsites: OK"
