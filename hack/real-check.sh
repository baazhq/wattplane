#!/usr/bin/env bash
# The first-run check on real GPUs: five steps against a real cluster that
# has both charts installed (docs/install.md), each printing pass or fail
# with its numbers.
#
#   1. Read       every GPU reports its model, a limit range that came
#                 from the driver, the limit it enforces and its power
#                 draw, and the pod on it where there is one
#   2. Recommend  with the simulator's supply taken away (scenario
#                 at_reserve), a recommendation is stored for every GPU,
#                 and no GPU's enforced limit changes for 30 seconds
#   3. Set        with agent.limit_mode=autonomous, every GPU enforces the
#                 wanted limit within two report intervals
#   4. Fail safe  still setting limits, with the supply back and then the
#                 site controller stopped: every GPU is at its safe limit
#                 within inventory.limits_valid_for plus one report
#                 interval
#   5. Restore    with agent.limit_mode=restore, every GPU is back at its
#                 default limit
#
# THIS CHANGES THE POWER LIMIT OF EVERY GPU OF THE INSTALLATION for a few
# minutes: down to the lowest limit each accepts in step 3, and to its safe
# limit in step 4. It ends with the site controller running, the supply
# back and agent.limit_mode=recommend, whether it passed or failed, and
# with every limit at its default if step 5 passed.
#
# It refuses to start when any server reports simulated power: a local
# cluster with fake GPUs has "make kind-check".
#
# It writes out/real-check/report.txt: the date, the cluster, each GPU's
# model and driver version, and the five results, on a pass and on a fail.
#
# With agents that run with the test-only key test_report_real_power it
# prints this line first, and writes it as the first line of the report:
# "TEST SWITCH: these GPUs are simulated and report their power as real.
# This is not a run on real GPUs."
#
#   WATTPLANE_NAMESPACE   the namespace of the wattplane-server chart (wattplane)
#   WATTPLANE_RELEASE     its release (wattplane)
#   KUBE_CONTEXT          the kubectl context (the current one)
#
# About 3 minutes. Needs kubectl with access to the cluster.
set -euo pipefail

cd "$(dirname "$0")/.."

NS="${WATTPLANE_NAMESPACE:-wattplane}"
RELEASE="${WATTPLANE_RELEASE:-wattplane}"
KCTL=(kubectl)
[[ -n "${KUBE_CONTEXT:-}" ]] && KCTL+=(--context "${KUBE_CONTEXT}")
KCTL+=(-n "${NS}")
OUT="out/real-check"
REPORT="${OUT}/report.txt"

# Seconds a step may take over its limit: the time a set limit takes to
# be read back and to reach the inventory manager.
GRACE=1

WORK=$(mktemp -d)
STARTED=""
SCENARIO=""
FAILED=0
TEST_SWITCH=""
RESULTS=()

