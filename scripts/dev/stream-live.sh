#!/usr/bin/env sh
# Live read-only tests of the stream adapters against throwaway local containers:
#   rabbit    RabbitMQ mirror queue (TestRabbitLiveMirrorReadOnly)
#   debezium  PostgreSQL + Debezium (Kafka Connect) + Redpanda (TestDebeziumLive*)
#   all       both (default)
# Only the test fixtures write, and only to these containers; every container, volume and the
# network are removed on exit. Used by just go-test-rabbitmq / go-test-debezium and CI.
set -eu
what="${1:-all}"
p="${SF_STREAM_LIVE_PREFIX:-sf-stream-live}"
rabbit_image="rabbitmq:4.0.9-alpine"
pg_image="postgres:17-alpine"
redpanda_image="redpandadata/redpanda:v25.2.10"
connect_image="quay.io/debezium/connect:3.3.1.Final"
go_image="golang:1.27"
root="$(cd "$(dirname "$0")/../.." && pwd)"
export MSYS_NO_PATHCONV=1

cleanup() {
  rc=$?
  if [ "$rc" != 0 ]; then
    for c in rabbit pg kafka connect; do
      docker ps -a --filter "name=^$p-$c$" --format "$p-$c: {{.Status}}" 2>/dev/null
      docker logs --tail 15 "$p-$c" 2>&1 | cut -c1-300 | sed "s/^/[$c] /" || true
    done
  fi
  docker rm -f -v "$p-rabbit" "$p-pg" "$p-kafka" "$p-connect" >/dev/null 2>&1 || true
  docker network rm "$p-net" >/dev/null 2>&1 || true
}
trap cleanup EXIT
cleanup
docker network create "$p-net" >/dev/null

envs=""
run=""
case "$what" in
  rabbit|all)
    docker run -d --name "$p-rabbit" --network "$p-net" --memory 512m \
      -e RABBITMQ_DEFAULT_USER=sf -e RABBITMQ_DEFAULT_PASS=test-only "$rabbit_image" >/dev/null
    envs="$envs -e SF_TEST_RABBIT_URL=amqp://sf:test-only@$p-rabbit:5672/"
    run="RabbitLive" ;;
esac
case "$what" in
  debezium|all)
    docker run -d --name "$p-pg" --network "$p-net" --memory 256m \
      -e POSTGRES_PASSWORD=test-only -e POSTGRES_DB=erp "$pg_image" \
      -c wal_level=logical -c max_replication_slots=4 -c max_wal_senders=4 >/dev/null
    docker run -d --name "$p-kafka" --network "$p-net" --memory 1g "$redpanda_image" \
      redpanda start --mode dev-container --smp 1 --memory 512M --overprovisioned \
      --kafka-addr PLAINTEXT://0.0.0.0:9092 --advertise-kafka-addr "PLAINTEXT://$p-kafka:9092" >/dev/null
    for _ in $(seq 1 60); do docker exec "$p-kafka" rpk cluster health 2>/dev/null | grep -q 'Healthy:.*true' && break; sleep 2; done
    docker run -d --name "$p-connect" --network "$p-net" --memory 1280m \
      -e BOOTSTRAP_SERVERS="$p-kafka:9092" -e GROUP_ID=sf-live-connect \
      -e CONFIG_STORAGE_TOPIC=sf_connect_configs -e OFFSET_STORAGE_TOPIC=sf_connect_offsets -e STATUS_STORAGE_TOPIC=sf_connect_statuses \
      -e CONNECT_CONFIG_STORAGE_REPLICATION_FACTOR=1 -e CONNECT_OFFSET_STORAGE_REPLICATION_FACTOR=1 -e CONNECT_STATUS_STORAGE_REPLICATION_FACTOR=1 \
      -e CONNECT_PLUGIN_DISCOVERY=service_load -e HEAP_OPTS="-Xms256m -Xmx768m" "$connect_image" >/dev/null
    for _ in $(seq 1 60); do docker exec "$p-pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1 && break; sleep 2; done
    for _ in $(seq 1 90); do docker exec "$p-connect" curl -fs http://127.0.0.1:8083/connectors >/dev/null 2>&1 && break; sleep 2; done
    docker exec "$p-connect" curl -fs http://127.0.0.1:8083/connectors >/dev/null
    envs="$envs -e SF_TEST_DEBEZIUM_BROKERS=$p-kafka:9092 -e SF_TEST_DEBEZIUM_CONNECT=http://$p-connect:8083"
    envs="$envs -e SF_TEST_DEBEZIUM_PG=postgres://postgres:test-only@$p-pg:5432/erp?sslmode=disable -e SF_TEST_DEBEZIUM_PG_HOST=$p-pg"
    run="${run:+$run|}DebeziumLive" ;;
esac
if [ "$what" = all ]; then run="RabbitLive|DebeziumLive"; fi
if [ -z "$run" ]; then echo "usage: $0 [rabbit|debezium|all]" >&2; exit 2; fi
if [ "$what" != debezium ]; then
  for _ in $(seq 1 60); do
    # Wait on the log, not rabbitmq-diagnostics: a CLI run before the node starts creates the
    # Erlang cookie as root and the node then fails to read it.
    docker logs "$p-rabbit" 2>&1 | grep -q 'Server startup complete' && break; sleep 2
  done
  docker exec -u rabbitmq "$p-rabbit" rabbitmq-diagnostics -q check_port_connectivity >/dev/null
fi

# shellcheck disable=SC2086
docker run --rm --network "$p-net" -v "$root:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build \
  -e GOFLAGS=-buildvcs=false -e SF_REQUIRE_LIVE_TESTS=1 $envs -w /src "$go_image" \
  go test -count=1 -v -run "$run" ./internal/sources/
