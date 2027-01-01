#!/usr/bin/env bash
# The simulated fleets of the kind cluster, for hack/kind-up.sh and the
# checks under hack/demo. Sourced, not run, from the repository's root, with
# KCTL set to kubectl and its context.
#
# A fleet is a file of deploy/kind/fleets. The cluster keeps the one it was
# made with as the ConfigMap wattplane-fleet.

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
    echo "there is no fleet \"$1\". The fleets are: $(cd deploy/kind/fleets && ls ./*.env | sed 's|^\./||; s|\.env$||' | tr '\n' ' ')" >&2
    exit 2
  fi
  # shellcheck source=/dev/null
  source "${file}"
  FLEET_SERVERS="${SERVERS}"
  SERVERS="${servers:-${FLEET_SERVERS}}"
  if ! [[ "${SERVERS}" =~ ^[1-8]$ ]]; then
    echo "SERVERS is \"${SERVERS}\": want a number from 1 to 8" >&2
    exit 2
  fi
  if ((SERVERS % SERVERS_STEP != 0)); then
    echo "the ${FLEET} fleet takes its servers in steps of ${SERVERS_STEP}, so that the GPUs come in eights. SERVERS is ${SERVERS}." >&2
    exit 2
  fi
  GPU_NODES="${SERVERS}"
  WANT_GPUS=$((GPUS_PER_SERVER * SERVERS))
  # Each size of the sample sites, times the servers over the fleet's own.
  for name in GARAGE_LIMIT_W GARAGE_PEAK_W SOLAR_PV_W SOLAR_INVERTER_W SOLAR_BATTERY_WH \
    SOLAR_CHARGE_W SOLAR_DISCHARGE_W SOLAR_OWN_USE_W CHECK_RACK_KW CHECK_ROOM_AMPS CHECK_VENUE_AMPS \
    CHECK_LIVE_RACK_KW; do
    printf -v "${name}" '%d' $((${!name} * SERVERS / FLEET_SERVERS))
  done
  # What the servers and GPUs draw at their lowest and at full power.
  FLEET_LOWEST_W=$((SERVERS * NODE_BASE_W + WANT_GPUS * GPU_MIN_W))
  FLEET_FULL_W=$((SERVERS * NODE_BASE_W + WANT_GPUS * GPU_MAX_W))
  # At rest the simulator supplies more than the fleet can use.
  if ((FLEET_FULL_W < SMALL_SUPPLY_W)); then
    SIM_DATA="${SMALL_DATA}" SITE_SUPPLY_W="${SMALL_SUPPLY_W}"
  else
    SIM_DATA="${LARGE_DATA}" SITE_SUPPLY_W="${LARGE_SUPPLY_W}"
  fi
}

# cluster_fleet prints the fleet and the number of servers the cluster was
# made with, as "FLEET SERVERS". It prints nothing when no cluster answers
# or the cluster has no fleet yet. A cluster from before there were fleets
# has what l40s is now.
cluster_fleet() {
  local have workers
  have=$("${KCTL[@]}" -n wattplane get configmap wattplane-fleet \
    -o jsonpath='{.data.FLEET} {.data.SERVERS}' 2>/dev/null | grep -E '^[a-z0-9]+ [0-9]+$' || true)
  if [[ -z "${have}" ]] && "${KCTL[@]}" get namespace gpu-operator >/dev/null 2>&1; then
    workers=$("${KCTL[@]}" get nodes -l '!node-role.kubernetes.io/control-plane' --no-headers 2>/dev/null | wc -l | tr -d ' ')
    have="l40s ${workers}"
  fi
  echo "${have}"
}

# check_fleet NAME FLEET is the first step of a check. FLEET is the fleet
# the check was written for, or "any" for a check that takes every number
# from the fleet's file.
#
# When a cluster with another fleet is up, or with the fleet at another
# number of servers than its own, the check changes nothing and says so.
# Otherwise WATTPLANE_FLEET and WATTPLANE_SERVERS are set, so that a check
# that brings the cluster up brings its fleet up. A check for any fleet
# takes the fleet of the cluster that is up, or the default with none, and
# has the fleet's numbers loaded (load_fleet).
check_fleet() {
  local name="$1" want="$2" have
  have=$(cluster_fleet)
  if [[ "${want}" == any ]]; then
    if [[ -n "${have}" ]]; then
      load_fleet "${have% *}" "${have#* }"
    else
      load_fleet "${WATTPLANE_FLEET:-h100}" "${WATTPLANE_SERVERS:-}"
    fi
    export WATTPLANE_FLEET="${FLEET}" WATTPLANE_SERVERS="${SERVERS}"
    return 0
  fi
  if [[ -n "${have}" && "${have% *}" != "${want}" ]]; then
    echo "${name}: written for the ${want} fleet. This cluster has the ${have% *} fleet. Run make kind-down first." >&2
    exit 1
  fi
  local own
  own=$(sed -n 's/^SERVERS=//p' "deploy/kind/fleets/${want}.env")
  if [[ -n "${have}" && "${have#* }" != "${own}" ]]; then
    echo "${name}: written for the ${want} fleet with its ${own} servers. This cluster has ${have#* }. Run make kind-down first." >&2
    exit 1
  fi
  export WATTPLANE_FLEET="${want}" WATTPLANE_SERVERS=""
}
