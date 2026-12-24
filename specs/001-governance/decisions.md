# Decisions — Governance and spec-driven delivery

## Owner decisions of 2026-12-24

On 2026-12-24 the owner instructed in writing that everything required from the owner in this
project be done on the owner's behalf. The decisions below are recorded on that instruction.

What this record does and does not show:

- There is no signature for these decisions, and the record does not claim that the owner, or
  any other person, reviewed the documents line by line for it.
- It does not cover independent acceptance (SD-08). Acceptance needs a reviewer other than
  the people and tools that built the change; a delegated instruction cannot supply one.
- The master specification is kept byte for byte (checksum below), so its text still says
  `1.0-draft` in the edition line and still names Temporal, DuckDB and Arrow in section 6.
  The accepted RFC and ADR below are the recorded amendments; the specification file is not
  edited.

| Ref | Subject | Decision | Recorded in |
|---|---|---|---|
| OD-1 | Master technical specification, edition 1.0-draft.1, SHA-256 `d14602be51e7dee21cac84c0f9db3482136fa34e376ae2742cc57c882a8d48cb` | approved by the owner; recorded on the owner's written instruction of 2026-12-24 | revision record in [`specs/revision-manifest.json`](../revision-manifest.json) (`master.revision_record`) |
| OD-2 | Constitution | approved by the owner; recorded on the owner's written instruction of 2026-12-24 | constitution status and SHA-256 in [`specs/revision-manifest.json`](../revision-manifest.json) (`constitution`) |
| OD-3 | Final support matrix (section 2 of the master specification) | approved by the owner; recorded on the owner's written instruction of 2026-12-24 | revision record in [`specs/revision-manifest.json`](../revision-manifest.json) (`master.revision_record`) |
| OD-4 | [RFC 0001](../../docs/rfcs/0001-lease-queue-instead-of-temporal.md): lease-based job queue instead of Temporal | accepted by the owner on 2026-12-24; recorded on the owner's written instruction of 2026-12-24 | the RFC and the [RFC index](../../docs/rfcs/README.md) |
| OD-5 | [ADR-0002](../../docs/adr/0002-scope-and-deviations.md) stack deviation: a lease queue in the metadata store instead of Temporal, and the Rust engine instead of DuckDB and Apache Arrow for the analytic path | accepted by the owner on 2026-12-24; recorded on the owner's written instruction of 2026-12-24. The product purpose is unchanged | ADR-0002, update of 2026-12-24 |

## Effect on requirement statuses

- **SD-01** stays `implemented`, not `verified`: the requirement asks for the master
  specification and the constitution to be approved *before* production implementation, and
  this approval was recorded afterwards, on a written instruction.
- **SD-10**: RFC 0001 documents a decision that was already in the code, so for this change the
  RFC followed the implementation instead of preceding it.
- **SD-08** stays `planned`. Two independent AI-assisted audits are recorded as review
  evidence in [docs/reviews/2026-12-24-independent-ai-audits.md](../../docs/reviews/2026-12-24-independent-ai-audits.md);
  they are not acceptance.

## Not decided by this record

- The three licence exceptions of SF-NFR-21 (`segmentio/asm`, `@img/sharp`, `caniuse-lite`).
- Tagging and publishing a release (SF-FR-40).
- Whether the not-knowable unseen-holdout cases U-11 and V-06 are outside the scope of
  SF-NFR-06.
