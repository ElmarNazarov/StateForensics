# RFCs

An RFC (request for comments) records a change that needs a decision before it is built.
SD-10 of the master specification requires one for
behaviour changes; section 17.4 requires one for breaking changes. ADRs
([`docs/adr/`](../adr/)) record technical decisions taken within the specification; an RFC
proposes a change *to* what the specification, a public contract or the security model says.

## When an RFC is needed

Write an RFC before implementation when a change:

1. **changes a requirement**: adds, removes, weakens or reinterprets an SF-FR, SF-NFR,
   SF-T or SD requirement, changes a target or threshold, or moves something out of the
   mandatory scope (requirement IDs are never deleted; a retired requirement keeps its ID with
   a status and a link to the RFC);
2. **adds or breaks an external surface**: a new or incompatible API route, CLI command or
   exit code, MCP tool, SDK method, schema in `schemas/`, bundle format, plugin contract or
   engine protocol;
3. **changes the security model**: authentication, authorization or approval rules
   (for example four-eyes), secret handling, egress, lab isolation, tenancy, audit or data
   retention, or anything in the [threat model](../security/threat-model.md);
4. **replaces a component the specification names** (for example a queue, store or
   framework), or keeps a deviation from it past a release.

Not needed: bug fixes that restore specified behaviour (link the requirement ID and add a
regression test first, SD-05), refactoring, documentation, tests, and dependency updates that
change no contract. If unsure, open a short RFC; it is cheap to close.

## Lifecycle

| Status | Meaning |
|---|---|
| `draft` | being written; may change freely |
| `proposed` | ready for a decision; open for review in a pull request |
| `accepted` | approved by the owner (D2 decisions) or by a maintainer review (D1); the specification, the requirement registry and tests are updated in the implementing pull requests |
| `rejected` | declined; kept for the record with the reason |
| `implemented` | merged, with the tests and evidence it promised; the RFC lists the pull requests |
| `superseded` | replaced by a later RFC, which it links |

An RFC is accepted before implementation starts (SD-10: "change behavior requires RFC and test
changes before implementation"). The decision levels D0–D3 of section 16 apply: anything that
changes access rights, licences, publication, security, mandatory scope or thresholds is D2
and needs the owner.

## Process

1. Copy [`0000-template.md`](0000-template.md) to `NNNN-short-title.md` with the next free
   four-digit number. Numbers are never reused, including for rejected RFCs.
2. Fill in the requirement IDs affected, the motivation, the proposal, the alternatives,
   the security impact and the test plan. Mark measured and planned results explicitly.
3. Open a pull request with status `proposed`. Discussion happens there.
4. On a decision, set the status, the decision date and who decided, and merge the RFC.
5. Implementing pull requests link the RFC (the pull request template asks for it), update
   the feature folder in `specs/NNN-*/`, add the failing tests first, and keep
   the requirement status in sync (`specs/revision-manifest.json`, see the
   [spec process guide](../guides/spec-process.md)). The last one sets the status to
   `implemented`.

## Index

| RFC | Title | Status | Requirements |
|---|---|---|---|
| [0001](0001-lease-queue-instead-of-temporal.md) | Lease-based job queue instead of Temporal | accepted (owner, 2026-12-24) | SF-NFR-17, SF-FR-39, §6 |
