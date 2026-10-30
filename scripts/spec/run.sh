#!/usr/bin/env sh
# Runs a spec gate inside the pinned Python image: `sh scripts/spec/run.sh check.py`.
set -e
pip install -q pyyaml jsonschema >/dev/null 2>&1
exec python "scripts/spec/$1"
