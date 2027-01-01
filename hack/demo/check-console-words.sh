#!/usr/bin/env bash
# Checks the words and the colours of the web console on the cluster made
# by hack/kind-up.sh, over HTTP the way a browser would. With each of the
# cluster's two sites open in turn, "Apartment garage" and "Rooftop", it
# reads every page the console serves and its stylesheet and scripts, and
# checks:
#
#   1  none of the words the console no longer says is in any of them, in
#      any letter case
#   2  no colour of the old look is left in any of them
#   3  the new mark is on the sign-in page and in the side menu, and the
#      favicon is linked and served
#   4  the length of each page, where go is installed: the test
#      TestPagesKeepToTheirWords counts the words of each page outside the
#      side menu, the charts and the tables, with one site of each type
#      and one finished replay each. A shell cannot tell those words
#      apart, so the count is the test's
#
# A minute or two. Needs kubectl and curl, and the cluster up (make
# kind-up). It starts no replay: run it after make console-sites to have
# the Results pages of finished replays read too.
#
# Written for the l40s fleet, make kind-up FLEET=l40s: every number here is
# that fleet's. With another fleet up it changes nothing and says so.
set -euo pipefail

cd "$(dirname "$0")/../.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_CHECK_PORT:-18098}"
BASE="http://127.0.0.1:${PORT}"
# From deploy/kind/wattplane.yaml: the sign-in of the development cluster.
EMAIL="admin@example.com"
PASSWORD="wattplane-dev"
# The two sites the console makes on the kind cluster (seed_demo_sites).
SITES=("Apartment garage" "Rooftop")
# The pages of a site, and the pages that are no site's.
SITE_PAGES="/replay /replay/upload /results /results/compare /gpus /gpus/add /site /site/delete /settings"
OTHER_PAGES="/sites /sites/new /sites/new?type=shared /sites/new?type=rack /sites/new?type=room /sites/new?type=venue"
# The words the console no longer says.
OLD_WORDS='other load|left for compute|at that moment|readings over|spell|budget from outside|spare power|without power|dark for|where are your gpus|shared connection|connection limit|gpus are simulated|coming soon|data centre rack|room or venue|went over its|was over its'
# The colours of the old look, as hex and as the numbers of an rgb().
OLD_COLOURS='#0A0E15|#0B1019|#0E131C|#1D2532|#1B2230|#151C29|#E9EDF3|#A3ACB9|#8690A2|#7D8694|#6B7587|#C9D0DB|#D6DCE6|#2E3644|#9DB8FF|#FF8F8F|#FFB938|#FFCB6B|#FFD27A|#080B11|255, ?122, ?122|255, ?143, ?143|255, ?185, ?56'
# The path of the mark, as the pages draw it.
MARK='d="M3 8L8 24L13 12L18 24L21.5 14H29"'
KCTL=(kubectl --context "kind-${CLUSTER}")
# shellcheck source=hack/fleet.sh
source hack/fleet.sh
check_fleet check-console-words l40s

WORK=$(mktemp -d)
JAR="${WORK}/cookies"
FORWARD_PID=""
verdict=0

cleanup() {
  [[ -n "${FORWARD_PID}" ]] && kill "${FORWARD_PID}" 2>/dev/null || true
  rm -rf "${WORK}"
}
trap cleanup EXIT

