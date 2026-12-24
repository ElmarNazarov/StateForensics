# Acceptance — Governance and spec-driven delivery

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Open gaps

- SF-NFR-21: **implemented** — SBOM (just sbom) and licence policy (just license-check) run in the CI job supply-chain next to cargo audit, govulncheck and npm audit; a full-history secret scan runs in the CI job secret-scan; code of conduct, changelog and issue templates are in place. Three licence exceptions need owner confirmation: segmentio/asm (MIT-0), @img/sharp (LGPL-3.0, build-time only) and caniuse-lite (CC-BY-4.0).
- SD-08: **planned** — Independent acceptance and review have not happened.
- SD-09: **planned** — Release gate fails until every mandatory ID is accepted.
- SD-10: **implemented** — Fixes are traced to requirement IDs (the requirement registry, ADR-0003, the PR template and the requirement-ID rule of the sdd workflow). The RFC process is documented in docs/rfcs (when an RFC is needed, lifecycle, numbering, requirement links) and the PR template asks for the RFC link. RFC 0001 is proposed and awaits the owner's decision; no RFC has been accepted yet.