# ctl runs wattplane-ctl beside the inventory manager, and sim beside the
# simulator.
ctl() {
  "${KCTL[@]}" exec "deployment/${RELEASE}-inventory-manager" -- /usr/local/bin/wattplane-ctl "$@"
}
sim() {
  "${KCTL[@]}" exec "deployment/${RELEASE}-sim" -- /usr/local/bin/wattplane-ctl scenario "$@"
}
# gpus leaves every GPU in ${WORK}/gpus, one tab-separated line each,
# without the line of column names. The columns:
#   1 cluster  2 node  3 reporting  4 simulated  5 can set  6 mode
#   7 driver  8 GPU  9 UUID  10 model  11 range from  12 min W  13 max W
#   14 default W  15 safe W  16 enforced W  17 wanted W  18 draw W
#   19 recommended W  20 pod  21 limit error  22 test switch
gpus() {
  ctl gpus >"${WORK}/gpus.all" || return 1
  tail -n +2 "${WORK}/gpus.all" >"${WORK}/gpus"
}
count() {
  awk -F'\t' "$1 { n++ } END { print n + 0 }" "${WORK}/gpus"
}
# seconds prints a duration such as 2s, 500ms or 1m30s in seconds.
seconds() {
  awk -v d="$1" 'BEGIN {
    t = 0
    while (match(d, /^[0-9.]+(ms|h|m|s)/)) {
      part = substr(d, 1, RLENGTH); d = substr(d, RLENGTH + 1)
      n = part + 0
      if (part ~ /ms$/) t += n / 1000
      else if (part ~ /h$/) t += n * 3600
      else if (part ~ /m$/) t += n * 60
      else t += n
    }
    print t
  }'
}
# setting prints the value a setting has now: the stored one, or what the
# programs use without one.
setting() {
  awk -v key="$1" '$1 == key {
    if ($2 != "-") { print $2; exit }
    line = $0
    if (match(line, /\([^)]*\)/)) { print substr(line, RSTART + 1, RLENGTH - 2); exit }
    print $3; exit
  }' "${WORK}/settings"
}
# slowest prints the seconds of the "slowest" line await ends with.
slowest() {
  awk '/^slowest / { print $2 }' "$1"
}
le() {
  awk -v a="$1" -v b="$2" 'BEGIN { exit !(a <= b) }'
}
result() {
  local step="$1" verdict="$2" text="$3"
  [[ "${verdict}" == "pass" ]] || FAILED=1
  RESULTS+=("$(printf '%-12s %-5s %s' "${step}" "${verdict}" "${text}")")
  echo "real-check: ${step}: ${verdict}: ${text}"
}
controller_replicas() {
  "${KCTL[@]}" scale "deployment/${RELEASE}-controller" --replicas "$1" >/dev/null
  if [[ "$1" == "0" ]]; then
    for _ in $(seq 1 60); do
      [[ -z "$("${KCTL[@]}" get "deployment/${RELEASE}-controller" -o jsonpath='{.status.replicas}')" ]] && return 0
      sleep 1
    done
    return 1
  fi
  "${KCTL[@]}" rollout status "deployment/${RELEASE}-controller" --timeout 3m >/dev/null
}

write_report() {
  mkdir -p "${OUT}"
  {
    if [[ -n "${TEST_SWITCH}" ]]; then echo "${TEST_SWITCH}"; fi
    echo "WattPlane first-run check on real GPUs"
    echo "Date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "Cluster: $(awk -F'\t' '!seen[$1]++ { printf "%s%s", sep, $1; sep = ", " }' "${WORK}/gpus.first")"
    echo "GPUs: $(awk 'END { print NR }' "${WORK}/gpus.first") on $(awk -F'\t' '!seen[$1 "/" $2]++ { n++ } END { print n + 0 }' "${WORK}/gpus.first") servers"
    awk -F'\t' '{ printf "  %s/%s GPU %s: %s, driver %s\n", $1, $2, $8, $10, $7 }' "${WORK}/gpus.first"
    echo
    printf '%s\n' "${RESULTS[@]}"
    echo
    if (( FAILED )); then echo "Result: failed"; else echo "Result: passed"; fi
  } >"${REPORT}"
  echo "real-check: wrote ${REPORT}"
}

