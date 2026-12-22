# One image with every wattplane program. Each workload picks its program
# with "command".
FROM golang:1.24 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The node agent loads NVML (libnvidia-ml.so.1) at run time, which needs cgo
# and so glibc in the final image. The other programs stay static.
RUN CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/... \
 && CGO_ENABLED=1 go build -trimpath -o /out/ ./cmd/wattplane-node-agent

FROM gcr.io/distroless/base-debian12:nonroot
# Where this image's source is. A changed version names its own:
# --build-arg SOURCE=...
ARG SOURCE=https://github.com/baazhq/wattplane
LABEL org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.source="${SOURCE}"
COPY --from=build /out/ /usr/local/bin/
# The scenarios the mock inverter (wattplane-sim) serves.
COPY testdata/wattplane-sunspec-mock.yaml /etc/wattplane/sunspec-mock.yaml
COPY testdata/wattplane-sunspec-mock-large.yaml /etc/wattplane/sunspec-mock-large.yaml
# The days of sun it can replay.
COPY testdata/traces/ /etc/wattplane/traces/
