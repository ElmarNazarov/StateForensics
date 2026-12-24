# Independent AI-assisted audits of 2026-12-24

Two read-only audits compared the master specification with the implementation on `main` at
commit `cb38b26`. Each was run by an AI model in its own session, separately from the sessions
that wrote the code, and neither changed a repository file. They are recorded here as **review
evidence**. They are not independent acceptance (SD-08): no person reviewed the requirements
for this record, and no requirement is `accepted` because of them.

| Audit | Scope | What was run |
|---|---|---|
| A | SF-FR-01 … SF-FR-30, SF-T-01 … SF-T-28 | read the specification, code and cited tests; re-checked the most severe findings in the code and reproduced two in throwaway containers; `just rust-test` and `just go-test` passed |
| B | SF-FR-31 … SF-FR-40, SF-NFR-*, SD-*, SF-T-29 … SF-T-34, specification sections 9, 11, 13, 17 and 18 | `just spec-check` and the auth, MCP, API and client Go tests passed; two probe tests in a disposable copy of the repository |

## Disposition of the findings

The disposition comes from the merged pull requests that name each finding; it was not
re-verified line by line for this record, except where marked *checked*. "This change" is the
governance change that adds this file.

### Audit A

| Finding | Requirements | Summary | Disposition |
|---|---|---|---|
| H1 | SF-FR-16, SF-T-15, SF-NFR-06 | definitive `MATCHED` while a source the rule reads is gapped, partial or stale | fixed in #43 |
| H2 | SF-FR-08, SF-FR-13, SF-T-08 | decimals past 28 significant digits silently rounded | fixed in #43 |
| H3 | SF-FR-11, SF-FR-12 | numeric keys differing only in trailing zeros became different entities | fixed in #43 |
| H4 | SF-FR-05, SF-T-05 | an HTTP 200 page without the collection counted as an empty, finished collection | fixed in #40 |
| H5 | SF-FR-01, SF-T-01 | an administrator could mint a token for any project member and skip break-glass | fixed in #39 |
| H6 | SF-FR-02, SF-T-02 | field classifications not validated; unknown values failed open | fixed in #39 |
| H7 | SF-FR-21, SF-FR-22, SF-T-19 | `MECHANISM_SUPPORTED` on flagged edges and on edges leaving a failure | fixed in #43 (*checked*: `crates/graph/src/hypothesis.rs` filters flagged and ambiguous edges) |
| H8 | SF-FR-03, SF-T-03 | a malformed first CSV field panicked the parser | fixed in #40 |
| M1 | SF-FR-15, SF-FR-16 | `transition` gave definitive mismatches on sampled history | fixed in #43 |
| M2 | SF-FR-24, SF-T-23 | impact reported complete with `UNKNOWN_RULE` or `INFRA_ERROR` siblings | fixed in #43 |
| M3 | SF-FR-09, SF-T-06 | Debezium restart duplicates not deduplicated | fixed in #40 |
| M4 | SF-FR-25, SF-FR-26, SF-FR-28, SF-T-24 | the stale-precondition guard could not see new evidence | fixed in #36 |
| M5 | SF-FR-29, SF-FR-30, SF-T-28 | `LAB_VERIFIED` reachable with refused plan actions | fixed in #36 |
| M6 | SF-FR-28, SF-T-27 | lab traffic followed `HTTP(S)_PROXY` | fixed in #36 |
| M7 | SF-FR-28 | the `plugin-lab@1` profile could not be opened and lacked guards | fixed in #36 |
| M8 | SF-FR-18 | no incremental per-entity streaming reconciliation, yet `verified` | **open**: this change sets SF-FR-18 to `implemented` and records the deviation in known limits (*checked*: no per-entity recomputation on ingest) |
| M9 | SF-FR-01 | streams outliving revocation, source-restricted metadata reads, summaries without `evidence.read`, existence oracle, connector-health paging | fixed in #39; the remaining low items (plugin list showing project ids, webhook 404 against 401) are not named there and stay open |
| M10 | SF-FR-02, SF-T-02 | placeholder registry fields, scope not checked at registration | `adapter_version` and per-adapter scope validation fixed in #39; the static capability table is not addressed |
| M11 | SF-FR-03, SF-FR-05, SF-FR-07 | trailing JSON data dropped, invalid UTF-8 replaced, flatten collisions, XLSX headers | fixed in #40 |
| M12 | SF-FR-07 | RabbitMQ rejects without raw bytes, Kafka key not stored, non-object webhook bodies, mirror queue by name | fixed in #40 |
| M13 | SF-FR-15 | missing rule operands accepted; decimal overflow panics | fixed in #43 |
| M14 | SF-FR-21, SF-FR-22, SF-FR-36 | AI rejections dropped, untokenized node ids, experiments upgrading opposing hypotheses, no fixture version, truncation ignored | fixed in #43 |
| L1 | several | lower-severity items | not tracked one by one here; open unless a later change names them |
| D | traceability | claims without an artifact (RabbitMQ fixture test, weak cited tests) | live RabbitMQ and Debezium tests added in #40; cited lab tests strengthened in #36; SF-FR-06 and SF-FR-07 notes corrected in this change. There is still no CSV or XLSX export path; CSV formula-like input cells are quarantined since #40 |

### Audit B

| Finding | Requirements | Summary | Disposition |
|---|---|---|---|
| F1 | SD-01 | `verified` while the master specification was a draft | this change: owner approval recorded (see [decisions](../../specs/001-governance/decisions.md)); SD-01 set to `implemented`, because approval came after implementation |
| F2 | SF-NFR-06, SF-NFR-08 | `verified` although a curated suite still shows false definitive verdicts | this change: SF-NFR-06 set to `implemented` with the numbers; SF-NFR-08 note says the cause target holds on generator-family faults only |
| F3 | SF-FR-35 | MCP tool arguments put into REST paths unescaped | fixed in #39 |
| F4 | SF-NFR-15 | project retention bounds not enforced; legal hold without authority | fixed in #39 |
| F5 | SF-FR-01, SF-NFR-14 | source-restricted tokens read other sources' specs and profiles | fixed in #39 |
| F6 | §13 | connector-health pagination dropped rows | fixed in #39 |
| F7 | SF-FR-34 | §9 endpoints missing | added in #44 |
| F8 | §11, §13 | no ingest or quarantine quotas; no invariant-drift alert | added in #44 |
| F9 | §17.3 | bundle replay without scope or quota | fixed in #39 |
| F10 | §17 | `/metrics` open on the API listener | fixed in #39 |
| F11 | SF-FR-01 | administrator token minting for members | fixed in #39 |
| F12 | §17.1 | unmatched routes not problem+json | fixed in #39 |
| F13 | SF-FR-34 | orphaned idempotency claim | fixed in #39 |
| F14 | §3 | raw driver errors shown to non-evidence roles | fixed in #39 |
| F15 | SF-FR-33, §17.2 | missing review flows in the web UI, `unsafe-inline` CSP, stale web README, uncapped MCP results | flows, CSP and README in #44; MCP result cap in #39 |
| — | SD-11 | rested on the rules file for AI tools alone | this change cites branch protection, CONTRIBUTING.md and the secret scan |
| — | SD-06, SD-12 | no approving review required on `main` | unchanged: single maintainer; stated in the notes and in known limits |
| — | §11 | "CSV cells escaped on export" has no export path | open: not yet recorded as not applicable in the threat model |
