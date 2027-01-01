#!/usr/bin/env bash
# Makes the use of the demo GPUs change over the day.
#
#   hack/demo/usage.sh mixed   remove the all-busy pods and apply the mixed
#                              pods: the seven of
#                              deploy/kind/demo-workloads-mixed.yaml once
#                              for every 8 GPUs of the cluster's fleet
#   hack/demo/usage.sh run     until stopped, set each mixed pod's simulated
#                              use from the time at the site (the default)
#   hack/demo/usage.sh once    set each pod's use once, and print it
#   hack/demo/usage.sh check   apply the mixed pods, change one pod's use
#                              and time how long the GPU takes to report
#                              it, then put the all-busy pods back
#   hack/demo/usage.sh busy    remove the mixed pods and apply the all-busy
#                              pods again: one for every GPU, half of them
#                              firm and half flexible, as in
#                              deploy/kind/demo-workloads.yaml
#
# The number of GPUs is the cluster's fleet's, from the ConfigMap
# wattplane-fleet hack/kind-up.sh makes: 8 when there is none. Every 8 GPUs
# get one more copy of the mixed pods. The first copy has the names below.
# Copy n has llm-server-(2n-1), llm-server-2n, embeddings-n, reserved-n,
# finetune-(2n-1), finetune-2n and notebook-n. Each pod carries its span of
# use as the label wattplane.baaz.dev/demo-use, and the script finds its
# pods by that label and by wattplane.baaz.dev/demo-set, not by name.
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
SET_LABEL=wattplane.baaz.dev/demo-set
USE_LABEL=wattplane.baaz.dev/demo-use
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

# The cluster's GPUs, and the copies of the mixed pods they take.
GPUS=$("${KCTL[@]}" -n wattplane get configmap wattplane-fleet -o jsonpath='{.data.GPUS}' 2>/dev/null || true)
[[ "${GPUS}" =~ ^[0-9]+$ ]] || GPUS=8
COPIES=$((GPUS / 8))

# pod NAME CLASS SET SPAN USE prints one sample pod. SPAN is the span of
# the site's day in which a mixed pod's use is 100%, as HHMM-HHMM, or
# "never". USE is the use the pod starts with.
pod() {
  cat <<EOF
---
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: demo
  labels:
    wattplane.baaz.dev/class: $2
    ${SET_LABEL}: $3
    ${USE_LABEL}: "$4"
  annotations:
    ${ANNOTATION}: "$5"
spec:
  terminationGracePeriodSeconds: 1
  containers:
    - name: work
      image: busybox:1.37
      command: ["sleep", "infinity"]
      resources:
        limits:
          nvidia.com/gpu: 1
EOF
}

namespace() {
  printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: demo\n'
}

# mixed_set prints the mixed pods: for every 8 GPUs, four firm pods and
# three flexible ones, and one GPU with none.
mixed_set() {
  local c n
  namespace
  for c in $(seq 1 "${COPIES}"); do
    n=""
    ((c > 1)) && n="-${c}"
    pod "llm-server-$((2 * c - 1))" firm mixed 0800-2200 100
    pod "llm-server-$((2 * c))" firm mixed 0800-2200 100
    pod "embeddings${n}" firm mixed 0000-2400 100
    pod "reserved${n}" firm mixed never 0
    pod "finetune-$((2 * c - 1))" flexible mixed 0000-2400 100
    pod "finetune-$((2 * c))" flexible mixed 0000-2400 100
    pod "notebook${n}" flexible mixed 1000-1200 0
  done
}

# busy_set prints the all-busy pods: one for every GPU, the first half
# firm and the second half flexible.
busy_set() {
  local i class
  namespace
  for i in $(seq 1 "${GPUS}"); do
    class=firm
    ((i > GPUS / 2)) && class=flexible
    pod "work-${i}" "${class}" busy 0000-2400 100
  done
}

# SCHEDULE holds each mixed pod that runs and its span, as "POD SPAN".
SCHEDULE=()
schedule() {
  mapfile -t SCHEDULE < <("${KCTL[@]}" -n demo get pods -l "${SET_LABEL}=mixed" \
    -o jsonpath="{range .items[*]}{.metadata.name} {.metadata.labels.wattplane\.baaz\.dev/demo-use}{'\n'}{end}" \
    | grep -E '^[^ ]+ [^ ]+$' || true)
  [[ "${#SCHEDULE[@]}" -gt 0 ]] || fail "no mixed pods run: start them with hack/demo/usage.sh mixed"
}

# use_of SPAN HHMM prints the use of a pod with that span at that time of
# the site's day.
use_of() {
  local from="${1%-*}" to="${1#*-}"
  if [[ "$1" != never ]] && ((10#$2 >= 10#${from} && 10#$2 < 10#${to})); then
    echo 100
  else
    echo 0
  fi
}

# LAST is the use last set on each pod, so that a pod is annotated only
# when its use changes.
declare -A LAST=()

# set_all HHMM sets every pod's use for that time of the site's day.
set_all() {
  local entry pod want
  for entry in "${SCHEDULE[@]}"; do
    pod="${entry%% *}"
    want=$(use_of "${entry#* }" "$1")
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
  # Only the pods: the namespace stays.
  "${KCTL[@]}" -n demo delete pod --ignore-not-found --wait=true \
    -l "${SET_LABEL}!=mixed" >/dev/null 2>&1 || true
  mixed_set | "${KCTL[@]}" apply -f - >/dev/null
  "${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 5m >/dev/null \
    || fail "the mixed pods are not all running"
  echo "usage: the mixed pods run: $((7 * COPIES)) pods, ${COPIES} of the ${GPUS} GPUs with none"
}

busy() {
  "${KCTL[@]}" -n demo delete pod --ignore-not-found --wait=true \
    -l "${SET_LABEL}=mixed" >/dev/null 2>&1 || true
  busy_set | "${KCTL[@]}" apply -f - >/dev/null
  "${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 5m >/dev/null \
    || fail "the all-busy pods are not all running"
  echo "usage: the all-busy pods run again: ${GPUS} pods"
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
  # One GPU of every 8 has no pod, and reports no use and no pod.
  local empty
  empty=$("${PSQL[@]}" -Atc "SELECT count(*) FROM gpus WHERE removed_at IS NULL AND pod_name IS NULL
    AND utilization_pct = 0 AND sampled_at > now() - interval '10 seconds'")
  [[ "${empty}" == "${COPIES}" ]] || fail "${empty} GPUs have no pod and no use, want ${COPIES}"
  echo "usage: OK: ${COPIES} of the ${GPUS} GPUs have no pod and report 0%"
  busy
}

case "${1:-run}" in
  mixed) mixed ;;
  busy) busy ;;
  check)
    # Written for the l40s fleet: it looks for that fleet's seven pods.
    # shellcheck source=hack/fleet.sh
    source hack/fleet.sh
    check_fleet usage l40s
    check
    ;;
  once)
    now=$(site_hhmm)
    [[ -n "${now}" ]] || fail "no replay runs: the simulator's /state has no site_time"
    schedule
    set_all "${now}"
    ;;
  run)
    schedule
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
