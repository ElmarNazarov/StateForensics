# RFC NNNN: Title

- **Status:** draft
- **Requirements:** SF-FR-xx, SF-NFR-xx, SF-T-xx, SD-xx (every ID this changes or relies on)
- **Decision level:** D1 (technical) | D2 (owner)
- **Author:**
- **Created:** YYYY-MM-DD
- **Decision:** (date, who, outcome)
- **Implemented in:** (pull requests)

## Summary

One paragraph: what changes and why.

## Motivation

The problem, with evidence (issues, failing tests, benchmark artifacts). Mark measured and
planned results explicitly.

## Current specification

Name the requirement IDs (from `specs/revision-manifest.json`), quote the requirement text and
name the sections of the master specification affected.

## Proposal

The change in enough detail to implement and review: behaviour, contracts (API, CLI exit
codes, MCP tools, schemas, bundle or plugin formats), configuration, migration.

## Alternatives

Other options considered, including doing nothing, and why they were not chosen.

## Security and safety impact

Effect on the read-only guarantee, egress, lab isolation, secrets, tenancy, approvals,
audit and retention. "None" needs a sentence of justification.

## Compatibility and migration

Who is affected, the deprecation period, how stored data, bundles and clients migrate, and
the rollback or roll-forward plan.

## Test plan

The failing tests to add before implementation (positive, negative, missing information,
denial) and the evidence that will show the change works.

## Traceability changes

Requirement ID → new status or text, and the feature folder (`specs/NNN-*/`) to update.

## Open questions
