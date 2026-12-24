# Wine for running Windows Go test binaries on Linux (scripts/dev/go-test-windows.sh).
FROM debian:trixie-slim
RUN apt-get update -qq \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends wine wine64 ca-certificates >/dev/null \
 && rm -rf /var/lib/apt/lists/*
ENV WINEDEBUG=-all WINEPREFIX=/wineprefix
RUN wineboot -i >/dev/null 2>&1 || true
