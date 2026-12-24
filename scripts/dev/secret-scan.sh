#!/usr/bin/env sh
# Secret scan of the whole git history (gitleaks, pinned image) with the default rules and the
# allowlist in .gitleaks.toml. Fails on any finding; findings are printed redacted.
# Needs Docker and a clone with full history (in CI: actions/checkout with fetch-depth 0).
# Only commits reachable from HEAD are scanned, so other branches fetched with the full history
# do not fail an unrelated pull request. Reviewed synthetic test values are listed by
# fingerprint in .gitleaksignore.
set -eu
export MSYS_NO_PATHCONV=1
ROOT=$(cd "$(dirname "$0")/../.." && (pwd -W 2>/dev/null || pwd))
GITLEAKS_IMAGE=${GITLEAKS_IMAGE:-zricethezav/gitleaks:v8.30.1@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f}
# A worktree's .git is a file pointing outside the mounted directory, so git in the
# container cannot read its history.
if [ -f "$ROOT/.git" ]; then
  echo "secret-scan: run this from a regular clone, not a git worktree" >&2
  exit 2
fi
docker run --rm -v "$ROOT:/repo" --entrypoint sh "$GITLEAKS_IMAGE" -c \
  'git config --global --add safe.directory /repo && gitleaks git /repo --config /repo/.gitleaks.toml --gitleaks-ignore-path /repo/.gitleaksignore --log-opts=HEAD --redact --no-banner --exit-code 1'
