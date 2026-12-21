#!/bin/sh
# Collects dependency licence inventories inside the pinned toolchain images and applies the
# licence policy (scripts/license/allowlist.toml). Used by `just license-check` and CI.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
case "$(uname -s)" in MINGW*|MSYS*|CYGWIN*) root=$(cd "$root" && pwd -W) ;; esac
export MSYS_NO_PATHCONV=1
out="$root/build/licenses"
mkdir -p "$out"

docker run --rm -v "$root:/src" -v sf-cargo:/usr/local/cargo/registry -w /src rust:1.100-trixie \
  sh -c 'cargo metadata --format-version 1 --locked > build/licenses/rust-metadata.json'

docker run --rm -v "$root:/src" -v sf-gomod:/go/pkg/mod -v sf-gotools:/opt/go-tools -e GOBIN=/opt/go-tools \
  -e GOFLAGS=-buildvcs=false -w /src golang:1.27 sh -c '
    export PATH=/opt/go-tools:$PATH
    test -x /opt/go-tools/go-licenses || go install github.com/google/go-licenses/v2@v2.0.1
    go-licenses report ./cmd/... ./internal/... --ignore github.com/stateforensics/stateforensics \
      > build/licenses/go-licenses.csv 2> build/licenses/go-licenses.log'

docker run --rm -v "$root:/src" -v sf-pip:/root/.cache/pip -w /src python:3.12-slim sh -c '
  python -m venv /tmp/v && /tmp/v/bin/pip install -q "pydantic>=2.7,<3" &&
  /tmp/v/bin/python -c "
import json, importlib.metadata as m
rows = []
for d in m.distributions():
    n = d.metadata[\"Name\"]
    if n.lower() == \"pip\":
        continue
    lic = d.metadata.get(\"License-Expression\") or d.metadata.get(\"License\") or \"\"
    if not lic or len(lic) > 80:
        cls = [c.split(\" :: \")[-1] for c in d.metadata.get_all(\"Classifier\") or [] if c.startswith(\"License ::\")]
        lic = \" OR \".join(c.replace(\" License\", \"\") for c in cls)
    rows.append({\"name\": n, \"version\": d.version, \"license\": lic})
json.dump(sorted(rows, key=lambda r: r[\"name\"].lower()), open(\"build/licenses/python.json\", \"w\"), indent=2)
"'

docker run --rm -v "$root:/src" -w /src python:3.12-slim python scripts/license/check.py
