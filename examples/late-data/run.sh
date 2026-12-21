#!/usr/bin/env sh
# Late data: at 10:01 the warehouse has not yet applied order 30002 (inside the 120 s lag),
# so the finding is PENDING_WINDOW (exit 4), never a confirmed mismatch. The late event then
# arrives; re-reconciling at 10:10 revises the finding and everything matches (exit 0).
# The 10:01 report is immutable: it still lists the PENDING_WINDOW finding afterwards, and
# the finding history keeps that revision next to the MATCHED revision superseding it.
set -u
SF=${SF:-stateforensics}
here=$(cd "$(dirname "$0")" && pwd)
export SF_DATA_DIR=${SF_DATA_DIR:-$(mktemp -d)}
work=$SF_DATA_DIR/work; mkdir -p "$work"; cp "$here"/*.jsonl "$here"/*.yaml "$here"/rules.json "$work"/
export SF_IMPORT_ROOT=$work
cd "$work"
fail() { echo "FAIL: $*"; exit 1; }
expect() { want=$1; shift; "$@"; got=$?; [ "$got" = "$want" ] || fail "'$*' exited $got, want $want"; }
expect 0 $SF init --name late-data >/dev/null
for s in erp warehouse; do expect 0 $SF source validate --spec $s.source.yaml >/dev/null; expect 0 $SF source approve $s >/dev/null; expect 0 $SF snapshot pull --source $s >/dev/null; done
echo "== cutoff 10:01 (late event not yet arrived)"
first=$($SF -o id reconcile run --spec rules.json --cutoff 2026-12-19T10:01:00Z); got=$?
[ "$got" = 4 ] || fail "reconcile at 10:01 exited $got, want 4"
echo "reconciliation $first"
$SF -o json findings "$first" > before.json || fail "findings $first"
grep -Eq '"category": *"PENDING_WINDOW"' before.json || fail "10:01 report has no PENDING_WINDOW finding"
echo "== late warehouse event arrives"
cat wms-late.jsonl >> wms.jsonl
expect 0 $SF snapshot pull --source warehouse
echo "== cutoff 10:10"
expect 0 $SF reconcile run --spec rules.json --cutoff 2026-12-19T10:10:00Z
echo "== the 10:01 report is unchanged; the chain head is the MATCHED revision 2"
$SF -o json findings "$first" > after.json || fail "findings $first"
grep -Eq '"category": *"PENDING_WINDOW"' after.json || fail "10:01 report lost its PENDING_WINDOW finding"
grep -Eq '"reconciliation_id": *"'"$first"'"' after.json || fail "10:01 report rows do not belong to $first"
$SF -o json findings > heads.json || fail "findings"
grep -Eq '"category": *"MATCHED"' heads.json || fail "no MATCHED revision superseding the PENDING_WINDOW finding"
grep -Eq '"revision": *2' heads.json || fail "the MATCHED finding is not revision 2"
echo; echo "late-data OK"
