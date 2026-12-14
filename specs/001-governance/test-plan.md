# Test plan — Governance and spec-driven delivery

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Status | Tests and evidence |
|---|---|---|
| SF-NFR-21 | implemented: SBOM and licence scan not produced yet. | evidence: `schemas/`<br>evidence: `api/openapi.yaml` |
| SD-01 | verified | evidence: `docs/specifications/MASTER_REVISION.md`<br>evidence: `.specify/memory/constitution.md` |
| SD-02 | verified | `scripts/spec/check.py` |
| SD-03 | implemented: Feature folders were written alongside implementation in one delivery, not gated before coding. | evidence: `specs/` |
| SD-04 | verified | `scripts/spec/contracts.py`<br>`internal/api/routes_test.go` |
| SD-05 | implemented: Regression tests precede the fixes found by the benchmark; not enforced by tooling. | `crates/diff/tests/reconcile.rs` |
| SD-06 | implemented: Branch protection is a hosting setting; repository is local only. | evidence: `.github/pull_request_template.md` |
| SD-07 | verified | `scripts/spec/check.py`<br>evidence: `.github/workflows/ci.yml` |
| SD-08 | planned: Independent acceptance and review have not happened. |  |
| SD-09 | planned: Release gate fails until every mandatory ID is accepted. | `scripts/spec/release_check.py` |
| SD-10 | implemented: Fixes are linked to requirement IDs in commits; no RFC process has been needed yet. | evidence: `docs/adr/0003-audit-driven-hardening.md` |
| SD-11 | verified | evidence: `AGENTS.md` |
| SD-12 | implemented: Pinned toolchains; CI not yet run on a hosted runner. | evidence: `.github/workflows/ci.yml`<br>evidence: `docs/adr/0001-toolchain-and-build-environment.md` |
