---
status: verified
---
# 005 Identity and matching

Status: see `specs/revision-manifest.json`.

## Scope

Composite logical keys, versioned crosswalk, bounded fuzzy candidates that never merge silently.

## Requirements

- **SF-FR-11** — Identity model  
  Acceptance: stable logical entity type and composite key, source identity/crosswalk, approved mappings
- **SF-FR-12** — Match engine  
  Acceptance: deterministic exact first, candidate blocking/fuzzy scores, ambiguity queue, no unsafe merge
- **SF-NFR-02** — Bounded fuzzy candidates max 50 per record default, configurable cap, ambiguous/limit reported; no quadratic full cross join
- **SF-NFR-07** — Exact match ground-truth positive coverage ≥95% on declared deterministic keys; fuzzy precision target ≥95% on locked reviewed candidates, report uncertainty not full data
- **SF-T-11** — composite key identity and reviewed crosswalk multi-version (FR11)
- **SF-T-12** — fuzzy collision/duplicate and many-to-one ambiguity never silent merge (FR12)

## Semantics fixed by this feature

- **Crosswalk revisions (SF-FR-11).** A new entry's logical id is `<entityType>:<key>`. When
  the project has rule sets, the entity type must be declared by one of them and map the
  entry's source. Validity bounds parse and are in order. Approved entries must not overlap
  in validity when they map one `(source, namespace, externalId)` to two logical ids, or two
  external ids of one source and namespace to one logical id.
- **Bounded fuzzy candidates (SF-NFR-02).** Fuzzy matching requires blocking keys: there is no
  global block. Every target in a record's block is scored before the best `maxCandidates`
  are kept, so the cap never drops a better candidate. A block with more than
  `maxBlockSize` targets is not scored: the record stays unmatched with reason
  `fuzzy_block_over_limit`. Every cap, block limit and missing-blocking-key case is reported
  in `fuzzy_limits` (part of the match digest).

- **Legal form in names (SF-NFR-07, D-005-4).** The default `jaro_winkler` feature reads a
  trailing legal form as a separate canonical attribute: different legal forms are different
  companies (similarity × 0.5); a missing form is unknown. `param: "raw"` opts out.

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (CONTRIBUTING.md hard rules).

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
