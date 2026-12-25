#!/usr/bin/env bash
# Installs the Helm chart (team profile) on a throwaway multi-node kind cluster with a CNI that
# enforces NetworkPolicy, then proves what a single-node install cannot (spec §11, §13; SF-FR-39,
# SF-NFR-13, SF-NFR-14, SF-NFR-17):
#   1. replicas are spread across nodes; the lab and lab workers run on the lab node;
#   2. network isolation, probed from inside the pods: the lab cannot reach the database, the
#      connector, a source endpoint, DNS or the internet; lab workers reach only DNS, the lab
#      and the database (not the connector, the API, a source endpoint or the internet); the
#      connector and core workers cannot reach the lab; positive controls show every target
#      answers when policy allows it;
#   3. secret scope: a canary source credential (env and file://) and the source imports are
#      visible to the connector but not to the lab workers;
#   4. node loss: a core node running an ingest job is killed; the job's lease expires, it
#      is re-run on a surviving node and succeeds, new jobs run and the API Service keeps
#      answering.
# Used by the CI job helm-multinode. Needs kind, kubectl, helm, jq, curl and docker on PATH;
# creates the cluster itself and deletes it at the end (SF_KEEP_CLUSTER=1 keeps it).
#
#   SF_IMAGE=stateforensics:ci scripts/dev/helm-multinode.sh
#
# The image must already be built (docker build -f deploy/docker/Dockerfile -t stateforensics:ci .).
# SF_MN_REPORT=<file> writes a JSON summary of the measured values. When the script itself
# runs in a container on the same Docker host, set KIND_INTERNAL_KUBECONFIG=1: it joins the
# kind network and talks to the API server by its internal address. SF_SHARED_DIR is a path
# on the Docker host mounted into every node (default: $RUNNER_TEMP or /tmp + /sf-mn-shared).
set -euo pipefail
cd "$(dirname "$0")/../.."
cluster=${KIND_CLUSTER:-sf-mn}
image=${SF_IMAGE:-stateforensics:ci}
node_image=${KIND_NODE_IMAGE:-kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5}
calico_version=v3.33.1
calico_sha256=3368e62807b949438842e31f46c9b6df741731b4c755d0a622dd062b2cb20495
probe_image=busybox:1.37
shared=${SF_SHARED_DIR:-${RUNNER_TEMP:-/tmp}/sf-mn-shared}
rows=${SF_MN_ROWS:-120000}
sources=${SF_MN_SOURCES:-6}
ns=sf-mn
release=sf
svc=$release-stateforensics
cp=$cluster-control-plane
tmp=$(mktemp -d)
fail() { echo "FAIL: $*" >&2; exit 1; }
ok() { echo "ok   $*"; }
step() { echo; echo "== $*"; }
diag() {
  echo "--- diagnostics"
  kubectl get nodes -o wide || true
  kubectl -n "$ns" get pods,svc,pvc,networkpolicy -o wide || true
  kubectl -n "$ns" get events --sort-by=.lastTimestamp | tail -60 || true
  # Cluster services the API path depends on (CoreDNS, kube-proxy, Calico) and which API pods
  # the Service still sends traffic to.
  kubectl -n kube-system get pods -o wide || true
  kubectl -n "$ns" get endpointslices -l kubernetes.io/service-name="$svc" -o yaml 2>/dev/null | grep -E 'addresses:|- [0-9]|ready:|serving:|terminating:|nodeName:' || true
  kubectl -n "$ns" exec probe -c probe -- nslookup "$svc" 2>&1 | tail -4 || true
  for d in $(kubectl -n "$ns" get deploy -o name 2>/dev/null); do kubectl -n "$ns" logs "$d" --all-containers --tail=60 || true; done
  # Where jobs stand and what the database waits on: a session of a lost node that still
  # holds locks shows up as "idle in transaction" with others waiting on Lock.
  if declare -F api >/dev/null && [ -n "${token:-}" ]; then
    for id in "${jobs[@]:-}"; do
      [ -n "$id" ] && api GET "/v1/jobs/$id" 2>/dev/null | jq -c '{id, state, attempts, lease_owner, events: [.events[]? | .type + ": " + .message]}' || true
    done
  fi
  kubectl -n "$ns" exec deploy/postgres -- psql -U stateforensics -d stateforensics -c \
    "SELECT pid, client_addr, state, wait_event_type, wait_event, now() - state_change AS for, left(query, 60) AS query FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() ORDER BY state_change" || true
}
cleanup() {
  rc=$?
  [ $rc -ne 0 ] && diag
  if [ "${SF_KEEP_CLUSTER:-0}" != 1 ]; then
    docker exec "$cp" sh -c 'rm -rf /var/local/sf-shared/data /var/local/sf-shared/imports' >/dev/null 2>&1 || true
    kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
  fi
  rm -rf "$tmp"
  exit $rc
}
trap cleanup EXIT

