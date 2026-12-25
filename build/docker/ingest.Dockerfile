# syntax=docker/dockerfile:1
#
# Image of cmd/ingest, the only entrypoint built with CGO: it embeds DuckDB
# for the transformation step (ADR-0004, D11). The runtime base has glibc.
#
# The build stage runs on the build platform. For linux/arm64 on an amd64
# builder it uses the Debian cross compiler, so no emulation is needed.
#
#   docker build -f build/docker/ingest.Dockerfile -t cost-telemetry-ingest:local .
#   docker build -f build/docker/ingest.Dockerfile --target test .   # CGO tests

ARG GO_VERSION=1.27.5

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-trixie AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=
RUN if [ "$TARGETARCH" != "$(go env GOARCH)" ]; then \
      apt-get update && \
      apt-get install -y --no-install-recommends gcc-aarch64-linux-gnu g++-aarch64-linux-gnu && \
      rm -rf /var/lib/apt/lists/*; \
    fi
WORKDIR /src
# No "go mod download": it would fetch DuckDB's native libraries for every
# platform (about 700 MB). The build downloads only what it links.
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -e; \
    if [ "$TARGETARCH" != "$(go env GOARCH)" ]; then export CC=aarch64-linux-gnu-gcc CXX=aarch64-linux-gnu-g++; fi; \
    CGO_ENABLED=1 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w -X github.com/hungxqt/cost-telemetry/internal/platform/buildinfo.version=${VERSION} -X github.com/hungxqt/cost-telemetry/internal/platform/buildinfo.commit=${COMMIT}" \
      -o /out/ingest ./cmd/ingest; \
    mkdir -p /out/work /out/data

# CGO tests of the packages that need DuckDB, on the native platform.
FROM golang:${GO_VERSION}-trixie AS test
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 go test -count=1 ./internal/transform/... ./internal/cost/... ./internal/pipeline/... ./cmd/ingest/...

FROM gcr.io/distroless/cc-debian13:nonroot
COPY --from=build /out/ingest /usr/local/bin/ingest
# Work directory for downloaded inputs and DuckDB spill files.
COPY --from=build --chown=65532:65532 /out/work /work
# Local Docker Compose mounts its lake and sample exports here.
COPY --from=build --chown=65532:65532 /out/data /data
USER nonroot:nonroot
ENV CT_INGEST_WORK_DIR=/work
CMD ["/usr/local/bin/ingest", "check"]
