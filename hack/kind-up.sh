#!/usr/bin/env bash
# The local kind cluster.
#
#   hack/kind-up.sh          create the cluster and install the site: the
#                            fake GPU operator, NVIDIA's nvml-mock, Postgres,
#                            the inventory manager, the mock inverter, the
#                            site controller and the web console. Then start
#                            the node agents and the mixed sample workloads
#                            (hack/demo/usage.sh mixed), so that a replay
#                            can start from the console with nothing else
#                            to set up. It ends by printing "make console"
#                            WATTPLANE_FLEET (make kind-up FLEET=l40s)
#                            names the simulated fleet, a file of
#                            deploy/kind/fleets: h100, the default, is 32
#                            H100 on four servers, and l40s is 8 L40S on
#                            two. WATTPLANE_SERVERS (make kind-up
#                            SERVERS=n), from 1 to 8, changes the number of
#                            servers, and the sample sites with it. A
#                            cluster keeps the fleet it was made with
#                            WATTPLANE_SEED_SITES=0 (make kind-up SEED=0)
#                            leaves out the console's two sample sites,
#                            "Apartment garage" and "Rooftop": the console
#                            then opens on New site. Sites that are there
#                            already stay
#   hack/kind-up.sh bare     the cluster and the site only, with no node
#                            agents and no workloads: those are then
#                            started by hand, with the commands this prints
#                            at its end (docs/demo.md)
#   hack/kind-up.sh agents   start the node agents of
#                            deploy/kind/wattplane.yaml, each with its mock
#                            BMC, unless agents run already
#   hack/kind-up.sh check    all of the above on the l40s fleet, then one
#                            use case checked end to end:
#
#   1. every GPU is in Postgres with a fresh reading, and every node's base
#      power is the one its BMC reports over Redfish;
#   2. GPU power follows the supply: the site controller reads the mock
#      inverter and decides limits, and the agents set them through NVML;
#   3. a setting changed while everything runs takes effect with no restart;
#   4. with the site controller stopped, every GPU falls to the safe limit,
#      and comes back when the controller does.
#
#   hack/kind-up.sh down     delete the cluster
#
# Only power is simulated: the supply, by the mock inverter, and each
# server's own draw, by DMTF's Redfish mockup server. Nothing writes limits,
# heartbeats or base power into the database by hand: they come from the
# site controller and the node agents.
#
# Needs docker, kind, kubectl and helm.
set -euo pipefail

cd "$(dirname "$0")/.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
# A release of github.com/run-ai/fake-gpu-operator.
FAKE_GPU_OPERATOR_VERSION="${FAKE_GPU_OPERATOR_VERSION:-0.2.1}"
# A release of NVIDIA's nvml-mock (github.com/NVIDIA/k8s-test-infra). It
# must be 0.5.0 or later: earlier ones cannot set a power limit.
NVML_MOCK_VERSION="${NVML_MOCK_VERSION:-0.9.0}"
# What the check makes each BMC report for a moment, to see the base power
# follow: PowerWatts of chassis 1U in the mockup DMTF's server ships,
# public-rackmount1.
BMC_OTHER_W=374
BMC_POWER_URL=http://127.0.0.1:8000/redfish/v1/Chassis/1U/EnvironmentMetrics
KCTL=(kubectl --context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

HELM=(helm --kube-context "kind-${CLUSTER}")
# The DaemonSet of the manifest's node agents, and the one the console's
# install command makes (its release is wattplane-agent).
AGENTS=wattplane-node-agent
CHART_AGENTS=wattplane-agent
AGENT_LABEL=wattplane.baaz.dev/component=node-agent

# 0 leaves out the two sites the console makes when there is none.
SEED_SITES="${WATTPLANE_SEED_SITES:-1}"
COMMAND="${1:-up}"
case "${COMMAND}" in
  up | bare | agents | check) ;;
  down)
    kind delete cluster --name "${CLUSTER}"
    exit 0
    ;;
  *)
    echo "kind-up: unknown command \"${COMMAND}\": want nothing, bare, agents, check or down" >&2
    exit 2
    ;;
esac

for tool in docker kind kubectl helm; do
  command -v "${tool}" >/dev/null || { echo "kind-up: ${tool} is not installed" >&2; exit 1; }
done

