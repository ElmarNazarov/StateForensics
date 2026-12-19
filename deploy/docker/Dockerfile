# syntax=docker/dockerfile:1.7
# One image, several entrypoints (api, worker, connector, mcp, labsvc, cli). Toolchains are
# pinned per ADR-0001. The runtime image is non-root and has no compilers or shells beyond
# what Debian slim ships.

FROM rust:1.100-trixie AS engine
WORKDIR /src
COPY Cargo.toml Cargo.lock rustfmt.toml clippy.toml ./
COPY crates ./crates
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/src/target \
    cargo build --release --locked -p sf-engine && cp target/release/sf-engine /sf-engine

FROM node:22-bookworm AS web
WORKDIR /web
COPY apps/web/package.json apps/web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY apps/web ./
ENV NEXT_TELEMETRY_DISABLED=1
RUN npm run build

FROM golang:1.27 AS go
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    set -e; for c in api worker connector mcp labsvc; do \
      CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/stateforensics-$c ./cmd/$c; done; \
    CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/stateforensics ./cmd/cli

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --home-dir /data --shell /usr/sbin/nologin sf \
    && mkdir -p /data /imports && chown sf /data /imports
COPY --from=engine /sf-engine /usr/local/bin/sf-engine
COPY --from=go /out/ /usr/local/bin/
COPY --from=web /web/out /usr/share/stateforensics/web
# The API refuses this non-loopback plaintext listener unless SF_TLS_CERT/SF_TLS_KEY,
# SF_TLS_TERMINATED_UPSTREAM=true (trusted TLS proxy) or SF_LISTEN_PUBLISHED_LOOPBACK_ONLY=true
# (port published on the host loopback only) is set; Compose and Helm set one of them.
ENV SF_ENGINE_BIN=/usr/local/bin/sf-engine \
    SF_WEB_DIR=/usr/share/stateforensics/web \
    SF_DATA_DIR=/data \
    SF_IMPORT_ROOT=/imports \
    SF_LISTEN=0.0.0.0:8080
USER 10001
WORKDIR /data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/stateforensics-api"]
