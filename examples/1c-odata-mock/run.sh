#!/usr/bin/env sh
# 1C OData (mock) vs warehouse: ЗК-000103 is posted in 1C with 8 units, the warehouse holds 6
# → one CONFIRMED_MISMATCH (exit 3). ЗК-000104 is not posted, so 1C is not authoritative for it.
# Egress is restricted to the mock's loopback address.
set -u
SF=${SF:-stateforensics}
GO=${GO:-go}
cd "$(dirname "$0")"
export SF_DATA_DIR=${SF_DATA_DIR:-$(mktemp -d)} SF_IMPORT_ROOT=. SF_ALLOW_HOSTS=127.0.0.1:8098
expect() { want=$1; shift; "$@"; got=$?; [ "$got" = "$want" ] || { echo "FAIL: '$*' exited $got, want $want"; exit 1; }; }
$GO build -o "$SF_DATA_DIR/onec-mock" ./mock || exit 5
"$SF_DATA_DIR/onec-mock" & MOCK=$!
trap 'kill $MOCK 2>/dev/null' EXIT
i=0; until curl -s -o /dev/null http://127.0.0.1:8098/; do i=$((i+1)); [ $i -lt 60 ] || { echo "mock did not start"; exit 5; }; sleep 1; done
expect 0 $SF init --name onec >/dev/null
for s in onec warehouse; do expect 0 $SF source validate --spec $s.source.yaml; expect 0 $SF source approve $s >/dev/null; expect 0 $SF snapshot pull --source $s; done
expect 3 $SF reconcile run --spec rules.json --cutoff 2026-12-19T12:00:00Z
$SF findings --status confirmed
echo; echo "1c-odata-mock OK"
