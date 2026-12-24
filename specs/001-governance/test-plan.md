# Test plan — Governance and spec-driven delivery

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Status | Tests and evidence |
|---|---|---|
| SF-NFR-21 | implemented: SBOM (just sbom) and licence policy (just license-check) run in the CI job supply-chain next to cargo audit, govulncheck and npm audit. Three licence exceptions need owner confirmation: segmentio/asm (MIT-0), @img/sharp (LGPL-3.0, build-time only) and caniuse-lite (CC-BY-4.0). | `scripts/license/test_check.py`<br>evidence: `schemas/`<br>evidence: `api/openapi.yaml`<br>evidence: `scripts/dev/sbom.sh`<br>evidence: `scripts/license/check.py`<br>evidence: `scripts/license/allowlist.toml` |
| SD-01 | verified | evidence: `specs/revision-manifest.json` (revision record and SHA-256 of the master specification and constitution, which are kept in the internal specification) |
| SD-02 | verified | `scripts/spec/check.py`<br>`scripts/spec/test_spec_modes.py` |
| SD-03 | implemented: Every feature has a feature folder, but readiness before coding was not gated. | `scripts/spec/test_readiness.py`<br>`scripts/spec/check.py`<br>evidence: `specs/` |
| SD-04 | verified | `scripts/spec/contracts.py`<br>`internal/api/routes_test.go` |
| SD-05 | implemented: Regression tests precede the fixes found by the benchmark; not enforced by tooling. | `scripts/spec/test_test_first.py`<br>`crates/diff/tests/reconcile.rs`<br>evidence: `.github/workflows/sdd.yml` |
| SD-06 | implemented: The PR template asks for IDs, tests, security impact and evidence; branch protection on main is a hosting setting and is not configured (checked 2026-12-22). | evidence: `.github/pull_request_template.md` |
| SD-07 | verified | `scripts/spec/check.py`<br>`scripts/spec/test_spec_modes.py`<br>evidence: `.github/workflows/ci.yml` |
| SD-08 | planned: Independent acceptance and review have not happened. |  |
| SD-09 | planned: Release gate fails until every mandatory ID is accepted. | `scripts/spec/release_check.py` |
| SD-10 | implemented: Fixes are traced to requirement IDs through the requirement registry and ADR-0003, and the PR template asks for the IDs; no RFC process has been needed yet. | evidence: `docs/adr/0003-cutoffs-retention-and-secret-scoping.md`<br>evidence: `.github/pull_request_template.md` |
| SD-11 | verified | evidence: `CONTRIBUTING.md` (the rules for AI agents are kept with the internal specification) |
| SD-12 | implemented: Pinned toolchains; CI runs on GitHub-hosted runners for every pull request. Approvals are not enforced by branch protection (SD-06). | evidence: `.github/workflows/ci.yml`<br>evidence: `docs/adr/0001-toolchain-and-build-environment.md` |
