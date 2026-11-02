#!/usr/bin/env sh
# Run a shell command inside the pinned Go toolchain container (ADR-0001), with the engine
# binary from the shared target volume available as $SF_ENGINE_BIN.
# SF_TARGET_VOL selects another target volume, so parallel worktrees do not share binaries.
set -e
export MSYS_NO_PATHCONV=1
ROOT=$(cd "$(dirname "$0")/../.." && (pwd -W 2>/dev/null || pwd))
exec docker run --rm -v "$ROOT:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v "${SF_TARGET_VOL:-sf-target}:/target" \
  -e SF_ENGINE_BIN=/target/release/sf-engine -e GOFLAGS=-buildvcs=false -w /src golang:1.27 sh -c "$*"
