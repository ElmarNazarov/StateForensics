#!/usr/bin/env sh
# Late data: at 10:01 the warehouse has not yet applied order 30002 (inside the 120 s lag),
# so the finding is PENDING_WINDOW (exit 4), never a confirmed mismatch. The late event then
# arrives; re-reconciling at 10:10 revises the finding and everything matches (exit 0).
set -u
SF=${SF:-stateforensics}
here=$(cd "$(dirname "$0")" && pwd)
export SF_DATA_DIR=${SF_DATA_DIR:-$(mktemp -d)}
work=$SF_DATA_DIR/work; mkdir -p "$work"; cp "$here"/*.jsonl "$here"/*.yaml "$here"/rules.json "$work"/
export SF_IMPORT_ROOT=$work
cd "$work"
expect() { want=$1; shift; "$@"; got=$?; [ "$got" = "$want" ] || { echo "FAIL: '$*' exited $got, want $want"; exit 1; }; }
expect 0 $SF init --name late-data >/dev/null
for s in erp warehouse; do expect 0 $SF source validate --spec $s.source.yaml >/dev/null; expect 0 $SF source approve $s >/dev/null; expect 0 $SF snapshot pull --source $s >/dev/null; done
echo "== cutoff 10:01 (late event not yet arrived)"
expect 4 $SF reconcile run --spec rules.json --cutoff 2026-12-19T10:01:00Z
echo "== late warehouse event arrives"
cat wms-late.jsonl >> wms.jsonl
expect 0 $SF snapshot pull --source warehouse
echo "== cutoff 10:10"
expect 0 $SF reconcile run --spec rules.json --cutoff 2026-12-19T10:10:00Z
echo; echo "late-data OK"
