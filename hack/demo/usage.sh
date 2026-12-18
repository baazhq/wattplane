#!/usr/bin/env bash
# Makes the use of the demo GPUs change over the day.
#
#   hack/demo/usage.sh mixed   remove the all-busy pods of
#                              deploy/kind/demo-workloads.yaml and apply the
#                              seven pods of demo-workloads-mixed.yaml
#   hack/demo/usage.sh run     until stopped, set each mixed pod's simulated
#                              use from the time at the site (the default)
#   hack/demo/usage.sh once    set each pod's use once, and print it
#   hack/demo/usage.sh check   apply the mixed pods, change one pod's use
#                              and time how long the GPU takes to report
#                              it, then put the all-busy pods back
#   hack/demo/usage.sh busy    remove the mixed pods and apply the all-busy
#                              pods again
#
# The time at the site is site_time of the simulator's /state, which is
# there while a replay runs. With no replay running nothing is changed: the
# pods keep the use they have.
#
#   pod            use over a day of site time
#   llm-server-1   100% from 08:00 to 22:00, 0% at night
#   llm-server-2   100% from 08:00 to 22:00, 0% at night
#   embeddings     100% all day
#   reserved       0% all day
#   finetune-1     100% all day
#   finetune-2     100% all day
#   notebook       100% from 10:00 to 12:00, 0% otherwise
#
# A pod's use is its annotation run.ai/simulated-gpu-utilization. The fake
# GPU operator takes a change of it on a running pod: its status updater
# works the use out again on every update of a pod, and its exporter
# reports the new value as soon as the node's topology changes. So the pods
# are annotated in place and never restarted.
#
# Needs kubectl, and the cluster up with its node agents (make kind-check).
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
# How often the site's time is read, in seconds. At the fastest replay, a
# day in five minutes, two seconds are ten minutes at the site.
EVERY="${WATTPLANE_USAGE_EVERY:-2}"
ANNOTATION=run.ai/simulated-gpu-utilization
BUSY_SET=deploy/kind/demo-workloads.yaml
MIXED_SET=deploy/kind/demo-workloads-mixed.yaml
# Each mixed pod, and the span of the site's day in which its use is 100%,
# as HHMM. Outside the span it is 0%. "never" is 0% all day.
SCHEDULE=(
  "llm-server-1 0800 2200"
  "llm-server-2 0800 2200"
  "embeddings 0000 2400"
  "reserved never"
  "finetune-1 0000 2400"
  "finetune-2 0000 2400"
  "notebook 1000 1200"
)
KCTL=(kubectl --context "kind-${CLUSTER}")
PSQL=("${KCTL[@]}" -n wattplane exec deployment/postgres -- psql -U wattplane -d wattplane)

fail() {
  echo "usage: FAILED: $1" >&2
  exit 1
}

# site_hhmm prints the time of day at the site as HHMM, or nothing while no
# replay runs. site_time is written on the site's own clock, so its hour
# and minute are the site's.
site_hhmm() {
  "${KCTL[@]}" get --raw /api/v1/namespaces/wattplane/services/wattplane-sim:8020/proxy/state 2>/dev/null \
    | sed -n 's/.*"site_time": *"[0-9-]*T\([0-9][0-9]\):\([0-9][0-9]\).*/\1\2/p'
}

