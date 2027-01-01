#!/usr/bin/env bash
# Checks the web console on the cluster made by hack/kind-up.sh, over HTTP
# the way a browser would. Written for any fleet: the numbers below are
# the h100 fleet's, and the check takes its own from the fleet's file in
# deploy/kind/fleets. It checks:
#
#   1. a page opened without a session lands on sign-in;
#   2. a wrong password does not sign in, the right one does, and leads to
#      the Sites page;
#   3. the GPUs page lists 32 GPUs on 4 servers, each with the pod and the
#      class of the all-busy set (hack/demo/usage.sh busy);
#   4. a changed class label on one pod shows on the page within a minute;
#   5. "Sign out" ends the session.
#
# Needs kubectl and curl, and the cluster up with its node agents (make
# kind-up).
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18090}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
LABEL="wattplane.baaz.dev/class"
KCTL=(kubectl --context "kind-${CLUSTER}")

# The fleet of the cluster: its file gives the servers and the GPUs.
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-console any
WANT_SERVERS="${SERVERS}"
# The pod whose label the check changes: the last of the all-busy set, a
# flexible one.
POD="work-${WANT_GPUS}"

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARD_PID=""
CHANGED_LABEL=""

cleanup() {
  if [[ -n "${CHANGED_LABEL}" ]]; then
    "${KCTL[@]}" -n demo label pod "${POD}" "${LABEL}=${CHANGED_LABEL}" --overwrite >/dev/null 2>&1 || true
  fi
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  rm -rf "${WORK}"
}
trap cleanup EXIT

fail() {
  echo "check-console: FAILED: $1" >&2
  echo "-- the GPUs page's rows:" >&2
  rows >&2 || true
  "${KCTL[@]}" -n demo get pods -L "${LABEL}" >&2 || true
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-console --tail 30 >&2 || true
  exit 1
}

# status METHOD PATH [curl arguments] prints the HTTP status of a request
# made with the cookies of this check, and leaves the body in ${WORK}/body
# and the headers in ${WORK}/headers.
status() {
  local method="$1" path="$2"
  shift 2
  curl -sS -o "${WORK}/body" -D "${WORK}/headers" -w '%{http_code}' \
    -b "${JAR}" -c "${JAR}" -X "${method}" "$@" "${BASE}${path}"
}
location() {
  tr -d '\r' <"${WORK}/headers" | awk 'tolower($1) == "location:" {print $2}'
}
# token prints the token of the form on the page in ${WORK}/body.
token() {
  grep -o 'name="token" value="[^"]*"' "${WORK}/body" | head -1 | sed 's/.*value="//; s/"$//'
}
# sign_in PASSWORD posts the sign-in form and prints the status.
sign_in() {
  status GET /sign-in >/dev/null
  status POST /sign-in --data-urlencode "token=$(token)" \
    --data-urlencode "email=${EMAIL}" --data-urlencode "password=$1"
}
# rows prints the rows of the GPUs table, one per line, without their
# markup: "GPU 3 demo/work-32 Flexible 700 W –".
rows() {
  curl -sS -b "${JAR}" "${BASE}/gpus/live" | tr '\n' ' ' | sed 's/<\/tr>/\n/g' \
    | sed 's/<[^>]*>/ /g' | tr -s ' ' | sed 's/^ //; s/ $//' | grep -E '^GPU [0-9]+ ' || true
}
# class_on_page POD prints the class the page shows for demo/POD.
class_on_page() {
  rows | awk -v pod="demo/$1" '$3 == pod {print tolower($4)}'
}
# expect_class POD CLASS waits up to a minute for the page to show it.
expect_class() {
  local got=""
  for _ in $(seq 1 30); do
    got=$(class_on_page "$1")
    [[ "${got}" == "$2" ]] && return 0
    sleep 2
  done
  fail "demo/$1 shows as \"${got}\" on the GPUs page after a minute, want $2"
}

"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m
# The mixed sample pods of make kind-up hold the GPUs: the all-busy set
# takes their place.
hack/demo/usage.sh busy >/dev/null
"${KCTL[@]}" -n demo wait --for=condition=Ready pod --all --timeout 3m \
  || fail "the demo pods are not all running"

"${KCTL[@]}" -n wattplane port-forward service/wattplane-console "${PORT}:8090" >"${WORK}/forward.log" 2>&1 &
FORWARD_PID=$!
for _ in $(seq 1 30); do
  curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && break
  sleep 1
done
curl -fsS "${BASE}/healthz" >/dev/null || { cat "${WORK}/forward.log" >&2; fail "the console does not answer /healthz through the forwarded port"; }

echo "== Check: a page opened without a session lands on sign-in"
for path in / /gpus /gpus/live; do
  code=$(status GET "${path}")
  [[ "${code}" == "303" && "$(location)" == "/sign-in" ]] \
    || fail "GET ${path} without a session: status ${code} to \"$(location)\", want 303 to /sign-in"
done
echo "check-console: OK: pages need a session"

echo "== Check: a wrong password does not sign in, the right one does"
code=$(sign_in "not-the-password")
[[ "${code}" == "401" ]] || fail "sign-in with a wrong password: status ${code}, want 401"
code=$(status GET /gpus)
[[ "${code}" == "303" ]] || fail "GET /gpus after a wrong password: status ${code}, want 303"
code=$(sign_in "${PASSWORD}")
[[ "${code}" == "303" && "$(location)" == "/sites" ]] \
  || fail "sign-in with the right password: status ${code} to \"$(location)\", want 303 to /sites"
