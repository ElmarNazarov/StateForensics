# Test plan — Governance and spec-driven delivery

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Status | Tests and evidence |
|---|---|---|
| SF-NFR-21 | implemented: SBOM (`scripts/dev/sbom.sh`) and licence policy (`scripts/license/check.py`, unit tests `scripts/license/test_check.py`) run in CI job `supply-chain`. | evidence: `schemas/`<br>evidence: `api/openapi.yaml`<br>evidence: `scripts/license/allowlist.toml`<br>test: `scripts/license/test_check.py` |
| SD-01 | verified | evidence: `docs/specifications/MASTER_REVISION.md`<br>evidence: `.specify/memory/constitution.md` |
| SD-02 | verified | `scripts/spec/check.py` |
| SD-03 | implemented: Every feature has a feature folder, but readiness before coding was not gated. | evidence: `specs/` |
| SD-04 | verified | `scripts/spec/contracts.py`<br>`internal/api/routes_test.go` |
| SD-05 | implemented: Regression tests precede the fixes found by the benchmark; not enforced by tooling. | `crates/diff/tests/reconcile.rs` |
| SD-06 | implemented: Branch protection is a hosting setting and is not configured from this repository. | evidence: `.github/pull_request_template.md` |
| SD-07 | verified | `scripts/spec/check.py`<br>evidence: `.github/workflows/ci.yml` |
| SD-08 | planned: Independent acceptance and review have not happened. |  |
| SD-09 | planned: Release gate fails until every mandatory ID is accepted. | `scripts/spec/release_check.py` |
| SD-10 | implemented: Fixes are traced to requirement IDs through traceability.yaml and ADR-0003, and the PR template asks for the IDs; no RFC process has been needed yet. | evidence: `docs/adr/0003-cutoffs-retention-and-secret-scoping.md`<br>evidence: `.github/pull_request_template.md` |
| SD-11 | verified | evidence: `AGENTS.md` |
| SD-12 | implemented: Pinned toolchains; CI not yet run on a hosted runner. | evidence: `.github/workflows/ci.yml`<br>evidence: `docs/adr/0001-toolchain-and-build-environment.md` |