# The fleet the check was written for.
CHECK_FLEET=l40s
# The scenarios the simulator serves with no replay running: the file of a
# 10 kW inverter, and the same inverter 6.3 times the size for a fleet that
# draws more. Both are in the image, with what they supply at rest.
SMALL_DATA=/etc/wattplane/sunspec-mock.yaml
SMALL_SUPPLY_W=10000
LARGE_DATA=/etc/wattplane/sunspec-mock-large.yaml
LARGE_SUPPLY_W=63000

# load_fleet NAME [SERVERS] reads the fleet's file and sizes the sample
# sites for that number of servers: the fleet's own when none is given.
load_fleet() {
  local file="deploy/kind/fleets/$1.env" servers="${2:-}" name
  if [[ ! -f "${file}" ]]; then
    echo "kind-up: there is no fleet \"$1\". The fleets are: $(cd deploy/kind/fleets && ls ./*.env | sed 's|^\./||; s|\.env$||' | tr '\n' ' ')" >&2
    exit 2
  fi
  # shellcheck source=/dev/null
  source "${file}"
  FLEET_SERVERS="${SERVERS}"
  SERVERS="${servers:-${FLEET_SERVERS}}"
  if ! [[ "${SERVERS}" =~ ^[1-8]$ ]]; then
    echo "kind-up: SERVERS is \"${SERVERS}\": want a number from 1 to 8" >&2
    exit 2
  fi
  if ((SERVERS % SERVERS_STEP != 0)); then
    echo "kind-up: the ${FLEET} fleet takes its servers in steps of ${SERVERS_STEP}, so that the GPUs come in eights. SERVERS is ${SERVERS}." >&2
    exit 2
  fi
  GPU_NODES="${SERVERS}"
  WANT_GPUS=$((GPUS_PER_SERVER * SERVERS))
  # Each size of the sample sites, times the servers over the fleet's own.
  for name in GARAGE_LIMIT_W GARAGE_PEAK_W SOLAR_PV_W SOLAR_INVERTER_W SOLAR_BATTERY_WH \
    SOLAR_CHARGE_W SOLAR_DISCHARGE_W SOLAR_OWN_USE_W; do
    printf -v "${name}" '%d' $((${!name} * SERVERS / FLEET_SERVERS))
  done
  # What the servers and GPUs draw at full power.
  FULL_W=$((SERVERS * NODE_BASE_W + WANT_GPUS * GPU_MAX_W))
  # At rest the simulator supplies more than the fleet can use.
  if ((FULL_W < SMALL_SUPPLY_W)); then
    SIM_DATA="${SMALL_DATA}" SITE_SUPPLY_W="${SMALL_SUPPLY_W}"
  else
    SIM_DATA="${LARGE_DATA}" SITE_SUPPLY_W="${LARGE_SUPPLY_W}"
  fi
}

# cluster_fleet prints the fleet and the number of servers the cluster was
# made with, as "FLEET SERVERS", or nothing when it keeps no record.
cluster_fleet() {
  "${KCTL[@]}" -n wattplane get configmap wattplane-fleet \
    -o jsonpath='{.data.FLEET} {.data.SERVERS}' 2>/dev/null | grep -E '^[a-z0-9]+ [0-9]+$' || true
}

HAVE_CLUSTER=""
kind get clusters 2>/dev/null | grep -qx "${CLUSTER}" && HAVE_CLUSTER=1
HAVE_FLEET=""
[[ -n "${HAVE_CLUSTER}" ]] && HAVE_FLEET=$(cluster_fleet)

WANT_FLEET="${WATTPLANE_FLEET:-}"
WANT_SERVERS="${WATTPLANE_SERVERS:-}"
if [[ "${COMMAND}" == check ]]; then
  if [[ -n "${WANT_FLEET}" && "${WANT_FLEET}" != "${CHECK_FLEET}" ]]; then
    echo "kind-up: the check is written for the ${CHECK_FLEET} fleet. Run it without FLEET, or with FLEET=${CHECK_FLEET}." >&2
    exit 2
  fi
  WANT_FLEET="${CHECK_FLEET}" WANT_SERVERS=""
elif [[ "${COMMAND}" == agents && -z "${WANT_FLEET}" && -n "${HAVE_FLEET}" ]]; then
  # The agents of the cluster that is up, whatever its fleet.
  WANT_FLEET="${HAVE_FLEET% *}" WANT_SERVERS="${HAVE_FLEET#* }"
fi
load_fleet "${WANT_FLEET:-h100}" "${WANT_SERVERS}"

