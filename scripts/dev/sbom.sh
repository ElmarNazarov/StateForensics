#!/bin/sh
# CycloneDX and SPDX SBOMs of the source tree (Rust, Go, npm and Python lockfiles/manifests)
# with syft in a pinned image. Output: build/sbom/. Used by `just sbom` and CI (SF-NFR-21).
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
case "$(uname -s)" in MINGW*|MSYS*|CYGWIN*) root=$(cd "$root" && pwd -W) ;; esac
export MSYS_NO_PATHCONV=1
version=${SF_SBOM_VERSION:-$(git -C "$root" describe --tags --always 2>/dev/null || echo dev)}
mkdir -p "$root/build/sbom"
docker run --rm -v "$root:/src" -w /src anchore/syft:v1.58.0 scan dir:/src \
  --exclude ./.git --exclude ./build --exclude ./bin --exclude './**/node_modules' --exclude './**/target' --exclude './**/.next' \
  --source-name stateforensics --source-version "$version" \
  -o cyclonedx-json=/src/build/sbom/stateforensics-source.cdx.json \
  -o spdx-json=/src/build/sbom/stateforensics-source.spdx.json
# Fail if the SBOM misses an ecosystem we ship.
docker run --rm -i -v "$root:/src" -w /src python:3.12-slim python - <<'EOF'
import json, sys
c = json.load(open("build/sbom/stateforensics-source.cdx.json"))
types = {}
for comp in c.get("components", []):
    purl = comp.get("purl", "")
    if purl.startswith("pkg:"):
        t = purl[4:].split("/", 1)[0]
        types[t] = types.get(t, 0) + 1
print("SBOM components by type:", json.dumps(types, sort_keys=True))
missing = [t for t in ("cargo", "golang", "npm") if not types.get(t)]
if missing:
    sys.exit(f"SBOM has no components of type {missing}")
EOF
