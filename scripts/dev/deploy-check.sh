#!/usr/bin/env sh
# Deployment gate: the Helm chart lints and renders with its default values and with a
# multi-replica S3 configuration, refuses configurations whose pods would not share
# artifacts or the bundle signing key, and the Compose file names its import directory.
# Runs helm in the pinned alpine/helm image; needs only Docker.
set -u
export MSYS_NO_PATHCONV=1
ROOT=$(cd "$(dirname "$0")/../.." && (pwd -W 2>/dev/null || pwd))
HELM_IMAGE=${HELM_IMAGE:-alpine/helm:3.19.0}
CHART=deploy/helm/stateforensics
fail=0
helm() { docker run --rm -v "$ROOT:/src" -w /src "$HELM_IMAGE" "$@"; }
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }
has() { printf '%s' "$1" | grep -q -- "$2"; }

helm lint "$CHART" >/dev/null 2>&1 && ok "helm lint (defaults)" || bad "helm lint (defaults)"

out=$(helm template sf "$CHART" 2>&1)
if [ $? -ne 0 ]; then bad "helm template (defaults): $out"; else
  ok "helm template (defaults)"
  has "$out" "kind: PersistentVolumeClaim" && has "$out" "ReadWriteMany" && ok "defaults create a shared ReadWriteMany data claim" || bad "defaults must create a shared data claim"
  has "$out" "claimName: sf-stateforensics-data" && ok "pods mount the shared data claim" || bad "pods must mount the shared data claim"

fi

multi="--set api.replicas=3 --set worker.replicas=2 --set connector.replicas=2 --set s3.enabled=true --set s3.endpoint=https://s3.example.test --set persistence.enabled=false --set bundleSigning.existingSecret=sf-bundle-signing"
out=$(helm template sf "$CHART" $multi 2>&1)
if [ $? -ne 0 ]; then bad "helm template (replicas>1 + s3): $out"; else
  ok "helm template (replicas>1 + s3)"
  has "$out" "replicas: 3" && has "$out" "SF_S3_ENDPOINT" && ok "multi-replica S3 values applied" || bad "multi-replica S3 values not applied"
  [ "$(printf '%s' "$out" | grep -c 'name: sf-bundle-signing')" -ge 3 ] && ok "signing-key secret wired into api, worker and connector" || bad "signing-key secret must be wired into every pod"
fi
# An existing S3 install (s3 + bundleSigning.existingSecret, no persistence value) must keep
# its per-pod /data on upgrade: the default must not create a ReadWriteMany claim, which stays
# Pending on clusters without RWX storage.
s3upg="--set s3.enabled=true --set s3.endpoint=https://s3.example.test --set bundleSigning.existingSecret=sf-bundle-signing"
out=$(helm template sf "$CHART" $s3upg 2>&1)
if [ $? -ne 0 ]; then bad "helm template (s3 upgrade, default persistence): $out"; else
  has "$out" "kind: PersistentVolumeClaim" && bad "s3 install with default persistence must not create a data claim" || ok "s3 install with default persistence keeps per-pod /data (no claim)"
fi
out=$(helm template sf "$CHART" $s3upg --set persistence.enabled=true 2>&1)
if [ $? -ne 0 ]; then bad "helm template (s3 + persistence.enabled=true): $out"; else
  has "$out" "claimName: sf-stateforensics-data" && ok "persistence.enabled=true opts an s3 install into the shared claim" || bad "persistence.enabled=true must create the shared claim with s3"
fi
helm lint "$CHART" $multi >/dev/null 2>&1 && ok "helm lint (replicas>1 + s3)" || bad "helm lint (replicas>1 + s3)"

