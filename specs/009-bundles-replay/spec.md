---
status: verified
---
# 009 Case bundles and offline replay

Status: see `specs/revision-manifest.json`.

## Scope

Signed Ed25519 bundles with sanitized evidence, tamper detection, offline replay without AI
or connectors (spec §8.6). Bundles carry:

- sanitized evidence with restricted (`pii`/`secret`) fields tokenized one-way and
  identifiers (logical ids, entity-key and `id` field values, event ids, envelope
  references) tokenized with a project-keyed, deterministic, reversible token
  (`idt_…`), reversible only with the project key (§8.1 "IDs synthetic/tokenized in
  artifacts");
- the finding, graph, timeline, hypotheses and impact re-derived from that tokenized
  evidence;
- Parquet copies of the evidence tables (`events.parquet`, `views.parquet`) that replay
  reads back with byte-identical rows.

Export is available for every finding category that describes a case (all but `MATCHED`
and `INFRA_ERROR`), on a finding-scoped export approval or an export approval on one of the
finding's recovery plans.

## Requirements

- **SF-FR-31** — Evidence and bundles  
  Acceptance: immutable case/plan linked raw restricted and sanitized artifacts, replay by refs/digest
- **SF-NFR-11** — Case evidence digest and replay outcome same for immutable inputs; ≥95% fresh replay certified cases, 100% demos
- **SF-NFR-12** — Local offline replay on pinned datasets/rules without LLM or live connectors
- **SF-T-29** — signed sanitized bundle replay offline no AI; tampering/secret export denied (FR31/36)

## Behaviour

- `signer_matches_supplied_key` (API replay) is true only when the signer is not the
  deployment key and equals a key supplied with the request.
- A finding export approval (`POST /v1/projects/{p}/findings/{f}/approvals`, scope
  `export`) is bound to the finding's id, revision, signature and category, expires, and
  does not let its reviewer export alone (unless self-approval mode); a matching rejection
  blocks.
- Fail closed (`POLICY_DENIED`): a restricted field that is also an identifier; a finding
  whose category changes when identifiers are tokenized; a clear identifier (four or more
  characters) or restricted value left in any file or the manifest.
- `POST /v1/projects/{p}/bundles/detokenize` reverses identifier tokens of the project
  (`bundle.export`, audited); tokens of other projects stay unresolved.
- Replay reads events and views from the Parquet tables when present and reports
  `tables_read` and `table_digest_match`.

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (CONTRIBUTING.md hard rules).
- Differential privacy: tokens reveal equality of identifiers; counts and timing stay visible.

## Readiness

Feature readiness before coding (SD-03); `just spec-check` verifies every ticked item.

- [x] Specify — this file lists the requirement IDs, scope and non-goals
- [x] Clarify — blocking questions are resolved in `decisions.md` (or none were raised)
- [x] Plan — `plan.md`
- [x] Checklist — review checklist (`checklists.md` where present, otherwise this list)
- [x] Tasks — `tasks.md`
- [x] Test plan — `test-plan.md` names the acceptance tests
- [x] Acceptance — `acceptance.md`
- [x] Analyze — `just spec-check` passes (no orphan IDs, references resolve)