# A cluster keeps the fleet it was made with: on another one nothing is
# changed.
if [[ -n "${HAVE_CLUSTER}" ]]; then
  if [[ -z "${HAVE_FLEET}" ]]; then
    WORKERS=$("${KCTL[@]}" get nodes -l '!node-role.kubernetes.io/control-plane' --no-headers 2>/dev/null | wc -l | tr -d ' ')
    if "${KCTL[@]}" get namespace gpu-operator >/dev/null 2>&1; then
      # A cluster from before there were fleets: it has what l40s is now.
      HAVE_FLEET="l40s ${WORKERS}"
    elif [[ "${WORKERS}" != "${SERVERS}" ]]; then
      echo "kind-up: this cluster has ${WORKERS} workers and the ${FLEET} fleet needs ${SERVERS}. Run make kind-down first." >&2
      exit 1
    fi
  fi
  if [[ -n "${HAVE_FLEET}" && "${HAVE_FLEET}" != "${FLEET} ${SERVERS}" ]]; then
    if [[ "${COMMAND}" == check ]]; then
      echo "kind-up: the check is written for the ${CHECK_FLEET} fleet. This cluster has the ${HAVE_FLEET% *} fleet with ${HAVE_FLEET#* } servers. Run make kind-down first." >&2
    else
      echo "kind-up: this cluster has the ${HAVE_FLEET% *} fleet with ${HAVE_FLEET#* } servers. Run make kind-down first." >&2
    fi
    exit 1
  fi
fi

# kind_config prints the kind configuration: a control plane and one worker
# for each server.
kind_config() {
  echo "kind: Cluster"
  echo "apiVersion: kind.x-k8s.io/v1alpha4"
  echo "nodes:"
  echo "  - role: control-plane"
  for _ in $(seq 1 "${SERVERS}"); do
    echo "  - role: worker"
  done
}

# record_fleet keeps the fleet in the cluster, as the ConfigMap
# wattplane-fleet: what the cluster was made with, and where each mock BMC
# takes its base power from.
record_fleet() {
  "${KCTL[@]}" create namespace wattplane --dry-run=client -o yaml | "${KCTL[@]}" apply -f - >/dev/null
  "${KCTL[@]}" -n wattplane create configmap wattplane-fleet --dry-run=client -o yaml \
    --from-literal=FLEET="${FLEET}" --from-literal=SERVERS="${SERVERS}" \
    --from-literal=GPUS="${WANT_GPUS}" --from-literal=GPUS_PER_SERVER="${GPUS_PER_SERVER}" \
    --from-literal=GPU_PRODUCT="${GPU_PRODUCT}" \
    --from-literal=GPU_MIN_W="${GPU_MIN_W}" --from-literal=GPU_MAX_W="${GPU_MAX_W}" \
    --from-literal=NODE_BASE_W="${NODE_BASE_W}" \
    --from-literal=GARAGE_LIMIT_W="${GARAGE_LIMIT_W}" --from-literal=GARAGE_PEAK_W="${GARAGE_PEAK_W}" \
    --from-literal=SOLAR_PV_W="${SOLAR_PV_W}" --from-literal=SOLAR_INVERTER_W="${SOLAR_INVERTER_W}" \
    --from-literal=SOLAR_BATTERY_WH="${SOLAR_BATTERY_WH}" \
    | "${KCTL[@]}" apply -f - >/dev/null
}

# manifest prints deploy/kind/wattplane.yaml with the fleet's numbers in
# place of the l40s ones the file holds: the simulator's site in its four
# config files, the scenarios it rests on, and the sample garage.
manifest() {
  sed -E \
    -e "s|^( +rated_ac_w:) .*|\1 ${SOLAR_INVERTER_W}|" \
    -e "s|^( +pv_peak_w:) .*|\1 ${SOLAR_PV_W}|" \
    -e "s|^( +own_use_w:) .*|\1 ${SOLAR_OWN_USE_W}|" \
    -e "s|^( +capacity_wh:) .*|\1 ${SOLAR_BATTERY_WH}|" \
    -e "s|^( +max_charge_w:) .*|\1 ${SOLAR_CHARGE_W}|" \
    -e "s|^( +max_discharge_w:) .*|\1 ${SOLAR_DISCHARGE_W}|" \
    -e "s|^( +demo_garage_limit_w:) .*|\1 ${GARAGE_LIMIT_W}|" \
    -e "s|^( +demo_garage_peak_w:) .*|\1 ${GARAGE_PEAK_W}|" \
    -e "s|^( +data:) ${SMALL_DATA}\$|\1 ${SIM_DATA}|" \
    deploy/kind/wattplane.yaml
}

