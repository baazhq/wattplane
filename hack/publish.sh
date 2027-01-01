#!/usr/bin/env bash
# Builds the image for every processor of PLATFORMS, tags it with the
# charts' appVersion, and pushes the image and both charts. Run by hand, from a machine that is signed in to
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
# PLATFORMS names the processors the one image tag holds: linux/amd64 and
# linux/arm64 unless set, whatever machine runs this. GPU servers are
# x86-64, so an image built for an Arm laptop alone would not start on
# them. The Dockerfile cross-compiles every program, the node agent with
# the C compiler of the processor it is built for, so no emulator is
# needed. Docker must be able to hold an image for more than one processor:
# this script says what that takes when it cannot, before anything is
# built or pushed.
#
#   PLATFORMS=linux/amd64 hack/publish.sh          one processor only
#
# Sign in first: "docker login" and "helm registry login registry-1.docker.io".
# PUBLISH_DRY_RUN=1 builds and packages everything and prints each push in
# place of running it.
#
# Needs docker, with its buildx plugin, and helm.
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

PLATFORMS="${PLATFORMS:-linux/amd64,linux/arm64}"
PLATFORMS="${PLATFORMS// /}"
IFS=',' read -r -a platforms <<< "${PLATFORMS}"
if [[ ${#platforms[@]} -eq 0 ]]; then
  echo "publish: PLATFORMS is empty: want linux/amd64, linux/arm64 or both, with a comma between them" >&2
  exit 1
fi
for platform in "${platforms[@]}"; do
  case "${platform}" in
    linux/amd64 | linux/arm64) ;;
    *)
      echo "publish: PLATFORMS names \"${platform}\": the image is built for linux/amd64 and linux/arm64 only" >&2
      exit 1
      ;;
  esac
done

# One tag for several processors is built by buildx. The classic image
# store of Docker Engine holds an image for one processor only, so there
# the build needs the containerd image store or a builder of its own.
if ! docker buildx version >/dev/null 2>&1; then
  echo "publish: needs the buildx plugin of docker (\"docker buildx version\" fails). Nothing was built or pushed" >&2
  exit 1
fi
if [[ ${#platforms[@]} -gt 1 ]]; then
  driver=$(docker buildx inspect 2>/dev/null | sed -n 's/^Driver: *//p' | head -n 1)
  if [[ "${driver}" == "docker" ]] &&
    ! docker info --format '{{.DriverStatus}}' 2>/dev/null | grep -q 'io.containerd.snapshotter'; then
    cat >&2 <<EOF
publish: this Docker cannot hold one image for ${PLATFORMS}.
It needs one of these two:
  - the containerd image store. Docker Desktop: Settings, General, "Use
    containerd for pulling and storing images". Docker Engine: set
    "features": {"containerd-snapshotter": true} in /etc/docker/daemon.json
    and restart it.
  - a builder of its own:
      docker buildx create --name wattplane --driver docker-container --use
Or name one processor: PLATFORMS=linux/amd64 make publish.
Nothing was built or pushed.
EOF
    exit 1
  fi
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
# Built first, for every processor, so that a failed build pushes nothing.
# The push then finds every step in the build's cache.
build=(docker buildx build --platform "${PLATFORMS}" -t "${IMAGE}" --build-arg "SOURCE=${SOURCE}")
"${build[@]}" .
push "${build[@]}" --push .

for chart in wattplane-server wattplane-node-agent; do
  chart_version=$(sed -n 's/^version: *\(.*\)$/\1/p' "deploy/charts/${chart}/Chart.yaml")
  push helm push "out/chart/${chart}-${chart_version}.tgz" "${CHARTS_AT}"
done

if [[ -n "${PUBLISH_DRY_RUN:-}" ]]; then
  echo "publish: nothing was pushed"
else
  echo "publish: pushed ${IMAGE} for ${PLATFORMS}, ${CHARTS_AT}/wattplane-server and ${CHARTS_AT}/wattplane-node-agent"
fi
