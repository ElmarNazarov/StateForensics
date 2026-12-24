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
  has "$out" "prometheus.io/scrape" && has "$out" "SF_METRICS_LISTEN" && ok "pods expose /metrics with scrape annotations" || bad "pods must expose /metrics (metrics.enabled)"
  has "$out" 'SF_OTEL_EXPORTER' && has "$out" '"none"' && ! has "$out" "OTEL_EXPORTER_OTLP_ENDPOINT" && ok "trace export is off by default" || bad "trace export must be off by default"
  # The lab NetworkPolicy denies all egress and admits ingress only from api and worker.
  np=$(printf '%s\n' "$out" | awk '/^---/{p=0} /name: sf-stateforensics-lab-isolation/{p=1} p')
  if has "$np" "policyTypes: \[Ingress, Egress\]" && has "$np" "egress: \[\]" && has "$np" "values: \[api, worker\]"; then ok "lab NetworkPolicy: no egress, ingress from api/worker only"; else bad "lab NetworkPolicy must deny egress and admit only api/worker"; fi

fi

# The API never serves plaintext on the pod network without an explicit setting.
out=$(helm template sf "$CHART" --set api.tls.terminatedUpstream=false 2>&1)
[ $? -ne 0 ] && has "$out" "api.tls.existingSecret" && ok "refuses an API without TLS or a TLS-terminating proxy" || bad "an API without TLS must not render"
out=$(helm template sf "$CHART" --set service.type=LoadBalancer 2>&1)
[ $? -ne 0 ] && has "$out" "NodePort or LoadBalancer" && ok "refuses a LoadBalancer service without TLS" || bad "a LoadBalancer service without TLS must not render"
out=$(helm template sf "$CHART" --set api.tls.existingSecret=sf-api-tls --set api.tls.terminatedUpstream=false 2>&1)
if [ $? -ne 0 ]; then bad "helm template (api tls): $out"; else
  has "$out" "SF_TLS_CERT" && has "$out" "secretName: sf-api-tls" && has "$out" "scheme: HTTPS" && ok "api.tls.existingSecret mounts the certificate and probes use HTTPS" || bad "api TLS secret not wired"
fi

multi="--set api.replicas=3 --set worker.replicas=2 --set connector.replicas=2 --set s3.enabled=true --set s3.endpoint=s3.example.test --set persistence.enabled=false --set bundleSigning.existingSecret=sf-bundle-signing"
out=$(helm template sf "$CHART" $multi 2>&1)
if [ $? -ne 0 ]; then bad "helm template (replicas>1 + s3): $out"; else
  ok "helm template (replicas>1 + s3)"
  has "$out" "replicas: 3" && has "$out" "SF_S3_ENDPOINT" && ok "multi-replica S3 values applied" || bad "multi-replica S3 values not applied"
  [ "$(printf '%s' "$out" | grep -c 'name: sf-bundle-signing')" -ge 3 ] && ok "signing-key secret wired into api, worker and connector" || bad "signing-key secret must be wired into every pod"
fi
# An existing S3 install (s3 + bundleSigning.existingSecret, no persistence value) must keep
# its per-pod /data on upgrade: the default must not create a ReadWriteMany claim, which stays
# Pending on clusters without RWX storage.
s3upg="--set s3.enabled=true --set s3.endpoint=s3.example.test --set bundleSigning.existingSecret=sf-bundle-signing"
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
out=$(helm template sf "$CHART" --set persistence.enabled=false --set s3.enabled=true --set s3.endpoint=s3.example.test 2>&1) && bad "per-pod signing keys must be refused" || { has "$out" "stateforensics keygen" && ok "per-pod signing keys refused with keygen hint" || bad "unexpected error: $out"; }