finish() {
  local code=$?
  if [[ -n "${STARTED}" ]]; then
    # Whatever happened: the controller running, the supply back, and
    # agents that set nothing.
    controller_replicas 1 || echo "real-check: could not start the site controller again: start deployment/${RELEASE}-controller by hand" >&2
    [[ -n "${SCENARIO}" ]] && { sim "${SCENARIO}" >/dev/null || echo "real-check: could not put the simulator back on ${SCENARIO}" >&2; }
    ctl set agent.limit_mode=recommend >/dev/null || echo "real-check: could not store agent.limit_mode=recommend: store it by hand" >&2
    (( code != 0 )) && FAILED=1
    (( ${#RESULTS[@]} )) || RESULTS=("no step ran")
    write_report || true
  fi
  rm -rf "${WORK}"
  if (( code != 0 )); then exit "${code}"; fi
  exit "${FAILED}"
}
trap finish EXIT

gpus || { echo "real-check: cannot read the GPUs: is the wattplane-server chart installed as release ${RELEASE} in namespace ${NS}?" >&2; exit 2; }
TOTAL=$(count 1)
if (( TOTAL == 0 )); then
  echo "real-check: no GPU server is known: install the agents with the console's command first (docs/install.md)" >&2
  exit 2
fi
if (( $(count '$4 == "yes"') > 0 )); then
  echo "real-check: refused: these servers report simulated power:" >&2
  awk -F'\t' '$4 == "yes" && !seen[$1 "/" $2]++ { print "  " $1 "/" $2 }' "${WORK}/gpus" >&2
  echo "real-check: this check is for real GPUs. A local cluster with fake GPUs has make kind-check." >&2
  exit 2
fi
if (( $(count '$3 != "yes"') > 0 )); then
  echo "real-check: refused: these servers do not report now:" >&2
  awk -F'\t' '$3 != "yes" && !seen[$1 "/" $2]++ { print "  " $1 "/" $2 }' "${WORK}/gpus" >&2
  exit 2
fi
cp "${WORK}/gpus" "${WORK}/gpus.first"
# Agents with the test switch report simulated GPUs as real: what follows
# is then no run on real GPUs, and says so first, here and in the report.
if (( $(count '$22 == "yes"') > 0 )); then
  TEST_SWITCH="TEST SWITCH: these GPUs are simulated and report their power as real. This is not a run on real GPUs."
  echo "${TEST_SWITCH}"
fi

ctl settings >"${WORK}/settings"
INTERVAL=$(seconds "$(setting agent.report_interval)")
VALID_FOR=$(seconds "$(setting inventory.limits_valid_for)")
SCENARIO=$(sim | awk -F'"' '/"id":/ { id = $4 } /"current": true/ { print id; exit }')
if [[ -z "${SCENARIO}" ]]; then
  echo "real-check: the simulator serves no scenario now: is a replay running? Stop it first." >&2
  exit 2
fi
TWO=$(awk -v i="${INTERVAL}" 'BEGIN { print 2 * i }')
echo "real-check: ${TOTAL} GPUs, a report every ${INTERVAL} s, limits valid for ${VALID_FOR} s, the simulator on ${SCENARIO}"

STARTED="yes"
ctl set agent.limit_mode=recommend >/dev/null
for _ in $(seq 1 30); do
  gpus
  (( $(count '$6 == "recommend"') == TOTAL )) && break
  sleep 1
done

echo "== 1. Read"
gpus
awk -F'\t' '{ printf "  %s/%s GPU %s: %s, %s to %s W from the %s, enforces %s W, draws %s W, pod %s\n", $1, $2, $8, $10, $12, $13, $11, $16, $18, $20 }' "${WORK}/gpus"
bad=$(awk -F'\t' '$10 == "-" || $11 != "driver" || $12 + 0 <= 0 || $13 + 0 < $12 + 0 || $16 + 0 <= 0 || $18 + 0 <= 0 { printf "%s/%s GPU %s; ", $1, $2, $8 }' "${WORK}/gpus")
# A server with a running pod that asks for GPUs must report a pod on one.
"${KCTL[@]}" get pods --all-namespaces --field-selector status.phase=Running \
  -o jsonpath='{range .items[*]}{.spec.nodeName}{"\t"}{range .spec.containers[*]}{.resources.limits.nvidia\.com/gpu}{" "}{end}{"\n"}{end}' \
  | awk -F'\t' '$2 ~ /[1-9]/ { print $1 }' | sort -u >"${WORK}/gpu-pod-nodes"
nopod=""
while IFS= read -r node; do
  [[ -z "${node}" ]] && continue
  if (( $(count "\$2 == \"${node}\"") > 0 )) && (( $(count "\$2 == \"${node}\" && \$20 != \"-\"") == 0 )); then
    nopod+="${node}; "
  fi
done <"${WORK}/gpu-pod-nodes"
if [[ -n "${bad}" ]]; then
  result "1. Read" fail "without a model, a range from the driver, an enforced limit or a power draw: ${bad%; }"
elif [[ -n "${nopod}" ]]; then
  result "1. Read" fail "pods use GPUs on these servers, and no GPU reports one: ${nopod%; }"
else
  result "1. Read" pass "${TOTAL} GPUs report model, range from the driver, enforced limit and power draw; $(count '$20 != "-"') carry a pod"
fi

echo "== 2. Recommend"
cut -f1,2,8,16 "${WORK}/gpus" >"${WORK}/limits.before"
sim at_reserve >/dev/null
stored=0
for _ in $(seq 1 30); do
  gpus
  stored=$(count '$19 + 0 > 0')
  (( stored == TOTAL )) && break
  sleep 1
done
if ctl await -limits unchanged -within 30s >"${WORK}/await" 2>"${WORK}/await.err"; then
  gpus
  cut -f1,2,8,16 "${WORK}/gpus" >"${WORK}/limits.after"
  if ! diff -q "${WORK}/limits.before" "${WORK}/limits.after" >/dev/null; then
    result "2. Recommend" fail "an enforced limit changed after the supply was taken away"
  elif (( stored != TOTAL )); then
    result "2. Recommend" fail "a recommendation is stored for ${stored} of ${TOTAL} GPUs; no enforced limit changed in 30 s"
  else
    awk -F'\t' '{ printf "  %s/%s GPU %s: enforces %s W, recommended %s W\n", $1, $2, $8, $16, $19 }' "${WORK}/gpus"
    result "2. Recommend" pass "a recommendation is stored for each of ${TOTAL} GPUs; no enforced limit changed in 30 s"
  fi
else
  result "2. Recommend" fail "$(tr '\n' ' ' <"${WORK}/await.err")"
fi

echo "== 3. Set"
if ctl await -set agent.limit_mode=autonomous -limits wanted -within "$(awk -v t="${TWO}" 'BEGIN { print t + 20 }')s" >"${WORK}/await" 2>"${WORK}/await.err"; then
  sed 's/^/  /' "${WORK}/await"
  took=$(slowest "${WORK}/await")
  if le "${took}" "$(awk -v t="${TWO}" -v g="${GRACE}" 'BEGIN { print t + g }')"; then
    result "3. Set" pass "every GPU enforces its wanted limit; the slowest took ${took} s, and two report intervals are ${TWO} s"
  else
    result "3. Set" fail "the slowest GPU took ${took} s to enforce its wanted limit; two report intervals are ${TWO} s"
  fi
else
  result "3. Set" fail "$(tr '\n' ' ' <"${WORK}/await.err")"
fi

echo "== 4. Fail safe"
# With the supply back the GPUs rise above their safe limits, so that a
# fall to them can be seen.
sim "${SCENARIO}" >/dev/null
LIMIT=$(awk -v v="${VALID_FOR}" -v i="${INTERVAL}" 'BEGIN { print v + i }')
# The site controller raises limits over a few of its ticks: wait until
# what it wants has stopped moving.
wanted=""
steady=0
for _ in $(seq 1 30); do
  sleep 3
  gpus
  now=$(cut -f17 "${WORK}/gpus" | tr '\n' ' ')
  if [[ "${now}" == "${wanted}" ]]; then steady=$((steady + 1)); else steady=0; fi
  wanted="${now}"
  (( steady >= 3 )) && break
done
if ! ctl await -limits wanted -within 60s >"${WORK}/await" 2>"${WORK}/await.err"; then
  result "4. Fail safe" fail "with the supply back: $(tr '\n' ' ' <"${WORK}/await.err")"
else
  gpus
  above=$(count '$16 + 0 > $15 + 0')
  if ! controller_replicas 0; then
    result "4. Fail safe" fail "the site controller did not stop"
  elif ctl await -limits safe -since-supply -within "$(awk -v t="${LIMIT}" 'BEGIN { print t + 30 }')s" >"${WORK}/await" 2>"${WORK}/await.err"; then
    sed 's/^/  /' "${WORK}/await"
    took=$(slowest "${WORK}/await")
    if le "${took}" "$(awk -v t="${LIMIT}" -v g="${GRACE}" 'BEGIN { print t + g }')"; then
      result "4. Fail safe" pass "every GPU is at its safe limit ${took} s after the site controller's last supply reading; the limit is ${LIMIT} s; ${above} of ${TOTAL} GPUs were above it and came down"
    else
      result "4. Fail safe" fail "the slowest GPU reached its safe limit ${took} s after the site controller's last supply reading; the limit is ${LIMIT} s"
    fi
  else
    result "4. Fail safe" fail "$(tr '\n' ' ' <"${WORK}/await.err")"
  fi
fi
controller_replicas 1 || true

echo "== 5. Restore"
if ctl await -set agent.limit_mode=restore -limits default -within "$(awk -v t="${TWO}" 'BEGIN { print t + 20 }')s" >"${WORK}/await" 2>"${WORK}/await.err"; then
  sed 's/^/  /' "${WORK}/await"
  result "5. Restore" pass "every GPU is back at its default limit; the slowest took $(slowest "${WORK}/await") s"
else
  result "5. Restore" fail "$(tr '\n' ' ' <"${WORK}/await.err")"
fi