# wait_fleet waits, for up to three minutes, until every GPU of the fleet
# has reported with the fleet's range of limits.
wait_fleet() {
  local got=""
  for _ in $(seq 1 90); do
    got=$("${PSQL[@]}" -AtF' ' -c "SELECT count(*), count(*) FILTER (WHERE min_limit_mw = ${GPU_MIN_W} * 1000
      AND max_limit_mw = ${GPU_MAX_W} * 1000) FROM gpus WHERE removed_at IS NULL" 2>/dev/null || true)
    [[ "${got}" == "${WANT_GPUS} ${WANT_GPUS}" ]] && break
    sleep 2
  done
  if [[ "${got}" != "${WANT_GPUS} ${WANT_GPUS}" ]]; then
    "${PSQL[@]}" -c "SELECT n.name AS node, g.gpu_index, g.model, g.min_limit_mw, g.max_limit_mw
      FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 2" >&2 || true
    echo "kind-up: FAILED: want ${WANT_GPUS} GPUs, each with limits from ${GPU_MIN_W} to ${GPU_MAX_W} W" >&2
    exit 1
  fi
  echo "kind-up: OK: ${WANT_GPUS} GPUs have reported, each with limits from ${GPU_MIN_W} to ${GPU_MAX_W} W"
}

# wait_base_power waits until every row of nodes has the base power its
# mock BMC starts with, read from the BMC, for up to three minutes.
wait_base_power() {
  local got=""
  for _ in $(seq 1 90); do
    got=$("${PSQL[@]}" -AtF' ' -c "SELECT count(*), count(*) FILTER (WHERE base_power_source = 2
      AND base_power_mw = ${NODE_BASE_W} * 1000) FROM nodes" 2>/dev/null || true)
    [[ "${got}" == "${GPU_NODES} ${GPU_NODES}" ]] && break
    sleep 2
  done
  "${PSQL[@]}" -c \
    "SELECT name AS node, base_power_mw, total_power_mw, base_power_source FROM nodes ORDER BY 1"
  if [[ "${got}" != "${GPU_NODES} ${GPU_NODES}" ]]; then
    echo "kind-up: FAILED: want ${GPU_NODES} nodes, each with a base power of ${NODE_BASE_W} W from its BMC" >&2
    "${KCTL[@]}" -n wattplane get pods -o wide >&2 || true
    exit 1
  fi
  echo "kind-up: OK: every node reports a base power of ${NODE_BASE_W} W, read from its BMC"
}