out=$(helm template sf "$CHART" $s3upg --set s3.endpoint=https://s3.example.test/stateforensics 2>&1) && bad "an s3.endpoint with a path must be refused" || { has "$out" "without a path" && ok "s3.endpoint with a path refused" || bad "unexpected error: $out"; }

out=$(helm template sf "$CHART" --set otel.exporter=otlp --set otel.otlpEndpoint=http://otel-collector:4318 --set metrics.tokenSecret=sf-metrics 2>&1)
if [ $? -ne 0 ]; then bad "helm template (otlp + metrics token): $out"; else
  has "$out" "OTEL_EXPORTER_OTLP_ENDPOINT" && has "$out" "name: \"sf-metrics\", key: SF_METRICS_TOKEN" && ok "otlp exporter and metrics token secret wired" || bad "otlp exporter / metrics token not wired"
fi

# Prometheus scrape config and alert rules (promtool in the pinned Prometheus image).
PROM_IMAGE=${PROM_IMAGE:-prom/prometheus:v3.5.0}
promtool() { docker run --rm -v "$ROOT:/src" -w /src --entrypoint promtool "$PROM_IMAGE" "$@"; }
promtool check rules deploy/observability/prometheus/alerts.yaml >/dev/null 2>&1 && ok "promtool check rules" || bad "promtool check rules: $(promtool check rules deploy/observability/prometheus/alerts.yaml 2>&1 | tail -5)"

# Team profile: separate lab worker pool, quotas and ClickHouse.
team="--set labWorker.enabled=true --set-json labWorker.networkPolicy.egress=[{\"to\":[{\"ipBlock\":{\"cidr\":\"10.0.12.5/32\"}}],\"ports\":[{\"port\":5432}]}] --set quotas.projectRunning=4 --set quotas.projectQueued=200 --set quotas.poolRunning.core=8 --set quotas.poolRunning.lab=2 --set clickhouse.url=http://clickhouse.analytics.svc:8123 --set clickhouse.existingSecret=sf-clickhouse --set kafka.allowHosts={kafka-0.example.test}"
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

# Team profile, spec §11 "separate networks and secret scope": lab workers get single
# non-source keys instead of the whole Secret, no source egress allowlist, no /imports and
# an empty /data/secrets, and a NetworkPolicy that allows only DNS, the lab and the listed
# database egress. Every deployment spreads its replicas across nodes.
out=$(helm template sf "$CHART" $team --set imports.existingClaim=sf-imports --set lab.nodeSelector.pool=lab --set labWorker.nodeSelector.pool=lab --set nodeSelector.pool=core 2>&1)
if [ $? -ne 0 ]; then bad "helm template (team scope): $out"; else
  lw=$(printf '%s\n' "$out" | awk '/^---/{p=0} /^  name: sf-stateforensics-lab-worker$/{p=1} p')
  if printf '%s' "$lw" | grep -A1 'secretRef:' | grep -q 'name: stateforensics$'; then bad "lab worker must not get the whole existingSecret"; else ok "lab worker does not get the whole existingSecret"; fi
  printf '%s' "$lw" | grep -q 'secretKeyRef: { name: stateforensics, key: SF_DATABASE_URL }' && printf '%s' "$lw" | grep -q 'key: SF_LAB_SECRET' && ok "lab worker gets SF_DATABASE_URL and SF_LAB_SECRET as single keys" || bad "lab worker must get SF_DATABASE_URL and SF_LAB_SECRET as single keys"
  printf '%s' "$lw" | grep -q 'key: SF_SCHEDULE_SIGNING_KEY, optional: true' && printf '%s' "$lw" | grep -q 'key: SF_BUNDLE_SIGNING_KEY, optional: true' && printf '%s' "$lw" | grep -q 'key: SF_AUDIT_TRUSTED_KEYS, optional: true' && ok "lab worker shares the deployment keys kept in the Secret" || bad "lab worker must get the deployment signing keys (optional single keys)"
  has "$lw" "SF_ALLOW_HOSTS" && bad "lab worker must not get the source egress allowlist" || ok "lab worker has no source egress allowlist"
  has "$lw" "SF_CLICKHOUSE_URL" && bad "lab worker must not sync the ClickHouse index" || ok "lab worker does not sync ClickHouse"
  has "$lw" "mountPath: /data/secrets, readOnly: true" && ok "lab worker hides /data/secrets" || bad "lab worker must hide /data/secrets"
  has "$lw" "claimName: sf-imports" && bad "lab worker must not mount source imports" || ok "lab worker does not mount source imports"
  printf '%s' "$out" | grep -q "claimName: sf-imports" && ok "core pods mount source imports" || bad "core pods must mount imports.existingClaim"
  cw=$(printf '%s\n' "$out" | awk '/^---/{p=0} /^  name: sf-stateforensics-connector$/{p=1} p')
  printf '%s' "$cw" | grep -A1 'secretRef:' | grep -q 'name: stateforensics$' && ok "connector keeps the source credentials Secret" || bad "connector must get existingSecret"
  np=$(printf '%s\n' "$out" | awk '/^---/{p=0} /^  name: sf-stateforensics-lab-worker-egress$/{p=1} p')
  if has "$np" "policyTypes: \[Ingress, Egress\]" && has "$np" "k8s-app: kube-dns" && has "$np" "app.kubernetes.io/component: lab }" && has "$np" "port: 8099" && has "$np" "cidr: 10.0.12.5/32" && has "$np" "port: 9464"; then
    ok "lab worker NetworkPolicy: DNS, lab, listed database egress; metrics ingress only"; else bad "lab worker NetworkPolicy missing or incomplete"; fi
  [ "$(printf '%s' "$out" | grep -c 'topologySpreadConstraints:')" -eq 5 ] && ok "every deployment spreads across nodes" || bad "api, worker, connector, lab worker and lab must have topologySpreadConstraints"
  [ "$(printf '%s' "$out" | grep -A1 'nodeSelector:' | grep -c 'pool: lab')" -eq 2 ] && [ "$(printf '%s' "$out" | grep -A1 'nodeSelector:' | grep -c 'pool: core')" -eq 3 ] && ok "lab and lab worker on lab nodes, the rest on the default nodes" || bad "nodeSelector overrides not applied"
fi
out=$(helm template sf "$CHART" --set labWorker.enabled=true 2>&1) && bad "lab worker without database egress must be refused" || { has "$out" "labWorker.networkPolicy.egress" && ok "lab worker NetworkPolicy without database egress refused" || bad "unexpected error: $out"; }
out=$(helm template sf "$CHART" --set labWorker.enabled=true --set labWorker.networkPolicy.enabled=false 2>&1)
[ $? -eq 0 ] && ! has "$out" "lab-worker-egress" && ok "lab worker NetworkPolicy can be turned off" || bad "labWorker.networkPolicy.enabled=false must render without the policy"
out=$(helm template sf "$CHART" 2>&1)
has "$out" "whenUnsatisfiable: ScheduleAnyway" && ok "default spread is soft (single-node clusters stay schedulable)" || bad "default topology spread must be ScheduleAnyway"
out=$(helm template sf "$CHART" --set labWorker.enabled=true --set lab.enabled=false 2>&1) && bad "lab worker without lab must be refused" || { has "$out" "labWorker.enabled" && ok "lab worker without lab refused" || bad "unexpected error: $out"; }
out=$(helm template sf "$CHART" 2>&1)
has "$out" "SF_WORKER_POOLS" && bad "default install must not restrict worker pools" || ok "default install keeps every pool on the worker"

grep -rn "sf-engine keygen" deploy >/dev/null && bad "deploy/ refers to a non-existent 'sf-engine keygen'" || ok "no reference to 'sf-engine keygen'"

if grep -q '\${SF_IMPORTS_DIR:-./imports}:/imports:ro' deploy/compose/docker-compose.yml; then ok "compose bind-mounts the import directory"; else bad "compose must bind-mount an explicit import directory"; fi
if command -v docker >/dev/null && docker compose version >/dev/null 2>&1; then
  docker compose -f deploy/compose/docker-compose.yml config -q 2>/dev/null && ok "docker compose config" || bad "docker compose config"
  docker compose -f deploy/compose/docker-compose.yml --profile observability config -q 2>/dev/null && ok "docker compose config (observability profile)" || bad "docker compose config (observability profile)"
  tc=$(docker compose -f deploy/compose/docker-compose.yml -f deploy/compose/docker-compose.team.yml config 2>&1)
  if [ $? -eq 0 ]; then
    ok "docker compose config (team overlay)"
    printf '%s' "$tc" | grep -q 'SF_WORKER_POOLS: lab' && printf '%s' "$tc" | grep -q 'SF_WORKER_POOLS: core' && ok "team overlay splits core and lab workers" || bad "team overlay must split core and lab workers"
  else bad "docker compose config (team overlay): $tc"; fi
fi
[ $fail -eq 0 ] && echo "deploy-check OK" || { echo "deploy-check FAILED"; exit 1; }
