#!/usr/bin/env bash
# Builds the image, tags it with the charts' appVersion, and pushes the
# image and both charts. Run by hand, from a machine that is signed in to
# the registry: no workflow runs it.
#
#   hack/publish.sh                                make publish
#
# REGISTRY is where they go: the account "baazhq" on Docker Hub unless set.
#
#   baazhq/wattplane:<appVersion>                            the image
#   oci://registry-1.docker.io/baazhq/wattplane-server       the chart of docs/install.md
#   oci://registry-1.docker.io/baazhq/wattplane-node-agent   the agents' chart
#
# Docker Hub has no folders under an account: a chart lands in the
# repository of its own name, which is why no chart is named "wattplane".
# A registry other than Docker Hub is named with its host and a path, such
# as REGISTRY=registry.example/team, without "oci://".
#
# Sign in first: "docker login" and "helm registry login registry-1.docker.io".
# PUBLISH_DRY_RUN=1 builds and packages everything and prints each push in
# place of running it.
#
# Needs docker and helm.
set -euo pipefail

cd "$(dirname "$0")/.."

REGISTRY="${REGISTRY:-baazhq}"
REGISTRY="${REGISTRY#oci://}"
REGISTRY="${REGISTRY%/}"
# Where the code is, for the image's label. A changed version names its own.
SOURCE="${SOURCE:-https://github.com/baazhq/wattplane}"

# helm reaches Docker Hub at registry-1.docker.io. A registry whose first
# part has a dot or a port is a host of its own.
host="${REGISTRY%%/*}"
if [[ "${host}" == *.* || "${host}" == *:* || "${host}" == "localhost" ]]; then
  CHARTS_AT="oci://${REGISTRY}"
else
  CHARTS_AT="oci://registry-1.docker.io/${REGISTRY}"
fi

push() {
  if [[ -n "${PUBLISH_DRY_RUN:-}" ]]; then
    echo "publish: would run: $*"
  else
    "$@"
  fi
}

REGISTRY="${REGISTRY}" hack/chart.sh

VERSION=$(sed -n 's/^appVersion: *"\{0,1\}\([^"]*\)"\{0,1\} *$/\1/p' deploy/charts/wattplane-server/Chart.yaml)
IMAGE="${REGISTRY}/wattplane:${VERSION}"
docker build -t "${IMAGE}" --build-arg "SOURCE=${SOURCE}" .
push docker push "${IMAGE}"

for chart in wattplane-server wattplane-node-agent; do
  chart_version=$(sed -n 's/^version: *\(.*\)$/\1/p' "deploy/charts/${chart}/Chart.yaml")
  push helm push "out/chart/${chart}-${chart_version}.tgz" "${CHARTS_AT}"
done

if [[ -n "${PUBLISH_DRY_RUN:-}" ]]; then
  echo "publish: nothing was pushed"
else
  echo "publish: pushed ${IMAGE}, ${CHARTS_AT}/wattplane-server and ${CHARTS_AT}/wattplane-node-agent"
fi
