# Tasks — Governance and spec-driven delivery

Checked = implemented and verified by the tests listed in the test plan.

- [ ] SF-NFR-21 — implemented (SBOM (just sbom) and licence policy (just license-check) run in the CI job supply-chain next to cargo audit, govulncheck and npm audit; a full-history secret scan runs in the CI job secret-scan; code of conduct, changelog and issue templates are in place. Three licence exceptions need owner confirmation: segmentio/asm (MIT-0), @img/sharp (LGPL-3.0, build-time only) and caniuse-lite (CC-BY-4.0).)
- [x] SD-01 — verified
- [x] SD-02 — verified
- [x] SD-03 — verified (Every specs/NNN-*/spec.md declares a folder status and a readiness checklist; just spec-check (CI job spec) fails when an implemented, verified or accepted requirement sits in a folder that is not ready, fails its checklist or is a spike.)
- [x] SD-04 — verified
- [x] SD-05 — verified (The sdd workflow runs on every pull request: a fix or feat change that touches source must add or change tests and name a requirement ID. For Go fixes the changed tests run on the base commit and must fail or not compile there; base-red is the gate's own evidence, and a head failure in that runner (no engine or services) is inconclusive, the CI jobs prove head green. Rust, Python and web fixes get the static rules only; the no-test-needed label waives the test rules, never the ID rule.)
- [x] SD-06 — verified (The PR template asks for IDs, tests, security impact and evidence. main is protected (checked via the GitHub API on 2026-12-22): required checks spec, rust, go, sql-live, postgres, python, web, web-e2e, parity, lint, supply-chain, coverage, audit, lab-isolation, team-profile and image; no force-push or deletion; conversation resolution required. No approving review is required while there is a single maintainer, and the rules are not enforced for administrators; independent review is SD-08.)
- [x] SD-07 — verified (spec-check runs in public mode against specs/revision-manifest.json and reports every check that needs the internal specification as SKIPPED; with SF_INTERNAL_DIR it runs those checks too and fails on manifest drift.)
- [ ] SD-08 — planned (Independent acceptance and review have not happened.)
- [ ] SD-09 — planned (Release gate fails until every mandatory ID is accepted.)
- [ ] SD-10 — implemented (Fixes are traced to requirement IDs (the requirement registry, ADR-0003, the PR template and the requirement-ID rule of the sdd workflow). The RFC process is documented in docs/rfcs (when an RFC is needed, lifecycle, numbering, requirement links) and the PR template asks for the RFC link. RFC 0001 is proposed and awaits the owner's decision; no RFC has been accepted yet.)
- [x] SD-11 — verified (The project rules for AI agents, kept with the internal specification, and CONTRIBUTING.md limit AI agents to the permitted scope; they send no secrets and create no remote PRs, pushes or releases without explicit authority.)
- [x] SD-12 — verified (Pinned toolchains (ADR-0001); CI runs on GitHub-hosted runners for every pull request (workflows ci and sdd), and branch protection on main requires the CI checks before a merge (SD-06). Approving reviews are not required while there is a single maintainer.)
