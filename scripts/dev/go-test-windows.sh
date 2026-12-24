#!/usr/bin/env bash
# The Go test suite as Windows binaries under Wine, for contributors without Windows. CI runs
# the same packages natively in the job cli-windows; this is the local approximation.
#
#   SF_TARGET_VOL=sf-target bash scripts/dev/go-test-windows.sh [package pattern ...]
#
# Steps (all in Docker): the engine cross-built for x86_64-pc-windows-gnu, a Windows Go
# toolchain (the plugin and end-to-end tests call "go build"), "go test -c" with GOOS=windows
# for every package that has tests, then each binary run under Wine from its package
# directory. Tests that need live external services skip, as in CI. Wine cannot follow the
# symlinks it creates and has no "mklink /J", so the symlink and junction tests skip here.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
case "$root" in /[a-zA-Z]/*) root="${root:1:1}:${root:2}" ;; esac # Git Bash: /d/x -> d:/x
export MSYS_NO_PATHCONV=1
vol=${SF_TARGET_VOL:-sf-target}
go_image=${GO_IMAGE:-golang:1.27}
rust_image=${RUST_IMAGE:-rust:1.100-trixie}
wine_image=${WINE_IMAGE:-sf-wine:local}
pkgs=${*:-./cmd/... ./internal/... ./benchmarks/... ./examples/... ./tests/...}

docker build -q -t "$wine_image" "$root/scripts/dev/wine" >/dev/null

echo "== engine for Windows"
docker run --rm -v "$root:/src" -v sf-cargo:/usr/local/cargo/registry -v "$vol:/target" \
  -e CARGO_TARGET_DIR=/target -e CARGO_BUILD_JOBS -e CARGO_INCREMENTAL=0 -w /src "$rust_image" sh -c '
  apt-get update -qq >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends gcc-mingw-w64-x86-64 >/dev/null
  rustup target add x86_64-pc-windows-gnu >/dev/null 2>&1
  cargo build -q --release --locked -p sf-engine --target x86_64-pc-windows-gnu'

echo "== Windows Go toolchain and test binaries"
docker run --rm -v "$root:/src" -v sf-gomod:/go/pkg/mod -v sf-gocache:/root/.cache/go-build -v "$vol:/target" \
  -e GOFLAGS=-buildvcs=false -w /src "$go_image" sh -c '
  set -e
  want=$(go env GOVERSION)
  if [ "$(cat /target/wingo/VERSION.built 2>/dev/null)" != "$want" ]; then
    rm -rf /target/wingo && cp -a /usr/local/go /target/wingo
    (cd /target/wingo/src && GOROOT_BOOTSTRAP=/usr/local/go GOOS=windows GOARCH=amd64 ./make.bash --no-banner >/tmp/make.log 2>&1) || { tail -20 /tmp/make.log; exit 1; }
    echo "$want" > /target/wingo/VERSION.built
  fi
  rm -rf /target/wintest && mkdir -p /target/wintest
  go list -f "{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}} {{.Dir}}{{end}}" '"$pkgs"' > /target/wintest/packages
  while read -r imp dir; do
    n=$(echo "$imp" | tr / _)
    GOOS=windows CGO_ENABLED=0 go test -c -o "/target/wintest/$n.test.exe" "$imp"
  done < /target/wintest/packages'

echo "== run under Wine"
docker run --rm -v "$root:/src" -v "$vol:/target" -v sf-gomod:/gomod \
  -e 'WINEPATH=Z:\target\wingo\bin\windows_amd64' -e 'GOROOT=Z:\target\wingo' -e 'GOMODCACHE=Z:\gomod' \
  -e GOPROXY=off -e GOFLAGS=-buildvcs=false -e GOTOOLCHAIN=local \
  -e 'SF_ENGINE_BIN=Z:\target\x86_64-pc-windows-gnu\release\sf-engine.exe' \
  -e WINE_JOBS="${WINE_JOBS:-2}" "$wine_image" bash -c '
  run() {
    imp=$1; dir=$2; n=$(echo "$imp" | tr / _)
    if (cd "$dir" && timeout 1200 wine "/target/wintest/$n.test.exe" -test.count=1 -test.timeout=1100s >"/target/wintest/$n.log" 2>&1); then
      echo "ok   $imp"
    else
      echo "FAIL $imp"; grep -E "^(--- FAIL|panic|\s+\S+\.go:[0-9]+:)" "/target/wintest/$n.log" | head -20; return 1
    fi
  }
  export -f run
  xargs -P "$WINE_JOBS" -L1 bash -c "run \$0 \$1" < /target/wintest/packages'
