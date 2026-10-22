# ADR-0001: Pinned toolchains and containerised build environment

- Status: accepted (D1, reversible)
- Date: 2026-12-20

## Context
§6 prescribes Go (control plane), Rust edition 2024 (deterministic engine), Python ≥3.12
(AI), Next.js/TypeScript (UI). Stage 0 must pin versions. The build must give the same
result on Linux, macOS and Windows hosts without host-installed compilers, and must work on
hosts whose application-control policy forbids running freshly built native binaries,
without weakening that control.

## Decision
- Go **1.27** (`golang:1.27` image), Rust **1.100** stable, edition 2024 (`rust:1.100`),
  Python **3.12** baseline, Node **22 LTS** for the web build.
- All Go and Rust compilation and tests run in Docker containers with named cache volumes;
  `just` recipes wrap them so the commands are identical on Linux/macOS/Windows hosts.
- Release binaries are produced by multi-stage Dockerfiles (`deploy/docker/`), and the
  local reference install is Docker Compose, which §13 already defines as the local profile.
- The Rust engine is a separate process (`sf-engine`) speaking JSON over stdin/stdout
  (the "Arrow/JSONL process boundary" of §6). Go never links Rust code.

## Consequences
- Native Windows execution of the CLI is not verified; the CLI is cross-compiled
  (`GOOS=windows`) but marked *unverified* in the compatibility matrix.
- `sqlc` code generation is replaced by hand-written pgx queries in `internal/storage/pg`
  (small query surface); revisit if the query count grows (see ADR-0003).
