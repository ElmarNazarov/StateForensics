#!/usr/bin/env sh
# 1C OData (mock) vs warehouse: ЗК-000103 is posted in 1C with 8 units, the warehouse holds 6
# → one CONFIRMED_MISMATCH (exit 3). ЗК-000104 is not posted, so 1C is not authoritative for it.
# Egress is restricted to the mock's loopback address. The connector authenticates with a
# project-scoped secretRef env://SF_SECRET_<PROJECT>__ONEC_TOKEN (a synthetic token the mock
# also expects); an unscoped form such as env://ONEC_TOKEN is refused with an error naming this
# project's variable, env://SF_SECRET_<PROJECT>__ONEC_TOKEN.
set -u
SF=${SF:-stateforensics}
GO=${GO:-go}
cd "$(dirname "$0")"
export SF_DATA_DIR=${SF_DATA_DIR:-$(mktemp -d)} SF_IMPORT_ROOT=. SF_ALLOW_HOSTS=127.0.0.1:8098
export MOCK_TOKEN=synthetic-onec-demo-token
expect() { want=$1; shift; "$@"; got=$?; [ "$got" = "$want" ] || { echo "FAIL: '$*' exited $got, want $want"; exit 1; }; }
$GO build -o "$SF_DATA_DIR/onec-mock" ./mock || exit 5
"$SF_DATA_DIR/onec-mock" & MOCK=$!
trap 'kill $MOCK 2>/dev/null' EXIT
i=0; until curl -s -o /dev/null http://127.0.0.1:8098/; do i=$((i+1)); [ $i -lt 60 ] || { echo "mock did not start"; exit 5; }; sleep 1; done
PROJECT=$($SF init --name onec | awk '$1 == "project" {print $2}')
[ -n "$PROJECT" ] || { echo "FAIL: init printed no project id"; exit 1; }
# Env secrets are scoped per project: SF_SECRET_<PROJECT>__<NAME>, project id upper-cased,
# other characters mapped to '_'.
VAR="SF_SECRET_$(printf %s "$PROJECT" | tr 'a-z' 'A-Z' | sed 's/[^A-Z0-9]/_/g')__ONEC_TOKEN"
export "$VAR=$MOCK_TOKEN"
sed "s#env://SF_SECRET_PROJECT__ONEC_TOKEN#env://$VAR#" onec.source.yaml >"$SF_DATA_DIR/onec.source.yaml"
sed -e 's/^sourceId: onec$/sourceId: onec-legacy/' -e 's#env://SF_SECRET_PROJECT__ONEC_TOKEN#env://ONEC_TOKEN#' onec.source.yaml >"$SF_DATA_DIR/legacy.source.yaml"
$SF source validate --spec "$SF_DATA_DIR/legacy.source.yaml" >/dev/null 2>"$SF_DATA_DIR/legacy.err"; got=$?
[ "$got" = 2 ] && grep -qF "env://$VAR" "$SF_DATA_DIR/legacy.err" || { echo "FAIL: legacy secretRef must be refused naming env://$VAR (exit $got)"; cat "$SF_DATA_DIR/legacy.err"; exit 1; }
expect 0 $SF source validate --spec "$SF_DATA_DIR/onec.source.yaml"
expect 0 $SF source validate --spec warehouse.source.yaml
for s in onec warehouse; do expect 0 $SF source approve $s >/dev/null; expect 0 $SF snapshot pull --source $s; done
expect 3 $SF reconcile run --spec rules.json --cutoff 2026-12-19T12:00:00Z
$SF findings --status confirmed
echo; echo "1c-odata-mock OK"