# up creates the cluster and installs the site, with no node agents.
up() {
  local node ds
  echo "== The ${FLEET} fleet: ${WANT_GPUS} GPUs of ${GPU_MIN_W} to ${GPU_MAX_W} W on ${SERVERS} servers of ${NODE_BASE_W} W"
  if [[ -z "${HAVE_CLUSTER}" ]]; then
    kind_config | kind create cluster --name "${CLUSTER}" --config -
  fi
  record_fleet

  echo "== Fake GPU operator ${FAKE_GPU_OPERATOR_VERSION}"
  for node in $("${KCTL[@]}" get nodes -l '!node-role.kubernetes.io/control-plane' -o name); do
    "${KCTL[@]}" label --overwrite "${node}" run.ai/simulated-gpu-node-pool=default
  done
  "${HELM[@]}" upgrade -i gpu-operator \
    oci://ghcr.io/run-ai/fake-gpu-operator/fake-gpu-operator \
    --namespace gpu-operator --create-namespace \
    --version "${FAKE_GPU_OPERATOR_VERSION}" \
    -f deploy/kind/fake-gpu-operator-values.yaml \
    --set "topology.nodePools.default.gpuProduct=${GPU_PRODUCT}" \
    --set "topology.nodePools.default.gpuCount=${GPUS_PER_SERVER}" \
    --set "topology.nodePools.default.gpuMemory=${GPU_MEMORY_MIB}" \
    --wait --timeout 5m

  echo "== nvml-mock ${NVML_MOCK_VERSION}"
  "${HELM[@]}" upgrade -i nvml-mock \
    oci://ghcr.io/nvidia/k8s-test-infra/chart/nvml-mock \
    --namespace nvml-mock --create-namespace \
    --version "${NVML_MOCK_VERSION}" \
    -f deploy/kind/nvml-mock-values.yaml \
    --set "gpu.profile=${NVML_PROFILE}" --set "gpu.count=${GPUS_PER_SERVER}" \
    --wait --timeout 5m
  "${KCTL[@]}" -n nvml-mock rollout status daemonset/nvml-mock --timeout 3m

  echo "== wattplane image"
  docker build -t wattplane:dev .
  kind load docker-image wattplane:dev --name "${CLUSTER}"

  echo "== wattplane"
  # Everything of the manifest but the node agents.
  manifest | "${KCTL[@]}" apply -f - -l "${AGENT_LABEL/=/!=}"
  if [[ "${SEED_SITES}" == 0 ]]; then
    # The manifest has the console make two sites when there is none.
    "${KCTL[@]}" -n wattplane get configmap wattplane-console -o yaml \
      | sed 's/seed_demo_sites: true/seed_demo_sites: false/' \
      | "${KCTL[@]}" apply -f - >/dev/null
    echo "kind-up: the console makes no sample sites (WATTPLANE_SEED_SITES=0)"
  fi
  "${KCTL[@]}" -n wattplane rollout status deployment/postgres --timeout 3m
  # Restart everything so a rerun picks up a rebuilt image.
  "${KCTL[@]}" -n wattplane rollout restart deployment/wattplane-inventory-manager
  "${KCTL[@]}" -n wattplane rollout status deployment/wattplane-inventory-manager --timeout 3m
  "${KCTL[@]}" -n wattplane rollout restart deployment/wattplane-sim deployment/wattplane-controller \
    deployment/wattplane-console
  "${KCTL[@]}" -n wattplane rollout status deployment/wattplane-sim --timeout 3m
  "${KCTL[@]}" -n wattplane rollout status deployment/wattplane-controller --timeout 3m
  "${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m
  # Agents started earlier keep running, on the rebuilt image.
  for ds in "${AGENTS}" "${CHART_AGENTS}"; do
    if "${KCTL[@]}" -n wattplane get daemonset "${ds}" >/dev/null 2>&1; then
      "${KCTL[@]}" -n wattplane rollout restart "daemonset/${ds}"
      "${KCTL[@]}" -n wattplane rollout status "daemonset/${ds}" --timeout 3m
    fi
  done
}

# agents starts the manifest's node agents, unless agents run already: the
# manifest's or those of the console's install command.
agents() {
  local ds
  for ds in "${AGENTS}" "${CHART_AGENTS}"; do
    if "${KCTL[@]}" -n wattplane get daemonset "${ds}" >/dev/null 2>&1; then
      "${KCTL[@]}" -n wattplane rollout status "daemonset/${ds}" --timeout 3m
      return 0
    fi
  done
  echo "== node agents"
  "${KCTL[@]}" apply -f deploy/kind/wattplane.yaml -l "${AGENT_LABEL}"
  "${KCTL[@]}" -n wattplane rollout status "daemonset/${AGENTS}" --timeout 5m
}

# next_steps prints what is left to do by hand.
next_steps() {
  local k="kubectl --context kind-${CLUSTER}"
  cat <<EOF

kind-up: OK: the cluster is up with the site installed. No node agents and no workloads run.

Start the node agents, one on each GPU node with its mock BMC:
  ${k} apply -f deploy/kind/wattplane.yaml -l ${AGENT_LABEL}
  ${k} -n wattplane rollout status daemonset/${AGENTS}

Start the workloads, one pod on each of the ${WANT_GPUS} GPUs:
  hack/demo/usage.sh busy

Open the console (Ctrl-C stops it):
  make console

docs/demo.md has the rest: stopping them again, the agents through the
console's install command, the mixed workloads and what to look at.
EOF
}

case "${COMMAND}" in
  up)
    up
    agents
    wait_base_power
    wait_fleet
    echo "== sample workloads"
    hack/demo/usage.sh mixed
    cat <<EOF

kind-up: OK: the cluster is up with the ${FLEET} fleet, the site, the node agents and the sample workloads.

Open the console:
  make console
EOF
    if [[ "${SEED_SITES}" == 0 ]]; then
      echo
      echo "No sample sites were made: the console opens on New site."
    fi
    exit 0
    ;;
  bare)
    up
    next_steps
    exit 0
    ;;
  agents)
    agents
    wait_base_power
    wait_fleet
    exit 0
    ;;
