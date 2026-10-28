#!/usr/bin/env sh
# Ambiguous identity: after the approved upper-case normalisation two warehouse records
# ("SO-501" and "so-501") claim the same order line. StateForensics refuses to merge them
# and reports AMBIGUOUS_IDENTITY (exit 4) instead of a mismatch; SO-502 matches.
set -u
SF=${SF:-stateforensics}
cd "$(dirname "$0")"
export SF_DATA_DIR=${SF_DATA_DIR:-$(mktemp -d)} SF_IMPORT_ROOT=.
expect() { want=$1; shift; "$@"; got=$?; [ "$got" = "$want" ] || { echo "FAIL: '$*' exited $got, want $want"; exit 1; }; }
expect 0 $SF init --name ambiguous >/dev/null
for s in erp warehouse; do expect 0 $SF source validate --spec $s.source.yaml >/dev/null; expect 0 $SF source approve $s >/dev/null; expect 0 $SF snapshot pull --source $s >/dev/null; done
expect 4 $SF reconcile run --spec rules.json --cutoff 2026-12-19T12:00:00Z
expect 0 $SF findings --status ambiguous
n=$($SF findings --status confirmed -o id | wc -l)
[ "$n" -eq 0 ] || { echo "FAIL: ambiguity must not produce confirmed mismatches"; exit 1; }
echo; echo "ambiguous OK"
