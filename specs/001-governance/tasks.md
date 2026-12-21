# Tasks — Governance and spec-driven delivery

Checked = implemented and verified by the tests listed in the test plan.

- [ ] SF-NFR-21 — implemented (CycloneDX/SPDX SBOM: `just sbom`; licence policy: `just license-check` with `scripts/license/allowlist.toml`, CI job `supply-chain`. Three reviewed exceptions await owner confirmation.)
- [x] SD-01 — verified
- [x] SD-02 — verified
- [ ] SD-03 — implemented (Every feature has a feature folder, but readiness before coding was not gated.)
- [x] SD-04 — verified
- [ ] SD-05 — implemented (Regression tests precede the fixes found by the benchmark; not enforced by tooling.)
- [ ] SD-06 — implemented (Branch protection is a hosting setting and is not configured from this repository.)
- [x] SD-07 — verified
- [ ] SD-08 — planned (Independent acceptance and review have not happened.)
- [ ] SD-09 — planned (Release gate fails until every mandatory ID is accepted.)
- [ ] SD-10 — implemented (Fixes are traced to requirement IDs through traceability.yaml and ADR-0003, and the PR template asks for the IDs; no RFC process has been needed yet.)
- [x] SD-11 — verified (AGENTS.md limits AI agents to the permitted scope; they send no secrets and create no remote PRs, pushes or releases without explicit authority.)
- [ ] SD-12 — implemented (Pinned toolchains; CI not yet run on a hosted runner.)
