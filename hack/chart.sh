#!/usr/bin/env bash
# Checks both Helm charts and packages them: the wattplane-server chart
# (Postgres, the inventory manager, the site controller, the simulator and
# the console) and the wattplane-node-agent chart.
#
#   hack/chart.sh                                  make chart
#   REGISTRY=registry.example/team hack/chart.sh
#
# Writes out/chart/wattplane-server-<version>.tgz and
# out/chart/wattplane-node-agent-<version>.tgz.
#
# REGISTRY is where the image and the charts are published. It is the
# charts' "registry" value: the account "baazhq" on Docker Hub unless set.
# The image is then <REGISTRY>/wattplane and the console's install command
# names the wattplane-node-agent chart there. A registry other than Docker
# Hub is named with its host and a path, without "oci://". Nothing is
# pushed: that is hack/publish.sh.
#
# Needs helm.
set -euo pipefail

cd "$(dirname "$0")/.."

OUT="out/chart"
CHARTS=(wattplane-server wattplane-node-agent)
REGISTRY="${REGISTRY:-baazhq}"
REGISTRY="${REGISTRY#oci://}"
REGISTRY="${REGISTRY%/}"
if [[ "${REGISTRY}" =~ [^A-Za-z0-9._:/-] ]]; then
  echo "chart: REGISTRY \"${REGISTRY}\": want a Docker Hub account, or a registry and a path such as registry.example/team" >&2
  exit 1
fi

# app_version prints the appVersion of a chart.
app_version() {
  sed -n 's/^appVersion: *"\{0,1\}\([^"]*\)"\{0,1\} *$/\1/p' "deploy/charts/$1/Chart.yaml"
}
if [[ "$(app_version wattplane-server)" != "$(app_version wattplane-node-agent)" ]]; then
  echo "chart: the two charts have different appVersions ($(app_version wattplane-server) and $(app_version wattplane-node-agent)); one image serves both" >&2
  exit 1
fi

# What each chart cannot be rendered without. Invented values.
helm lint deploy/charts/wattplane-server \
  --set console.email=lint@example.com --set console.password=lint
helm lint deploy/charts/wattplane-server \
  --set console.email=lint@example.com --set console.passwordHash=lint \
  --set postgres.enabled=false --set database.url=postgres://lint@db.example/lint
# With the chart's own evcc, and refused with an evcc of both kinds.
helm lint deploy/charts/wattplane-server \
  --set console.email=lint@example.com --set console.password=lint \
  --set evcc.enabled=true --set evcc.link=http://evcc.example:7070
if helm template lint deploy/charts/wattplane-server \
  --set console.email=lint@example.com --set console.password=lint \
  --set evcc.enabled=true --set evcc.url=http://evcc.example:7070 >/dev/null 2>&1; then
  echo "chart: evcc.url together with evcc.enabled renders, want it refused" >&2
  exit 1
fi
helm lint deploy/charts/wattplane-node-agent \
  --set inventory.address=inventory.example:9090 --set site.token=wp_lint

WORK=$(mktemp -d)
trap 'rm -rf "${WORK}"' EXIT
mkdir -p "${OUT}"
for chart in "${CHARTS[@]}"; do
  cp -R "deploy/charts/${chart}" "${WORK}/${chart}"
  sed -i.bak "s|^registry: \".*\"\$|registry: \"${REGISTRY}\"|" "${WORK}/${chart}/values.yaml"
  rm -f "${WORK}/${chart}/values.yaml.bak"
  grep -q "^registry: \"${REGISTRY}\"\$" "${WORK}/${chart}/values.yaml" || {
    echo "chart: ${chart}/values.yaml has no line 'registry: \"...\"' to fill in" >&2
    exit 1
  }
  helm package "${WORK}/${chart}" --destination "${OUT}"
done
