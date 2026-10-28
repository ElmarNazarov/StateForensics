#!/usr/bin/env sh
# Event-driven mismatch with explicit causation: ERP order 40002 is approved with qty 9
# (Debezium update, tx 905); the warehouse handler consumed that change (causation_id
# chg-102) but FAILED, leaving 2 reserved. Expected: one CONFIRMED_MISMATCH whose top
# hypothesis is downstream_processing_failure, MECHANISM_SUPPORTED; then a lab-verified plan.
set -u
SF=${SF:-stateforensics}
cd "$(dirname "$0")"
export SF_DATA_DIR=${SF_DATA_DIR:-$(mktemp -d)} SF_IMPORT_ROOT=.
expect() { want=$1; shift; "$@"; got=$?; [ "$got" = "$want" ] || { echo "FAIL: '$*' exited $got, want $want"; exit 1; }; }
expect 0 $SF init --name events-demo >/dev/null
for s in erp warehouse; do expect 0 $SF source validate --spec $s.source.yaml >/dev/null; expect 0 $SF source approve $s >/dev/null; expect 0 $SF snapshot pull --source $s; done
expect 3 $SF reconcile run --spec rules.json --cutoff 2026-12-19T12:00:00Z
F=$($SF findings --status confirmed -o id | head -1)
$SF explain "$F" | tee "$SF_DATA_DIR/explain.txt"
grep -q "MECHANISM_SUPPORTED.*downstream_processing_failure" "$SF_DATA_DIR/explain.txt" || { echo "FAIL: expected mechanism-supported processing failure"; exit 1; }
P=$($SF -o id plan "$F")
expect 0 $SF approve "$P" >/dev/null
expect 0 $SF rehearse "$P"
echo; echo "events-demo OK"
