# syntax=docker/dockerfile:1
# Spike image: bench (CGO, DuckDB) and gen (pure Go) on distroless/cc.
# Cross-compiles for arm64 on an amd64 builder with the Debian cross toolchain.
ARG GO_VERSION=1.27.5

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-trixie AS build
ARG TARGETARCH
RUN if [ "$TARGETARCH" != "$(go env GOARCH)" ]; then \
      apt-get update && \
      apt-get install -y --no-install-recommends gcc-aarch64-linux-gnu g++-aarch64-linux-gnu && \
      rm -rf /var/lib/apt/lists/*; \
    fi
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    set -e; \
    if [ "$TARGETARCH" != "$(go env GOARCH)" ]; then export CC=aarch64-linux-gnu-gcc CXX=aarch64-linux-gnu-g++; fi; \
    CGO_ENABLED=1 GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/bench ./cmd/bench; \
    CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/gen ./cmd/gen; \
    mkdir -p /out/data

FROM gcr.io/distroless/cc-debian13:nonroot
COPY --from=build /out/bench /out/gen /usr/local/bin/
# A new named volume mounted at /data takes this ownership.
COPY --from=build --chown=65532:65532 /out/data /data
USER nonroot
ENTRYPOINT []