if [ "${SF_MN_REUSE:-0}" = 1 ]; then
  # Re-run the checks on a cluster kept by an earlier run (SF_KEEP_CLUSTER=1).
  if [ "${KIND_INTERNAL_KUBECONFIG:-0}" = 1 ]; then
    docker network connect kind "$(hostname)" 2>/dev/null || true
    kind get kubeconfig --name "$cluster" --internal >"$tmp/kubeconfig"
    export KUBECONFIG="$tmp/kubeconfig"
  fi
else
step "kind cluster $cluster: 1 control plane + 3 workers, default CNI disabled"
sed "s|__SHARED__|$shared|g" deploy/helm/ci/kind-multinode.yaml >"$tmp/kind.yaml"
kind create cluster --name "$cluster" --image "$node_image" --config "$tmp/kind.yaml" --wait 0s
if [ "${KIND_INTERNAL_KUBECONFIG:-0}" = 1 ]; then
  docker network connect kind "$(hostname)" 2>/dev/null || true
  kind get kubeconfig --name "$cluster" --internal >"$tmp/kubeconfig"
  export KUBECONFIG="$tmp/kubeconfig"
fi

step "Calico $calico_version (manifest pinned by SHA-256)"
curl -fsSL "https://raw.githubusercontent.com/projectcalico/calico/$calico_version/manifests/calico.yaml" -o "$tmp/calico.yaml"
echo "$calico_sha256  $tmp/calico.yaml" | sha256sum -c - >/dev/null || fail "calico.yaml does not match the pinned SHA-256"
kubectl apply -f "$tmp/calico.yaml" >/dev/null
kubectl -n kube-system rollout status ds/calico-node --timeout=600s
kubectl -n kube-system rollout status deploy/calico-kube-controllers --timeout=300s
kubectl wait nodes --all --for=condition=Ready --timeout=300s
mapfile -t workers < <(kubectl get nodes -l '!node-role.kubernetes.io/control-plane' -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')
[ "${#workers[@]}" = 3 ] || fail "want 3 worker nodes, got ${#workers[@]}"
kubectl get nodes -L stateforensics.io/pool

step "cluster DNS spread over nodes"
# CoreDNS is scheduled as soon as the first node turns Ready after the CNI install, so both
# replicas often land on the same node (kubeadm asks for anti-affinity only as a preference).
# When that node is the one the node-loss check kills, cluster DNS is gone until the taint
# manager evicts the pods 300 s later: every Service name stops resolving, the job polls
# below cannot reach the API although the jobs themselves finish, and the check fails at its
# 300 s deadline. Make the anti-affinity a hard rule, so losing one node never takes all of
# cluster DNS with it, and prove the spread.
kubectl -n kube-system patch deploy coredns --type merge -p '{"spec":{"template":{"spec":{"affinity":{"podAntiAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[{"labelSelector":{"matchLabels":{"k8s-app":"kube-dns"}},"topologyKey":"kubernetes.io/hostname"}]}}}}}}' >/dev/null
kubectl -n kube-system rollout status deploy/coredns --timeout=300s
dns_nodes=$(kubectl -n kube-system get pods -l k8s-app=kube-dns --field-selector=status.phase=Running -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort -u | grep -c . || true)
[ "$dns_nodes" -ge 2 ] || fail "CoreDNS replicas run on $dns_nodes node(s); want at least 2"
ok "CoreDNS replicas on $dns_nodes distinct nodes"

step "images and shared volumes"
kind load docker-image "$image" --name "$cluster" --nodes "$(IFS=,; echo "${workers[*]}")"
docker exec "$cp" sh -c 'mkdir -p /var/local/sf-shared/data/secrets/prj_canary /var/local/sf-shared/imports &&
  echo sf-canary-file-credential-not-real >/var/local/sf-shared/data/secrets/prj_canary/DSN &&
  chown -R 10001:10001 /var/local/sf-shared/data && chmod 0700 /var/local/sf-shared/data/secrets'
# Synthetic bulk export: large enough that an ingest job is still running when its node is
# killed.
awk -v n="$rows" 'BEGIN { print "order_no,line,qty,status,updated_at"; for (i = 1; i <= n; i++) printf "%d,%d,%d,APPROVED,2026-12-19T10:00:00Z\n", 100000 + int(i / 4), i % 4 + 1, i % 50 + 1 }' >"$tmp/bulk.csv"
docker cp examples/erp-demo/erp_order_lines.csv "$cp:/var/local/sf-shared/imports/erp_order_lines.csv"
docker cp "$tmp/bulk.csv" "$cp:/var/local/sf-shared/imports/bulk.csv"
docker exec "$cp" chmod -R a+rX /var/local/sf-shared/imports
rm -f "$tmp/bulk.csv"

step "prerequisites (PostgreSQL, volumes, secret, source stand-in, probe pod)"
kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$ns" apply -f deploy/helm/ci/multinode-prereqs.yaml >/dev/null
kubectl -n "$ns" rollout status deploy/postgres --timeout=300s
kubectl -n "$ns" rollout status deploy/source-fixture --timeout=300s
kubectl -n "$ns" wait pod/probe --for=condition=Ready --timeout=300s

step "helm install (team profile)"
helm upgrade --install "$release" deploy/helm/stateforensics -n "$ns" -f deploy/helm/ci/values-multinode.yaml \
  --set image.repository="${image%:*}" --set image.tag="${image##*:}" --wait --timeout 10m
for d in $(kubectl -n "$ns" get deploy -l app.kubernetes.io/instance="$release" -o name); do
  kubectl -n "$ns" rollout status "$d" --timeout=300s
done

fi

step "placement: spread across nodes, lab on the lab node"
kubectl -n "$ns" get pods -o wide
kubectl -n "$ns" get pods -l app.kubernetes.io/instance="$release" -o json >"$tmp/pods.json"
nodes_json=$(kubectl get nodes -o json | jq -c '[.items[] | {name: .metadata.name, pool: (.metadata.labels["stateforensics.io/pool"] // "control-plane")}]')
placement=$(jq -c --argjson nodes "$nodes_json" '
  [.items[] | {pod: .metadata.name, c: .metadata.labels["app.kubernetes.io/component"], node: .spec.nodeName}] as $p
  | ($nodes | map({(.name): .pool}) | add) as $pool
  | ($p | group_by(.c) | map({key: .[0].c, value: {pods: length, nodes: (map(.node) | unique | length), pools: (map($pool[.node]) | unique)}}) | from_entries)
    + {distinct_nodes: ($p | map(.node) | unique | length)}' "$tmp/pods.json")
echo "$placement" | jq .
for c in api worker; do
  [ "$(jq -r ".\"$c\".nodes" <<<"$placement")" = 2 ] || fail "$c replicas must run on 2 different nodes"
  [ "$(jq -r ".\"$c\".pools | join(\",\")" <<<"$placement")" = core ] || fail "$c must run on core nodes only"
done
ok "api and worker replicas each spread over 2 core nodes"
[ "$(jq -r '.connector.pools | join(",")' <<<"$placement")" = core ] || fail "connector must run on a core node"
[ "$(jq -r '."lab-worker".pools | join(",")' <<<"$placement")" = lab ] || fail "lab workers must run on the lab node"
[ "$(jq -r '.lab.pools | join(",")' <<<"$placement")" = lab ] || fail "the lab must run on the lab node"
ok "lab and lab workers on the lab node only; connector on a core node"
[ "$(jq -r .distinct_nodes <<<"$placement")" = 3 ] || fail "the release must use all 3 worker nodes"
ok "release pods use all 3 worker nodes"

pod_of() { kubectl -n "$ns" get pods -l "app.kubernetes.io/instance=$release,app.kubernetes.io/component=$1" -o jsonpath='{.items[0].metadata.name}'; }
ip_of_pod() { kubectl -n "$ns" get pod "$1" -o jsonpath='{.status.podIP}'; }
ip_of_svc() { kubectl -n "$ns" get svc "$1" -o jsonpath='{.spec.clusterIP}'; }
api_pod=$(pod_of api); worker_pod=$(pod_of worker); conn_pod=$(pod_of connector); lw_pod=$(pod_of lab-worker); lab_pod=$(pod_of lab)
pg_ip=$(ip_of_svc postgres); lab_ip=$(ip_of_svc "$svc-lab"); api_ip=$(ip_of_svc "$svc"); src_ip=$(ip_of_svc source-fixture)
conn_ip=$(ip_of_pod "$conn_pod")
# An internet address the cluster can reach without policy (the connector's control probe).
internet=${SF_MN_INTERNET:-$(docker exec "$cp" getent ahostsv4 github.com | awk 'NR == 1 { print $1 }')}
[ -n "$internet" ] || fail "cannot resolve an internet address (set SF_MN_INTERNET)"

# Runs a script in an ephemeral busybox container of a pod: it shares the pod's network
# namespace, so the pod's NetworkPolicy applies to it. Prints the container's output.
dbg=0
run_id=$(date +%s)
in_pod() {
  local pod=$1 target=$2 script=$3 c st=
  dbg=$((dbg + 1)); c=probe-$run_id-$dbg
  kubectl -n "$ns" debug "pod/$pod" --image="$probe_image" --target="$target" --container="$c" --profile=general --quiet -- sh -c "$script" >/dev/null 2>"$tmp/debug.err" ||
    fail "kubectl debug $pod: $(cat "$tmp/debug.err")"
  for _ in $(seq 1 150); do
    st=$(kubectl -n "$ns" get pod "$pod" -o jsonpath="{.status.ephemeralContainerStatuses[?(@.name==\"$c\")].state.terminated.reason}")
    [ -n "$st" ] && break
    sleep 1
  done
  [ -n "$st" ] || fail "probe container $c in $pod did not finish"
  kubectl -n "$ns" logs "$pod" -c "$c"
}
# probe POD CONTAINER WHO check... ; check = label|host|port|want (want: open or blocked;
# port dns: resolve host by name).
probes=0
probe_log=
probe() {
  local pod=$1 target=$2 who=$3 script="" chk label host port want got out
  shift 3
  for chk in "$@"; do
    IFS='|' read -r label host port want <<<"$chk"
    if [ "$port" = dns ]; then
      script+="if timeout 8 nslookup $host >/dev/null 2>&1; then echo 'R $label open'; else echo 'R $label blocked'; fi; "
    else
      script+="if nc -z -w 4 $host $port 2>/dev/null; then echo 'R $label open'; else echo 'R $label blocked'; fi; "
    fi
  done
  out=$(in_pod "$pod" "$target" "$script")
  for chk in "$@"; do
    IFS='|' read -r label host port want <<<"$chk"
    got=$(awk -v l="$label" '$1 == "R" && $2 == l { print $3 }' <<<"$out")
    [ "$got" = "$want" ] || fail "$who -> $label ($host:$port): $got, want $want"
    ok "$who -> $label: $got"
    probes=$((probes + 1))
    probe_log+="$who|$label|$got"$'\n'
  done
}

step "network isolation, probed from inside the pods (Calico enforces NetworkPolicy)"
# Positive controls: every target answers a client that no policy restricts, and the
# connector (source egress) reaches the source stand-in and the internet.
probe probe probe "control-plane client" \
  "database|$pg_ip|5432|open" "connector-metrics|$conn_ip|9464|open" "source-endpoint|$src_ip|8080|open" \
  "api|$api_ip|8080|open" "lab|$lab_ip|8099|blocked"
probe "$conn_pod" connector connector \
  "source-endpoint|$src_ip|8080|open" "internet|$internet|443|open" "database|$pg_ip|5432|open" "lab|$lab_ip|8099|blocked"
probe "$worker_pod" worker "core worker" "lab|$lab_ip|8099|blocked" "database|$pg_ip|5432|open"
probe "$api_pod" api api "lab|$lab_ip|8099|open"
# The lab worker reaches only what rehearsals need.
probe "$lw_pod" lab-worker "lab worker" \
  "dns|$svc-lab.$ns.svc.cluster.local|dns|open" "lab|$lab_ip|8099|open" "database|$pg_ip|5432|open" \
  "connector-metrics|$conn_ip|9464|blocked" "api|$api_ip|8080|blocked" "source-endpoint|$src_ip|8080|blocked" \
  "internet|$internet|443|blocked" "internet-by-name|example.com|443|blocked"
# The lab fixture sends nothing.
probe "$lab_pod" lab lab \
  "database|$pg_ip|5432|blocked" "connector-metrics|$conn_ip|9464|blocked" "source-endpoint|$src_ip|8080|blocked" \
  "api|$api_ip|8080|blocked" "internet|$internet|443|blocked" "dns|kubernetes.default.svc.cluster.local|dns|blocked"

step "secret scope: connector credentials are not in the lab worker"
# Runs in the application container itself (kubectl exec): its environment and file system
# as the application sees them.
scope_script='for k in SF_SECRET_PRJ_CANARY__DSN SF_DATABASE_URL SF_LAB_SECRET; do
  if env | grep -q "^$k="; then echo "R $k present"; else echo "R $k absent"; fi
done
if [ -e /data/secrets/prj_canary/DSN ]; then echo "R file-secret present"; else echo "R file-secret absent"; fi
if [ -e /imports/bulk.csv ]; then echo "R imports present"; else echo "R imports absent"; fi
if [ -e /data/bootstrap-admin.token ]; then echo "R shared-data present"; else echo "R shared-data absent"; fi'
check_scope() {
  local who=$1 out=$2 want got kv
  shift 2
  for kv in "$@"; do
    got=$(awk -v l="${kv%%=*}" '$1 == "R" && $2 == l { print $3 }' <<<"$out")
    want=${kv#*=}
    [ "$got" = "$want" ] || fail "$who: ${kv%%=*} is $got, want $want"
    ok "$who: ${kv%%=*} $got"
  done
}
check_scope connector "$(kubectl -n "$ns" exec "$conn_pod" -c connector -- sh -c "$scope_script")" \
  SF_SECRET_PRJ_CANARY__DSN=present SF_DATABASE_URL=present file-secret=present imports=present shared-data=present
for p in $(kubectl -n "$ns" get pods -l "app.kubernetes.io/component=lab-worker" -o jsonpath='{.items[*].metadata.name}'); do
  check_scope "lab worker $p" "$(kubectl -n "$ns" exec "$p" -c lab-worker -- sh -c "$scope_script")" \
    SF_SECRET_PRJ_CANARY__DSN=absent SF_DATABASE_URL=present SF_LAB_SECRET=present file-secret=absent imports=absent shared-data=present
done
envfrom=$(kubectl -n "$ns" get deploy "$svc-lab-worker" -o jsonpath='{.spec.template.spec.containers[0].envFrom}')
grep -q '"name":"stateforensics"' <<<"$envfrom" && fail "lab worker deployment imports the whole Secret"
ok "lab worker deployment does not import the whole Secret"

step "API and jobs"
token=$(docker exec "$cp" cat /var/local/sf-shared/data/bootstrap-admin.token | tr -d '\r\n')
[ -n "$token" ] || fail "no bootstrap admin token on the shared volume"
# api METHOD PATH [BODY] [TOKEN] [IDEMPOTENCY-KEY]: a call from the probe pod on the control plane.
api() {
  local m=$1 p=$2 b=${3:-} t=${4:-$token} idem=${5:-}
  local args=(-q -O- -T 15 --header "Authorization: Bearer $t")
  [ -n "$idem" ] && args+=(--header "Idempotency-Key: $idem")
  if [ "$m" = POST ]; then
    [ -n "$b" ] || b='{}'
    args+=(--header 'Content-Type: application/json' --post-data "$b")
  fi
  kubectl -n "$ns" exec probe -c probe -- wget "${args[@]}" "http://$svc:8080$p"
}
prj=$(api POST /v1/projects '{"name":"multinode"}' | jq -r .id)
[[ "$prj" == prj_* ]] || fail "project not created"
carol=$(api POST /v1/tokens '{"subject":"carol"}' | jq -r .token)
api POST "/v1/projects/$prj/members" '{"subject":"carol","role":"admin"}' >/dev/null
spec() { jq -cn --arg id "$1" --arg loc "$2" '{sourceId: $id, adapter: "csv-v1", location: $loc, schemaVersion: "erp-v1",
  scope: {entityType: "order_line"}, keys: {order_line: ["order_no", "line"]},
  fields: {order_no: {type: "id"}, line: {type: "id"}, qty: {type: "integer"}, status: {type: "string"}},
  time: {observedZone: "UTC", eventTimeField: "updated_at"}, completeness: "declared-complete"}'; }
src_ids=()
for i in $(seq 1 "$sources"); do
  sid=$(api POST "/v1/projects/$prj/sources" "$(spec "bulk$i" bulk.csv)" | jq -r .id)
  api POST "/v1/projects/$prj/sources/$sid/validate" >/dev/null
  if api POST "/v1/projects/$prj/sources/$sid/approve" >/dev/null 2>&1; then fail "the author approved its own source"; fi
  api POST "/v1/projects/$prj/sources/$sid/approve" '' "$carol" >/dev/null
  src_ids+=("$sid")
done
ok "$sources file sources registered and approved by a second admin (four eyes)"

job_state() { api GET "/v1/jobs/$1" | jq -r '[.state, .attempts, (.lease_owner // "")] | join(" ")'; }
wait_jobs() { # timeout ids...
  local deadline=$(( $(date +%s) + $1 )) id st left polls=0 unanswered=0
  shift
  while :; do
    left=0
    for id in "$@"; do
      st=$(job_state "$id" 2>/dev/null | awk '{print $1}')
      polls=$((polls + 1))
      [ -n "$st" ] || unanswered=$((unanswered + 1))
      case "$st" in SUCCEEDED) ;; FAILED|CANCELLED) fail "job $id ended $st: $(api GET "/v1/jobs/$id" | jq -c '{error, error_code, events}')";; *) left=$((left + 1));; esac
    done
    [ $left = 0 ] && return 0
    if [ "$(date +%s)" -ge "$deadline" ]; then
      echo "wait_jobs: $left job(s) not seen SUCCEEDED; $unanswered of $polls job polls got no answer from the API" >&2
      return 1
    fi
    sleep 2
  done
}

