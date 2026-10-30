# 009 Case bundles and offline replay

Status: see `docs/specifications/traceability.yaml`.

## Scope

Signed Ed25519 bundles with sanitized evidence, tamper detection, offline replay without AI or connectors.

## Requirements

- **SF-FR-31** — Evidence and bundles  
  Acceptance: immutable case/plan linked raw restricted and sanitized artifacts, replay by refs/digest
- **SF-NFR-11** — Case evidence digest and replay outcome same for immutable inputs; ≥95% fresh replay certified cases, 100% demos
- **SF-NFR-12** — Local offline replay on pinned datasets/rules without LLM or live connectors
- **SF-T-29** — signed sanitized bundle replay offline no AI; tampering/secret export denied (FR31/36)

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (constitution).
