#!/usr/bin/env sh
# Prometheus alert rules: promtool check rules (syntax) and promtool test rules (unit tests in
# deploy/observability/prometheus/alerts.test.yaml), in the pinned Prometheus image.
set -eu
export MSYS_NO_PATHCONV=1
ROOT=$(cd "$(dirname "$0")/../.." && (pwd -W 2>/dev/null || pwd))
PROM_IMAGE=${PROM_IMAGE:-prom/prometheus:v3.5.0}
promtool() { docker run --rm -v "$ROOT:/src" -w /src/deploy --entrypoint promtool "$PROM_IMAGE" "$@"; }
promtool check rules observability/prometheus/alerts.yaml prometheus/schedule-alerts.rules.yml
promtool test rules observability/prometheus/alerts.test.yaml