step "baseline: one ingest job end to end"
t=$(date +%s)
base=$(api POST "/v1/projects/$prj/sources/${src_ids[0]}/snapshot" '' '' "base-$t" | jq -r .id)
wait_jobs 300 "$base" || fail "baseline ingest job did not finish"
base_s=$(( $(date +%s) - t ))
ok "baseline ingest of $rows rows took ${base_s}s"

step "node loss: kill a core node while it runs an ingest job"
jobs=()
for i in $(seq 1 "$sources"); do
  jobs+=("$(api POST "/v1/projects/$prj/sources/${src_ids[$((i - 1))]}/snapshot" '' '' "loss-$i-$(date +%s)" | jq -r .id)")
done
podnode=$(kubectl -n "$ns" get pods -l app.kubernetes.io/instance="$release" -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.spec.nodeName}{"\n"}{end}')
inflight= owner= victim= victim_pod=
for _ in $(seq 1 120); do
  for id in "${jobs[@]}"; do
    read -r st _ owner <<<"$(job_state "$id")" || true
    if [ "$st" = RUNNING ] && [ -n "$owner" ]; then
      while read -r pod node; do
        if [[ "$owner" == *"$pod"* ]]; then inflight=$id; victim=$node; victim_pod=$pod; break; fi
      done <<<"$podnode"
    fi
    [ -n "$inflight" ] && break
  done
  [ -n "$inflight" ] && break
  sleep 0.5
