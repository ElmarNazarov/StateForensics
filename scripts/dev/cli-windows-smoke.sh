#!/usr/bin/env bash
# Windows CLI smoke test (spec §10: local binary on Windows with the pinned Rust helper).
# Runs the native Windows CLI and engine through the reference scenario S1 (examples/erp-demo)
# in local personal mode: no server, no network. Every path handed to the CLI is a Windows
# path with backslashes and spaces, and the engine is found next to stateforensics.exe (no
# SF_ENGINE_BIN), as in an unpacked release archive.
#
#   scripts/dev/cli-windows-smoke.sh <dir with stateforensics.exe and sf-engine.exe>
#
# Needs bash with cygpath (Git Bash on Windows). CLI_SMOKE_RUNNER prefixes every CLI call
# (for example "wine" to try it on Linux; then a cygpath shim must map paths with winepath).
set -euo pipefail
bin_dir=${1:?usage: cli-windows-smoke.sh <bin dir>}
root=$(cd "$(dirname "$0")/../.." && pwd)
runner=${CLI_SMOKE_RUNNER:-}
winpath() { cygpath -w "$1"; }

base=$(mktemp -d)
trap 'rm -rf "$base"' EXIT
install_dir="$base/Program Files/State Forensics"
work="$base/My Cases/erp demo"
mkdir -p "$install_dir" "$work"
cp "$bin_dir/stateforensics.exe" "$bin_dir/sf-engine.exe" "$install_dir/"
cp "$root"/examples/erp-demo/*.yaml "$root"/examples/erp-demo/*.csv "$root"/examples/erp-demo/*.jsonl "$root"/examples/erp-demo/rules.json "$work/"

unset SF_ENGINE_BIN SF_SERVER SF_TOKEN SF_PROJECT
export SF_DATA_DIR SF_IMPORT_ROOT
SF_DATA_DIR=$(winpath "$base/My Cases/sf data")
SF_IMPORT_ROOT=$(winpath "$work")
exe=$(winpath "$install_dir/stateforensics.exe")
case_zip=$(winpath "$work/case bundle.zip")
w() { winpath "$work/$1"; }

fail() { echo "FAIL: $*" >&2; exit 1; }
sf() { $runner "$exe" "$@"; }
step() { echo; echo "== $*"; }
expect() {
  local want=$1 got=0
  shift
  sf "$@" || got=$?
  [ "$got" = "$want" ] || fail "stateforensics $* exited $got, want $want"
}

step version
out=$(sf --version) || fail "--version"
echo "$out"
case $out in *stateforensics*) ;; *) fail "--version printed no version: $out" ;; esac
step help
sf --help | grep -q "reconcile" || fail "--help does not list commands"

step "init (data dir with spaces: $SF_DATA_DIR)"
expect 0 init --name erp-demo
[ -d "$base/My Cases/sf data" ] || fail "data directory was not created at $SF_DATA_DIR"
step doctor
sf doctor | tee "$base/doctor.txt" || true
grep -qi "sf-engine" "$base/doctor.txt" || fail "doctor does not report the engine found next to the CLI"

step "validate and approve sources (backslash paths)"
expect 0 source validate --spec "$(w erp.source.yaml)"
expect 0 source validate --spec "$(w warehouse.source.yaml)"
expect 0 source approve erp
expect 0 source approve warehouse
step snapshots
expect 0 snapshot pull --source erp
expect 0 snapshot pull --source warehouse

step "reconcile (offline, local engine)"
expect 3 reconcile run --spec "$(w rules.json)" --cutoff 2026-12-19T12:00:00Z
finding=$(sf findings --status confirmed -o id | tr -d '\r' | head -1)
[ -n "$finding" ] || fail "no confirmed finding"
echo "finding: $finding"
sf finding "$finding" -o json | tr -d '\r' | grep -q '"CONFIRMED_MISMATCH"' || fail "finding is not CONFIRMED_MISMATCH"
expect 0 explain "$finding"

step "plan, approve, rehearse (in-process lab model)"
plan=$(sf -o id plan "$finding" | tr -d '\r') || fail "plan"
echo "plan: $plan"
expect 0 approve "$plan" --comment "lab only"
expect 0 rehearse "$plan"
expect 3 verify-current-state "$plan"

step "export and offline replay (bundle path with spaces)"
expect 0 approve "$plan" --scope export
expect 0 export "$plan" --out "$case_zip"
[ -s "$work/case bundle.zip" ] || fail "bundle not written to $case_zip"
expect 0 replay "$case_zip"

echo
echo "Windows CLI smoke OK"
