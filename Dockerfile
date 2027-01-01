# One image with every wattplane program. Each workload picks its program
# with "command".
#
# The image is built for the processor named by --platform, and for the
# machine's own when none is named. The build stage always runs on the
# machine's own processor and cross-compiles, so no emulator is needed:
# linux/amd64 and linux/arm64 are the two it knows. Needs BuildKit, which
# is what "docker build" and "docker buildx build" use.
FROM --platform=$BUILDPLATFORM golang:1.24-bookworm AS build
ARG TARGETARCH
WORKDIR /src
# The node agent is built with cgo, so it needs the C compiler of the
# processor it is built for. On the machine's own processor that is the gcc
# of this image. For the other one it is Debian's cross compiler, with the
# C library of that processor. /cc holds the compiler's name.
RUN set -eu; \
    host="$(dpkg --print-architecture)"; \
    case "${TARGETARCH}" in \
      "${host}") echo gcc > /cc; exit 0 ;; \
      amd64) cc=x86_64-linux-gnu-gcc; pkgs="gcc-x86-64-linux-gnu libc6-dev-amd64-cross" ;; \
      arm64) cc=aarch64-linux-gnu-gcc; pkgs="gcc-aarch64-linux-gnu libc6-dev-arm64-cross" ;; \
      *) echo "this image is built for linux/amd64 and linux/arm64, not for ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    apt-get update; \
    apt-get install -y --no-install-recommends ${pkgs}; \
    rm -rf /var/lib/apt/lists/*; \
    echo "${cc}" > /cc
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The node agent loads NVML (libnvidia-ml.so.1) at run time, which needs cgo
# and so glibc in the final image. The other programs stay static.
RUN CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" go build -trimpath -o /out/ ./cmd/... \
 && CGO_ENABLED=1 GOOS=linux GOARCH="${TARGETARCH}" CC="$(cat /cc)" go build -trimpath -o /out/ ./cmd/wattplane-node-agent

FROM gcr.io/distroless/base-debian12:nonroot
# Where this image's source is. A changed version names its own:
# --build-arg SOURCE=...
ARG SOURCE=https://github.com/baazhq/wattplane
LABEL org.opencontainers.image.title="WattPlane" \
      org.opencontainers.image.description="Power management for NVIDIA GPUs on Kubernetes, built for distributed compute at energy sites" \
      org.opencontainers.image.url="https://github.com/baazhq/wattplane" \
      org.opencontainers.image.documentation="https://github.com/baazhq/wattplane/blob/main/docs/README.md" \
      org.opencontainers.image.vendor="BaaZ" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.source="${SOURCE}"
COPY --from=build /out/ /usr/local/bin/
# The scenarios the mock inverter (wattplane-sim) serves.
COPY testdata/wattplane-sunspec-mock.yaml /etc/wattplane/sunspec-mock.yaml
COPY testdata/wattplane-sunspec-mock-large.yaml /etc/wattplane/sunspec-mock-large.yaml
# The days of sun it can replay.
COPY testdata/traces/ /etc/wattplane/traces/