esac

# check: the cluster, the site and the agents, then the use case.
up
agents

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
show_nodes() {
  "${PSQL[@]}" -c \
    "SELECT name AS node, base_power_mw, total_power_mw, base_power_source, base_power_read_at FROM nodes ORDER BY 1"
}
# bmc_power WATTS makes every node's BMC report WATTS for its server.
bmc_power() {
  local pod
  for pod in $("${KCTL[@]}" -n wattplane get pods -l app=wattplane-node-agent -o name); do
    "${KCTL[@]}" -n wattplane exec "${pod}" -c redfish-mock -- \
      curl -fsS -o /dev/null -X PATCH -H 'Content-Type: application/json' \
      -d "{\"PowerWatts\": {\"Reading\": $1}}" "${BMC_POWER_URL}"
  done
}
# expect_base_power WATTS waits until every node's base power in Postgres
# is WATTS, from a BMC reading taken in the last 10 seconds.
expect_base_power() {
  local got=0
  echo "== Check: base power of every node is $1 W, read from its BMC"
  for _ in $(seq 1 60); do
    got=$("${PSQL[@]}" -Atc "SELECT count(*) FROM nodes WHERE base_power_source = 2
      AND base_power_mw = $1 * 1000 AND total_power_mw = $1 * 1000
      AND base_power_read_at > now() - interval '10 seconds'" 2>/dev/null || echo 0)
    [[ "${got}" == "${GPU_NODES}" ]] && break
    sleep 2
  done
  show_nodes
  [[ "${got}" == "${GPU_NODES}" ]] || fail "base power of $1 W from the BMC: true of ${got} nodes, want ${GPU_NODES}"
  echo "kind-up: OK: base power of every node is $1 W, read from its BMC"
}
show_gpus() {
  "${PSQL[@]}" -c \
    "SELECT n.name AS node, g.gpu_index, g.min_limit_mw, g.max_limit_mw, g.desired_limit_mw, g.enforced_limit_mw
       FROM gpus g JOIN nodes n ON n.id = g.node_id WHERE g.removed_at IS NULL ORDER BY 1, 2"
}
fail() {
  echo "kind-up: FAILED: $1" >&2
  show_gpus >&2 || true
  show_nodes >&2 || true
  "${PSQL[@]}" -c "SELECT key, value FROM settings ORDER BY 1" >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-controller --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs daemonset/wattplane-node-agent -c node-agent --tail 20 >&2 || true
  "${KCTL[@]}" -n wattplane logs daemonset/wattplane-node-agent -c redfish-mock --tail 10 >&2 || true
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

# A rerun starts from the same place as a first run. The checks below count
# on every GPU getting the same limit, so the sample workloads make kind-up
# starts, with their firm and flexible pods, are removed first.
"${KCTL[@]}" delete --ignore-not-found --wait \
  -f deploy/kind/demo-workloads-mixed.yaml -f deploy/kind/demo-workloads.yaml >/dev/null
settings controller.margin= gpu.safe_limit=
scenario midday_surplus
# Read the BMCs every 2 seconds, not every 10, so the checks below see a
# change quickly. A setting, like every timing.
settings agent.base_power_poll_interval=2s

expect_gpus "${WANT_GPUS} GPUs in Postgres, each with a fresh reading" "true"

# Base power comes from the BMC. Each agent reads its server's power over
# Redfish and reports it. The GPUs' power is simulated, so the BMC's reading
# counts none of it and is the base power as it is. Each BMC reports
# NODE_BASE_W from its start. Then every BMC is told to report another
# power, as a server's draw moves with its CPUs and fans, the inventory
# follows, and every BMC is set back.
expect_base_power "${NODE_BASE_W}"
bmc_power "${BMC_OTHER_W}"
expect_base_power "${BMC_OTHER_W}"
bmc_power "${NODE_BASE_W}"
expect_base_power "${NODE_BASE_W}"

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
"${KCTL[@]}" -n wattplane logs daemonset/wattplane-node-agent -c node-agent --tail 15 || true
echo "kind-up: OK: base power comes from the BMC; limits follow the supply and the settings, and fall to the safe limit, set through NVML"
echo "kind-up: the sample workloads were removed for the check. hack/demo/usage.sh mixed puts them back."
