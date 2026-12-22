#!/usr/bin/env bash
# Installs the Helm chart on a throwaway kind cluster and checks it works: rollout of every
# deployment, /healthz and /readyz through a port-forward, an authenticated API call with the
# bootstrap admin token, and helm test. Used by the CI job helm-kind; locally it needs kind,
# kubectl, helm and docker on PATH and a running kind cluster.
#
#   KIND_CLUSTER=sf-ci SF_IMAGE=stateforensics:ci scripts/dev/helm-kind.sh
#
# The image must already be built (docker build -f deploy/docker/Dockerfile -t stateforensics:ci .).
set -euo pipefail
cd "$(dirname "$0")/../.."
cluster=${KIND_CLUSTER:-sf-ci}
image=${SF_IMAGE:-stateforensics:ci}
ns=sf-ci
release=sf
port=${SF_KIND_PORT:-18080}
fail() { echo "FAIL: $*" >&2; exit 1; }
# grep on a captured body: with pipefail, curl | grep -q fails when grep exits early.
has() { local i=; [ "$1" = -i ] && { i=-i; shift; }; grep -q $i -- "$2" <<<"$1"; }
diag() {
  echo "--- diagnostics"
  kubectl -n "$ns" get pods,svc,pvc -o wide || true
  kubectl -n "$ns" describe pods || true
  for d in $(kubectl -n "$ns" get deploy -o name 2>/dev/null); do kubectl -n "$ns" logs "$d" --all-containers --tail=80 || true; done
}
pf_pid=
cleanup() { rc=$?; [ -n "$pf_pid" ] && kill "$pf_pid" 2>/dev/null; [ $rc -ne 0 ] && diag; exit $rc; }
trap cleanup EXIT

echo "== load $image into kind cluster $cluster"
kind load docker-image "$image" --name "$cluster"
# Shared /data on the single node: a hostPath directory owned by the image's uid.
for node in $(kind get nodes --name "$cluster"); do
  docker exec "$node" sh -c 'mkdir -p /var/local/sf-ci-data && chown 10001:10001 /var/local/sf-ci-data'
done

echo "== prerequisites (PostgreSQL, shared volume, secret)"
kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "$ns" apply -f deploy/helm/ci/kind-prereqs.yaml
kubectl -n "$ns" rollout status deploy/postgres --timeout=300s

echo "== helm install"
repo=${image%:*}
tag=${image##*:}
helm upgrade --install "$release" deploy/helm/stateforensics -n "$ns" -f deploy/helm/ci/values-kind.yaml \
  --set image.repository="$repo" --set image.tag="$tag" --wait --timeout 10m
for d in $(kubectl -n "$ns" get deploy -l app.kubernetes.io/instance="$release" -o name); do
  kubectl -n "$ns" rollout status "$d" --timeout=300s
done

echo "== port-forward and HTTP checks"
svc=$release-stateforensics
kubectl -n "$ns" port-forward "svc/$svc" "$port:8080" >/tmp/sf-kind-pf.log 2>&1 &
pf_pid=$!
for _ in $(seq 1 30); do curl -fsS "http://127.0.0.1:$port/healthz" >/dev/null 2>&1 && break; sleep 1; done
has "$(curl -fsS "http://127.0.0.1:$port/healthz")" '"ok"' || fail "/healthz"
has "$(curl -fsS "http://127.0.0.1:$port/readyz")" '"ready"' || fail "/readyz"
resp=$(curl -s -w '\n%{http_code}' "http://127.0.0.1:$port/v1/projects")
code=${resp##*$'\n'}
[ "$code" = 401 ] || fail "GET /v1/projects without a token answered $code, want 401"
token=$(kubectl -n "$ns" exec "deploy/$release-stateforensics-api" -- cat /data/bootstrap-admin.token | tr -d '\r\n')
[ -n "$token" ] || fail "no bootstrap admin token on the shared volume"
auth=(-H "Authorization: Bearer $token")
created=$(curl -fsS "${auth[@]}" -H 'Content-Type: application/json' -d '{"name":"kind-smoke"}' "http://127.0.0.1:$port/v1/projects") || fail "POST /v1/projects"
echo "$created" | grep -q '"prj_' || fail "project not created: $created"
has "$(curl -fsS "${auth[@]}" "http://127.0.0.1:$port/v1/projects")" 'kind-smoke' || fail "GET /v1/projects does not list the new project"
has -i "$(curl -fsS "http://127.0.0.1:$port/")" '<html' || fail "web UI not served"
has "$(curl -fsS "http://127.0.0.1:$port/metrics")" '^sf_build_info' || fail "/metrics"

echo "== helm test"
helm test "$release" -n "$ns" --logs --timeout 5m

echo
echo "helm-kind OK"