done
[ -n "$inflight" ] || fail "no ingest job was seen running on a known pod"
[ "$(kubectl get node "$victim" -o jsonpath='{.metadata.labels.stateforensics\.io/pool}')" = core ] || fail "in-flight job runs on $victim, not a core node"
echo "job $inflight runs on $victim_pod (node $victim); killing the node"
kubectl -n "$ns" exec probe -c probe -- sh -c "i=0; while [ \$i -lt 150 ]; do i=\$((i+1)); if wget -q -T 2 -O /dev/null http://$svc:8080/readyz; then echo ok; else echo fail; fi; sleep 1; done" >"$tmp/avail.log" 2>&1 &
avail_pid=$!
killed_at=$(date +%s)
docker kill "$victim" >/dev/null
for _ in $(seq 1 120); do
  [ "$(kubectl get node "$victim" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" != True ] && break
  sleep 1
done
notready_s=$(( $(date +%s) - killed_at ))
ok "node $victim NotReady after ${notready_s}s"
wait_jobs 300 "${jobs[@]}" || fail "jobs did not finish within 300 s of the node loss (SF-NFR-17 target)"
recovered_s=$(( $(date +%s) - killed_at ))
info=$(api GET "/v1/jobs/$inflight")
echo "$info" | jq -c '{state, attempts, events: [.events[] | {type, message}]}'
[ "$(jq -r .attempts <<<"$info")" -ge 2 ] || fail "in-flight job $inflight finished before the node was lost (attempts 1); raise SF_MN_ROWS"
jq -e '[.events[] | select(.type == "reaper")] | length > 0' <<<"$info" >/dev/null || fail "in-flight job has no reaper event"
ok "in-flight job re-queued by the reaper after its lease expired and succeeded on a surviving node; all $sources jobs succeeded ${recovered_s}s after the node loss"
after=$(api POST "/v1/projects/$prj/sources/${src_ids[0]}/snapshot" '' '' "after-$(date +%s)" | jq -r .id)
wait_jobs 300 "$after" || fail "a job submitted after the node loss did not finish"
ok "a job submitted after the node loss succeeded"
wait "$avail_pid" 2>/dev/null || true
total=$(grep -cE '^(ok|fail)$' "$tmp/avail.log" || true)
okc=$(grep -c '^ok$' "$tmp/avail.log" || true)
streak=$(awk '$1 == "fail" { c++; if (c > m) m = c; next } { c = 0 } END { print m + 0 }' "$tmp/avail.log")
tail_ok=$(tail -n 30 "$tmp/avail.log" | grep -c '^ok$' || true)
echo "API /readyz through the Service during the node loss: $okc/$total ok, longest failure streak ${streak} probes"
[ "$tail_ok" = 30 ] || fail "API not answering every probe after the node loss ($tail_ok/30 ok in the last 30 s)"
[ "$streak" -le 30 ] || fail "API unavailable for $streak consecutive probes"
ok "API Service kept answering (longest run of failed probes: $streak, then every probe ok)"

