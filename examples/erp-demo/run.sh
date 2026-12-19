#!/usr/bin/env sh
# Reference scenario S1 through the CLI, local personal mode (no server, no network).
# Expected: one CONFIRMED_MISMATCH (order 10482 line 1: ERP 10, warehouse 8), a
# MODEL_ONLY plan, LAB_VERIFIED rehearsal, an UNKNOWN (reason STILL_MISMATCHED) live check and a replayable bundle.
set -u
SF=${SF:-stateforensics}
cd "$(dirname "$0")"
export SF_DATA_DIR=${SF_DATA_DIR:-$(mktemp -d)}
export SF_IMPORT_ROOT=.
step() { echo; echo "== $*"; }
expect() { want=$1; shift; "$@"; got=$?; if [ "$got" != "$want" ]; then echo "FAIL: '$*' exited $got, want $want"; exit 1; fi; }

step init;                expect 0 $SF init --name erp-demo
step "validate sources";  expect 0 $SF source validate --spec erp.source.yaml
                          expect 0 $SF source validate --spec warehouse.source.yaml
step "approve sources";   expect 0 $SF source approve erp; expect 0 $SF source approve warehouse
step snapshots;           expect 0 $SF snapshot pull --source erp; expect 0 $SF snapshot pull --source warehouse
step reconcile;           expect 3 $SF reconcile run --spec rules.json --cutoff 2026-12-19T12:00:00Z
FINDING=$($SF findings --status confirmed -o id | head -1)
echo "finding: $FINDING"
[ -n "$FINDING" ] || { echo "FAIL: no confirmed finding"; exit 1; }
step explain;             expect 0 $SF explain "$FINDING"
step plan
PLAN=$($SF -o id plan "$FINDING") || { echo "FAIL: plan"; exit 1; }
echo "plan: $PLAN"
step approve;             expect 0 $SF approve "$PLAN" --comment "lab only"
step rehearse;            expect 0 $SF rehearse "$PLAN"
step verify-current-state; expect 3 $SF verify-current-state "$PLAN"
step export;              expect 0 $SF approve "$PLAN" --scope export
                          expect 0 $SF export "$PLAN" --out "$SF_DATA_DIR/case.zip"
step replay;              expect 0 $SF replay "$SF_DATA_DIR/case.zip"
step audit;               $SF audit | tail -5
echo; echo "S1 OK"
