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

# The API never serves plaintext on the pod network without an explicit setting.
out=$(helm template sf "$CHART" --set api.tls.terminatedUpstream=false 2>&1)
[ $? -ne 0 ] && has "$out" "api.tls.existingSecret" && ok "refuses an API without TLS or a TLS-terminating proxy" || bad "an API without TLS must not render"
out=$(helm template sf "$CHART" --set service.type=LoadBalancer 2>&1)
[ $? -ne 0 ] && has "$out" "NodePort or LoadBalancer" && ok "refuses a LoadBalancer service without TLS" || bad "a LoadBalancer service without TLS must not render"
out=$(helm template sf "$CHART" --set api.tls.existingSecret=sf-api-tls --set api.tls.terminatedUpstream=false 2>&1)
if [ $? -ne 0 ]; then bad "helm template (api tls): $out"; else
  has "$out" "SF_TLS_CERT" && has "$out" "secretName: sf-api-tls" && has "$out" "scheme: HTTPS" && ok "api.tls.existingSecret mounts the certificate and probes use HTTPS" || bad "api TLS secret not wired"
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

grep -rn "sf-engine keygen" deploy >/dev/null && bad "deploy/ refers to a non-existent 'sf-engine keygen'" || ok "no reference to 'sf-engine keygen'"

if grep -q '\${SF_IMPORTS_DIR:-./imports}:/imports:ro' deploy/compose/docker-compose.yml; then ok "compose bind-mounts the import directory"; else bad "compose must bind-mount an explicit import directory"; fi
if command -v docker >/dev/null && docker compose version >/dev/null 2>&1; then
  docker compose -f deploy/compose/docker-compose.yml config -q 2>/dev/null && ok "docker compose config" || bad "docker compose config"
fi
[ $fail -eq 0 ] && echo "deploy-check OK" || { echo "deploy-check FAILED"; exit 1; }
