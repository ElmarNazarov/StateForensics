#!/usr/bin/env sh
# SF-NFR-03: 5k synthetic events/s sustained for 15 minutes through three core worker
# containers on one Docker host. Writes benchmarks/results/nfr03-stream-<time>.json (measured)
# and the matching docker stats samples. Needs the stateforensics image:
#   docker build -f deploy/docker/Dockerfile -t stateforensics:bench .
# Overrides: RATE (5000), DURATION (15m), WARMUP (1m), DRAIN (10m), SF_IMAGE, SF_WORKER_CPUS (4).
set -eu
export MSYS_NO_PATHCONV=1
cd "$(dirname "$0")/../.."
F=benchmarks/stream/docker-compose.yml
RATE=${RATE:-5000}
DURATION=${DURATION:-15m}
WARMUP=${WARMUP:-1m}
DRAIN=${DRAIN:-10m}
STAMP=$(date -u +%Y%m%dT%H%M%SZ)
STATS=benchmarks/results/nfr03-stream-docker-stats-$STAMP.jsonl
docker volume create sf-gomod >/dev/null
docker volume create sf-gocache >/dev/null
docker compose -f $F down -v >/dev/null 2>&1 || true
# Other containers on the host compete for CPU, memory and disk: record how many were running.
export SF_BENCH_HOST_NOTE="$(docker ps -q | wc -l | tr -d ' ') other containers running on the Docker host at start"
docker compose -f $F up -d redpanda db worker-1 worker-2 worker-3 connector
mkdir -p benchmarks/results
( while sleep 60; do docker stats --no-stream --format '{{json .}}' $(docker compose -f $F ps -q) >>"$STATS" 2>/dev/null || true; done ) &
STATS_PID=$!
rc=0
docker compose -f $F run --rm bench go run ./benchmarks/streambench -rate "$RATE" -duration "$DURATION" -warmup "$WARMUP" -drain "$DRAIN" -nodes 3 -out benchmarks/results || rc=$?
kill $STATS_PID 2>/dev/null || true
docker compose -f $F logs --no-color worker-1 worker-2 worker-3 connector 2>/dev/null | grep '"level":"\(ERROR\|WARN\)"' | cut -c1-400 | tee "benchmarks/results/nfr03-stream-warnings-$STAMP.log" || true
docker compose -f $F down -v >/dev/null 2>&1 || true
exit $rc
