# syntax=docker/dockerfile:1
#
# One image for every CGO-free entrypoint (api, worker, agent, migrate). The
# ingest entrypoint embeds DuckDB and has its own image (ingest.Dockerfile).
# The image is built once and promoted by digest across environments; the ECS
# task definition selects the binary with the command, for example
# ["/usr/local/bin/api"].
#
# The build stage runs on the build platform and cross-compiles, so building
# linux/arm64 on an amd64 runner needs no emulation.

ARG GO_VERSION=1.27.5

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-trixie AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=
WORKDIR /src
# No "go mod download": it would also fetch DuckDB's native libraries, which
# these binaries do not link. The build downloads only what it needs.
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    for cmd in api worker agent migrate; do \
      CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
        -ldflags="-s -w -X github.com/hungxqt/cost-telemetry/internal/platform/buildinfo.version=${VERSION} -X github.com/hungxqt/cost-telemetry/internal/platform/buildinfo.commit=${COMMIT}" \
        -o /out/$cmd ./cmd/$cmd || exit 1; \
    done

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/ /usr/local/bin/
USER nonroot:nonroot
EXPOSE 8080
CMD ["/usr/local/bin/api"]