if [ -n "${SF_MN_REPORT:-}" ]; then
  mkdir -p "$(dirname "$SF_MN_REPORT")"
  probe_json=$(jq -Rn '[inputs | select(length > 0) | split("|") | {from: .[0], to: .[1], result: .[2]}]' <<<"$probe_log")
  jq -n --argjson probe_results "$probe_json" --argjson placement "$placement" --arg calico "$calico_version" --arg node_image "$node_image" \
    --argjson probes "$probes" --argjson rows "$rows" --argjson sources "$sources" --argjson base_s "$base_s" \
    --argjson notready_s "$notready_s" --argjson recovered_s "$recovered_s" --argjson ok "$okc" --argjson total "$total" \
    --argjson streak "$streak" --argjson attempts "$(jq .attempts <<<"$info")" \
    '{kind: "helm-multinode", measured: true, time: (now | todate), cluster: {nodes: "1 control plane + 3 workers (2 core, 1 lab)", cni: ("calico " + $calico), node_image: $node_image},
      placement: $placement, network_probes_passed: $probes, network_probes: $probe_results,
      secret_scope: {lab_worker_env_canary: "absent", lab_worker_file_canary: "absent", lab_worker_imports: "absent", connector_env_canary: "present"},
      node_loss: {rows_per_job: $rows, jobs: $sources, baseline_job_seconds: $base_s, node_notready_seconds: $notready_s,
        all_jobs_succeeded_seconds_after_kill: $recovered_s, in_flight_job_attempts: $attempts, target_seconds: 300,
        api_readyz_ok: $ok, api_readyz_probes: $total, api_longest_failure_streak_probes: $streak}}' >"$SF_MN_REPORT"
  echo "report: $SF_MN_REPORT"
fi

echo
echo "helm-multinode OK"
