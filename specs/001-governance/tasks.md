# Tasks — Governance and spec-driven delivery

Checked = implemented and verified by the tests listed in the test plan.

- [ ] SF-NFR-21 — implemented (SBOM (just sbom) and licence policy (just license-check) run in the CI job supply-chain next to cargo audit, govulncheck and npm audit. Three licence exceptions need owner confirmation: segmentio/asm (MIT-0), @img/sharp (LGPL-3.0, build-time only) and caniuse-lite (CC-BY-4.0).)
- [x] SD-01 — verified
- [x] SD-02 — verified
- [ ] SD-03 — implemented (Every feature has a feature folder, but readiness before coding was not gated.)
- [x] SD-04 — verified
- [ ] SD-05 — implemented (Regression tests precede the fixes found by the benchmark; not enforced by tooling.)
- [ ] SD-06 — implemented (The PR template asks for IDs, tests, security impact and evidence; branch protection on main is a hosting setting and is not configured (checked 2026-12-22).)
- [x] SD-07 — verified
- [ ] SD-08 — planned (Independent acceptance and review have not happened.)
- [ ] SD-09 — planned (Release gate fails until every mandatory ID is accepted.)
- [ ] SD-10 — implemented (Fixes are traced to requirement IDs through traceability.yaml and ADR-0003, and the PR template asks for the IDs; no RFC process has been needed yet.)
- [x] SD-11 — verified (AGENTS.md limits AI agents to the permitted scope; they send no secrets and create no remote PRs, pushes or releases without explicit authority.)
- [ ] SD-12 — implemented (Pinned toolchains; CI runs on GitHub-hosted runners for every pull request. Approvals are not enforced by branch protection (SD-06).)