fail() {
  echo "check-console-words: FAILED: $1" >&2
  "${KCTL[@]}" -n wattplane logs deployment/wattplane-console --tail 30 >&2 || true
  exit 1
}
ok() {
  echo "check-console-words: OK: $1"
}
bad() {
  echo "check-console-words: FAILED: $1" >&2
  verdict=1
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
token() {
  grep -o 'name="token" value="[^"]*"' "${WORK}/body" | head -1 | sed 's/.*value="//; s/"$//'
}
text() {
  sed "s/<[^>]*>/ /g; s/&#39;/'/g; s/&#43;/+/g; s/&amp;/\&/g" "${WORK}/body" | tr -s ' \n\r\t' ' '
}
# open_site NAME opens the site of that name from the Sites page.
open_site() {
  local id code
  status GET /sites >/dev/null
  id=$(tr '\n' ' ' <"${WORK}/body" | sed 's/<article /\n<article /g' | grep -F "aria-label=\"Open $1\"" \
    | grep -o 'data-site="[0-9]*"' | head -1 | tr -dc 0-9)
  [[ -n "${id}" ]] || fail "the Sites page has no site named \"$1\": $(text | cut -c1-300)"
  code=$(status POST /sites/open --data-urlencode "token=$(token)" --data-urlencode "site=${id}")
  [[ "${code}" == 303 && "$(location)" == /replay ]] \
    || fail "Open $1: status ${code} to \"$(location)\", want 303 to /replay: $(text | cut -c1-300)"
}
# read_page WHAT PATH checks what the console serves at PATH, a page or a
# file of its own, for the old words and the old colours. The whole of it
# is read, its markup and scripts too.
PAGES=0
read_page() {
  local code found
  code=$(status GET "$2")
  if [[ "${code}" != 200 ]]; then
    bad "$1: GET $2: status ${code}, want 200"
    return 0
  fi
  PAGES=$((PAGES + 1))
  found=$(grep -oiE "${OLD_WORDS}" "${WORK}/body" | tr 'A-Z' 'a-z' | sort -u | paste -sd, - || true)
  [[ -z "${found}" ]] || bad "1: $1, $2, says: ${found}"
  found=$(grep -oiE "${OLD_COLOURS}" "${WORK}/body" | tr 'a-z' 'A-Z' | sort -u | paste -sd, - || true)
  [[ -z "${found}" ]] || bad "2: $1, $2, has the old colours: ${found}"
}

"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m >/dev/null
"${KCTL[@]}" -n wattplane port-forward service/wattplane-console "${PORT}:8090" >"${WORK}/forward.log" 2>&1 &
FORWARD_PID=$!
for _ in $(seq 1 30); do
  curl -fsS "${BASE}/healthz" >/dev/null 2>&1 && break
  sleep 1
done
curl -fsS "${BASE}/healthz" >/dev/null || { cat "${WORK}/forward.log" >&2; fail "the console does not answer /healthz through the forwarded port"; }

echo "== The sign-in page, the stylesheet, the scripts and the mark"
read_page "signed out" /sign-in
cp "${WORK}/body" "${WORK}/sign-in"
# Check 3: the mark and the favicon.
favicon=$(grep -o '<link rel="icon"[^>]*href="[^"]*"' "${WORK}/sign-in" | head -1 | sed 's/.*href="//; s/"$//')
if [[ -n "${favicon}" && "$(status GET "${favicon}")" == 200 ]]; then
  ok "3: the favicon ${favicon} is linked and served"
else
  bad "3: the sign-in page links no favicon that is served: \"${favicon}\""
fi
if grep -qF "${MARK}" "${WORK}/sign-in"; then
  ok "3: the mark is on the sign-in page"
else
  bad "3: the sign-in page has no mark"
fi
# The files of the console's own that the sign-in page loads. Its picture
# keeps its own colours.
for file in $(grep -o '\(href\|src\)="/static/[^"]*"' "${WORK}/sign-in" | sed 's/.*="//; s/"$//' | sort -u); do
  case "${file}" in
    /static/art/*) ;;
    *.css | *.js | *.svg) read_page "the console's file" "${file}" ;;
  esac
done

status GET /sign-in >/dev/null
code=$(status POST /sign-in --data-urlencode "token=$(token)" \
  --data-urlencode "email=${EMAIL}" --data-urlencode "password=${PASSWORD}")
[[ "${code}" == 303 && "$(location)" == /sites ]] || fail "sign-in: status ${code} to \"$(location)\", want 303 to /sites"

echo "== The pages that are no site's"
for path in ${OTHER_PAGES}; do
  read_page "signed in" "${path}"
done
grep -qF "${MARK}" "${WORK}/body" && ok "3: the mark is in the side menu" || bad "3: the side menu has no mark"

for site in "${SITES[@]}"; do
  echo "== The pages of ${site}"
  open_site "${site}"
  for path in ${SITE_PAGES}; do
    read_page "${site}" "${path}"
    # The scripts and stylesheets a page loads are read once each.
    for file in $(grep -o '\(href\|src\)="/static/[^"]*\.\(css\|js\)"' "${WORK}/body" | sed 's/.*="//; s/"$//' | sort -u); do
      if ! grep -qxF "${file}" "${WORK}/files" 2>/dev/null; then
        echo "${file}" >>"${WORK}/files"
      fi
    done
  done
done
echo "== The stylesheets and scripts the pages load"
for file in $(sort -u "${WORK}/files" 2>/dev/null); do
  read_page "the console's file" "${file}"
done

if [[ "${verdict}" == 0 ]]; then
  ok "1 and 2: ${PAGES} pages and files read, none with an old word or an old colour"
fi

echo "== Check 4: the length of each page"
if command -v go >/dev/null 2>&1; then
  if go test ./internal/console/ -count=1 -run 'TestPagesKeepToTheirWords|TestNoColourOfTheOldLookIsLeft' >"${WORK}/test.log" 2>&1; then
    ok "4: every page keeps to its number of words (go test ./internal/console -run TestPagesKeepToTheirWords)"
  else
    grep -v 'nvml' "${WORK}/test.log" | tail -30 >&2
    bad "4: a page is over its number of words, or an old colour is left in the console's files"
  fi
else
  echo "check-console-words: check 4 left out: go is not installed"
fi

[[ "${verdict}" == 0 ]] && echo "check-console-words: OK"
exit "${verdict}"