# use_at POD HHMM prints the pod's use at that time of the site's day.
use_at() {
  local entry pod from to
  for entry in "${SCHEDULE[@]}"; do
    read -r pod from to <<<"${entry}"
    [[ "${pod}" == "$1" ]] || continue
    if [[ "${from}" != never ]] && ((10#$2 >= 10#${from} && 10#$2 < 10#${to})); then
      echo 100
    else
      echo 0
    fi
    return
  done
  fail "no pod $1 in the schedule"
}

# LAST is the use last set on each pod, so that a pod is annotated only
# when its use changes.
declare -A LAST=()

# set_all HHMM sets every pod's use for that time of the site's day.
set_all() {
  local entry pod want
  for entry in "${SCHEDULE[@]}"; do
    pod="${entry%% *}"
    want=$(use_at "${pod}" "$1")
    [[ "${LAST[${pod}]:-}" == "${want}" ]] && continue
    if "${KCTL[@]}" -n demo annotate pod "${pod}" --overwrite "${ANNOTATION}=${want}" >/dev/null; then
      LAST[${pod}]="${want}"
      echo "usage: ${1:0:2}:${1:2:2} at the site: ${pod} ${want}%"
    else
      echo "usage: could not set ${pod} to ${want}%; trying again" >&2
    fi
  done
}

mixed() {
  # Only the pods: deleting the file would delete the namespace too.
  "${KCTL[@]}" -n demo delete pod --ignore-not-found --wait=true \
    work-1 work-2 work-3 work-4 work-5 work-6 work-7 work-8 >/dev/null 2>&1 || true
  "${KCTL[@]}" apply -f "${MIXED_SET}" >/dev/null
  "${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 3m >/dev/null \
    || fail "the mixed pods are not all running"
  echo "usage: the mixed pods run: seven pods, one GPU with none"
}

busy() {
  "${KCTL[@]}" -n demo delete pod --ignore-not-found --wait=true \
    -l wattplane.baaz.dev/demo-set=mixed >/dev/null 2>&1 || true
  "${KCTL[@]}" apply -f "${BUSY_SET}" >/dev/null
  "${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 3m >/dev/null \
    || fail "the all-busy pods are not all running"
  echo "usage: the all-busy pods run again"
}

# reported POD prints the use the pod's GPU last reported, or nothing.
reported() {
  "${PSQL[@]}" -Atc "SELECT utilization_pct FROM gpus WHERE removed_at IS NULL
    AND pod_namespace = 'demo' AND pod_name = '$1' AND sampled_at > now() - interval '10 seconds'" 2>/dev/null || true
}

# follow POD USE sets the pod's use and waits up to a minute for its GPU to
# report it, and prints how long that took.
follow() {
  local started=${SECONDS} got=""
  "${KCTL[@]}" -n demo annotate pod "$1" --overwrite "${ANNOTATION}=$2" >/dev/null
  for _ in $(seq 1 60); do
    got=$(reported "$1")
    [[ "${got}" == "$2" ]] && break
    sleep 1
  done
  [[ "${got}" == "$2" ]] || fail "$1 was set to $2% and its GPU still reports '${got}'% after a minute"
  echo "usage: OK: $1 set to $2% on the running pod, reported by its GPU after $((SECONDS - started)) s"
}

check() {
  mixed
  # A pod that starts at 0%, raised and lowered again without a restart.
  local before after
  before=$("${KCTL[@]}" -n demo get pod notebook -o jsonpath='{.metadata.uid}')
  follow notebook 100
  follow notebook 0
  after=$("${KCTL[@]}" -n demo get pod notebook -o jsonpath='{.metadata.uid}')
  [[ "${before}" == "${after}" ]] || fail "the pod notebook was replaced"
  # The GPU with no pod reports no use and no pod.
  local empty
  empty=$("${PSQL[@]}" -Atc "SELECT count(*) FROM gpus WHERE removed_at IS NULL AND pod_name IS NULL
    AND utilization_pct = 0 AND sampled_at > now() - interval '10 seconds'")
  [[ "${empty}" == 1 ]] || fail "${empty} GPUs have no pod and no use, want 1"
  echo "usage: OK: one GPU has no pod and reports 0%"
  busy
}

case "${1:-run}" in
  mixed) mixed ;;
  busy) busy ;;
  check) check ;;
  once)
    now=$(site_hhmm)
    [[ -n "${now}" ]] || fail "no replay runs: the simulator's /state has no site_time"
    set_all "${now}"
    ;;
  run)
    echo "usage: following the time at the site every ${EVERY} s; stop with Ctrl-C"
    while true; do
      now=$(site_hhmm || true)
      [[ -n "${now}" ]] && set_all "${now}"
      sleep "${EVERY}"
    done
    ;;
  *)
    echo "usage: hack/demo/usage.sh [mixed|run|once|check|busy]" >&2
    exit 2
    ;;
esac