out=$(helm template sf "$CHART" --set persistence.enabled=false 2>&1) && bad "no shared storage must be refused" || { has "$out" "s3.enabled" && ok "no shared storage refused" || bad "unexpected error: $out"; }
out=$(helm template sf "$CHART" --set persistence.enabled=false --set s3.enabled=true --set s3.endpoint=https://s3.example.test 2>&1) && bad "per-pod signing keys must be refused" || { has "$out" "stateforensics keygen" && ok "per-pod signing keys refused with keygen hint" || bad "unexpected error: $out"; }

# Team profile: separate lab worker pool, quotas and ClickHouse.
team="--set labWorker.enabled=true --set quotas.projectRunning=4 --set quotas.projectQueued=200 --set quotas.poolRunning.core=8 --set quotas.poolRunning.lab=2 --set clickhouse.url=http://clickhouse.analytics.svc:8123 --set clickhouse.existingSecret=sf-clickhouse --set kafka.allowHosts={kafka-0.example.test}"
out=$(helm template sf "$CHART" $team 2>&1)
if [ $? -ne 0 ]; then bad "helm template (team profile): $out"; else
  ok "helm template (team profile)"
  has "$out" "name: sf-stateforensics-lab-worker" && ok "lab worker deployment rendered" || bad "lab worker deployment missing"
  [ "$(printf '%s' "$out" | grep -A1 'name: SF_WORKER_POOLS' | grep -c 'value: core')" -eq 2 ] && ok "api and worker serve the core pool" || bad "api and worker must serve only the core pool"
  printf '%s' "$out" | grep -A1 'name: SF_WORKER_POOLS' | grep -q 'value: lab' && ok "lab worker serves the lab pool" || bad "lab worker must serve the lab pool"
  [ "$(printf '%s' "$out" | grep -c 'name: SF_LAB_PROFILES')" -eq 2 ] && ok "only api and lab worker get a lab profile" || bad "core worker and connector must not get a lab profile"
  has "$out" "values: \[api, lab-worker\]" && ok "lab NetworkPolicy admits api and lab worker only" || bad "lab NetworkPolicy must admit only api and lab worker"
  has "$out" 'value: "core=8,lab=2"' && has "$out" "SF_QUOTA_PROJECT_RUNNING" && ok "quotas rendered" || bad "quotas not rendered"
  has "$out" "SF_CLICKHOUSE_URL" && has "$out" "name: sf-clickhouse" && ok "clickhouse index configured" || bad "clickhouse not configured"
  has "$out" 'value: "kafka-0.example.test"' && ok "kafka broker allowlist rendered" || bad "kafka allowlist not rendered"
fi
helm lint "$CHART" $team >/dev/null 2>&1 && ok "helm lint (team profile)" || bad "helm lint (team profile)"
out=$(helm template sf "$CHART" --set labWorker.enabled=true --set lab.enabled=false 2>&1) && bad "lab worker without lab must be refused" || { has "$out" "labWorker.enabled" && ok "lab worker without lab refused" || bad "unexpected error: $out"; }
out=$(helm template sf "$CHART" 2>&1)
has "$out" "SF_WORKER_POOLS" && bad "default install must not restrict worker pools" || ok "default install keeps every pool on the worker"

grep -rn "sf-engine keygen" deploy >/dev/null && bad "deploy/ refers to a non-existent 'sf-engine keygen'" || ok "no reference to 'sf-engine keygen'"

if grep -q '\${SF_IMPORTS_DIR:-./imports}:/imports:ro' deploy/compose/docker-compose.yml; then ok "compose bind-mounts the import directory"; else bad "compose must bind-mount an explicit import directory"; fi
if command -v docker >/dev/null && docker compose version >/dev/null 2>&1; then
  docker compose -f deploy/compose/docker-compose.yml config -q 2>/dev/null && ok "docker compose config" || bad "docker compose config"
  tc=$(docker compose -f deploy/compose/docker-compose.yml -f deploy/compose/docker-compose.team.yml config 2>&1)
  if [ $? -eq 0 ]; then
    ok "docker compose config (team overlay)"
    printf '%s' "$tc" | grep -q 'SF_WORKER_POOLS: lab' && printf '%s' "$tc" | grep -q 'SF_WORKER_POOLS: core' && ok "team overlay splits core and lab workers" || bad "team overlay must split core and lab workers"
  else bad "docker compose config (team overlay): $tc"; fi
fi
[ $fail -eq 0 ] && echo "deploy-check OK" || { echo "deploy-check FAILED"; exit 1; }
