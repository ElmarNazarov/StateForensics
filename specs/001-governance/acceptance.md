# Acceptance — Governance and spec-driven delivery

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Open gaps

- SF-NFR-21: **implemented** — SBOM and licence policy run on every change (CI `supply-chain`); exceptions in `scripts/license/allowlist.toml` need owner confirmation.
- SD-03: **implemented** — Every feature has a feature folder, but readiness before coding was not gated.
- SD-05: **implemented** — Regression tests precede the fixes found by the benchmark; not enforced by tooling.
- SD-06: **implemented** — Branch protection is a hosting setting and is not configured from this repository.
- SD-08: **planned** — Independent acceptance and review have not happened.
- SD-09: **planned** — Release gate fails until every mandatory ID is accepted.
- SD-10: **implemented** — Fixes are traced to requirement IDs through traceability.yaml and ADR-0003, and the PR template asks for the IDs; no RFC process has been needed yet.
- SD-12: **implemented** — Pinned toolchains; CI not yet run on a hosted runner.