code=$(status GET /gpus)
[[ "${code}" == "200" ]] || fail "GET /gpus after signing in: status ${code}, want 200"
SIGN_OUT_TOKEN=$(token)
echo "check-console: OK: sign-in"

echo "== Check: the GPUs page lists ${WANT_GPUS} GPUs on ${WANT_SERVERS} servers with the pods and classes of the all-busy set"
# tiles prints the words of the page in ${WORK}/body up to its table: the
# tiles "Servers 4 All reporting GPUs 32 ...".
tiles() {
  tr '\n' ' ' <"${WORK}/body" | sed 's/<table.*//; s/<[^>]*>/ /g' | tr -s ' '
}
want_tiles="Servers ${WANT_SERVERS} .* GPUs ${WANT_GPUS} "
for _ in $(seq 1 30); do
  status GET /gpus >/dev/null
  if tiles | grep -q "${want_tiles}" && [[ "$(rows | grep -c ' demo/work-')" == "${WANT_GPUS}" ]]; then
    break
  fi
  sleep 2
done
tiles | grep -q "${want_tiles}" || fail "the tiles of the GPUs page do not read ${WANT_SERVERS} servers and ${WANT_GPUS} GPUs: $(tiles | cut -c1-400)"
[[ "$(rows | wc -l)" == "${WANT_GPUS}" ]] || fail "the GPUs table has $(rows | wc -l) GPU rows, want ${WANT_GPUS}"
for n in $(seq 1 "${WANT_GPUS}"); do
  want=$("${KCTL[@]}" -n demo get pod "work-${n}" -o "jsonpath={.metadata.labels.wattplane\.baaz\.dev/class}")
  [[ "${want}" == "firm" ]] || want="flexible"
  got=""
  for _ in $(seq 1 30); do
    got=$(class_on_page "work-${n}")
    [[ "${got}" == "${want}" ]] && break
    sleep 2
  done
  [[ "${got}" == "${want}" ]] || fail "demo/work-${n} shows as \"${got}\", its label says ${want}"
done
rows
echo "check-console: OK: ${WANT_GPUS} GPUs on ${WANT_SERVERS} servers, each with its pod and class"

echo "== Check: Settings lists every setting, with the values the site controller reported it runs with"
# setting_rows prints the rows of "All settings" on the page in
# ${WORK}/body, one per line, without their markup.
setting_rows() {
  tr '\n' ' ' <"${WORK}/body" | sed 's/<\/tr>/\n/g' | grep 'data-setting="' \
    | sed 's/<[^>]*>/ /g; s/&#39;/'"'"'/g' | tr -s ' ' | sed 's/^ //; s/ $//' || true
}
# The controller reports on its first tick; the kind manifest gives it a
# reserve margin of 10 in its config file, and nothing stores one.
want_row="controller.reserve_margin 10% From the site controller's config file"
for _ in $(seq 1 30); do
  code=$(status GET /settings)
  setting_rows | grep -qF "${want_row}" && break
  sleep 2
done
[[ "${code}" == "200" ]] || fail "GET /settings: status ${code}, want 200"
setting_rows | grep -qF "${want_row}" \
  || fail "Settings does not show \"${want_row}\" after a minute. Its controller rows: $(setting_rows | grep ' controller\.' | tr '\n' ';')"
listed=$(setting_rows | wc -l)
[[ "${listed}" -ge 28 ]] || fail "Settings lists ${listed} settings, want the 28 of this version or more"
setting_rows | grep -qF "controller.poll_interval 2 s Default" \
  || fail "Settings does not show the controller's poll interval as \"2 s Default\": $(setting_rows | grep -F 'controller.poll_interval')"
grep -q 'GPU power limits' "${WORK}/body" || fail "Settings has no \"GPU power limits\" table"
echo "check-console: OK: ${listed} settings on the page, the controller's as it reported them"

echo "== Check: a changed class label shows on the page within a minute"
was=$("${KCTL[@]}" -n demo get pod "${POD}" -o "jsonpath={.metadata.labels.wattplane\.baaz\.dev/class}")
[[ "${was}" == "firm" ]] && now="flexible" || now="firm"
CHANGED_LABEL="${was}"
"${KCTL[@]}" -n demo label pod "${POD}" "${LABEL}=${now}" --overwrite >/dev/null
expect_class "${POD}" "${now}"
echo "check-console: OK: demo/${POD} went from ${was} to ${now} on the page"
"${KCTL[@]}" -n demo label pod "${POD}" "${LABEL}=${was}" --overwrite >/dev/null
CHANGED_LABEL=""
expect_class "${POD}" "${was}"
echo "check-console: OK: and back to ${was}"

echo "== Check: Sign out ends the session"
code=$(status POST /sign-out --data-urlencode "token=${SIGN_OUT_TOKEN}")
[[ "${code}" == "303" && "$(location)" == "/sign-in" ]] \
  || fail "sign-out: status ${code} to \"$(location)\", want 303 to /sign-in"
code=$(status GET /gpus)
[[ "${code}" == "303" ]] || fail "GET /gpus after signing out: status ${code}, want 303"
echo "check-console: OK: signed out"

echo "check-console: OK"
