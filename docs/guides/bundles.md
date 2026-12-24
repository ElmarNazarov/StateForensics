# Case bundles and offline replay

`export` writes a **Forensic Case Bundle**. It is a zip with a manifest, the sanitized
canonical evidence (`events.jsonl`, `views.jsonl`, and the same tables as Parquet:
`events.parquet`, `views.parquet`), the finding, the evidence graph, timeline, hypotheses,
the divergence point (`divergence.json`) and impact, the replay inputs (`replay.json`:
rules, cutoff, completeness, the pipeline's other reconcile inputs `unknown_at_cutoff`,
`unresolved` and `orphaned`, and the graph's identity provenance, crosswalk revision and
truncation marker) and coverage. A plan export adds the plan, its lab trials, its
verifications and `LIMITATIONS.md`. It is signed with the deployment's Ed25519 key, and
every member, Parquet included, is listed by SHA-256 digest. Bundles are kept for 30 days.

The finding, graph, timeline, hypotheses, divergence point and impact in a bundle are
re-derived by the engine from the tokenized evidence (see [identifiers](#identifiers)), so
they are consistent with `events` and `views` and replay to the same signature and graph
digest. AI proposals are not exported; the hypotheses are the deterministic ones.

## Who may export what

Export needs `bundle.export` permission and a valid reviewer approval with scope `export`:

| Request | Allowed when | Otherwise |
|---|---|---|
| `export <plan-id>` | the plan is not expired, not rejected, and has an unexpired `export` approval for its current input hash (see [recovery lab](recovery-lab.md#approval)) | `CONFLICT` (expired), `APPROVAL_REQUIRED` |
| `export <finding-id>` | the finding's category describes a case, and either a recovery plan of the finding passes the row above, or the finding has an unexpired finding-scoped export approval for its current revision and signature, given by a reviewer other than the exporter, and no matching rejection | `APPROVAL_REQUIRED` |
| `export <finding-id>` of a `MATCHED` or `INFRA_ERROR` finding | never: `MATCHED` is not a case, `INFRA_ERROR` means the evaluation failed and carries no evidence of the data | `UNSUPPORTED` (400) |

Exportable categories: `CONFIRMED_MISMATCH`, `POSSIBLE_MISMATCH`, `AMBIGUOUS_IDENTITY`,
`SOURCE_GAP`, `PENDING_WINDOW`, `EXPECTED_DIFFERENCE`, `UNKNOWN_RULE`.

A finding-scoped approval is recorded by a reviewer (`plan.approve` permission):

```sh
stateforensics approve --finding <finding-id>            # scope is always export
curl -X POST .../v1/projects/<p>/findings/<finding-id>/approvals -d '{"decision":"approve","scope":"export"}'
```

It expires like plan approvals and is bound to the finding's revision and signature, so a
new revision needs a new approval. The reviewer who approved cannot export on that approval
alone (unless both the project policy and the deployment allow self-approval), and an
approval made under an earlier project policy is stale. A `lab_rehearsal` approval
is never export authority. The web UI offers `Approve export` and `Export bundle` for the
exportable categories; the MCP tool `export_forensic_case` states the same rules.

## Classification and the leak check

Fields that a source spec classifies `pii` or `secret` (`fieldClassifications`) are
restricted. Records of such a source are stored as `restricted`, other records as
`sanitized`.

- Raw source keys (`source_key`) are removed from exported events.
- Restricted field values in `events.jsonl` and `views.jsonl` (current values and history)
  are replaced by salted tokens `tok:<hex>`. The manifest records
  `policy.restricted_fields: tokenized`.
- Before signing, every file and the manifest are searched for the clear restricted
  values: as JSON, and as bare text inside longer strings such as logical ids, graph node
  ids, `replay.json` and the manifest scope. Values of four or more characters match as
  any substring; shorter values and numbers match as a token bounded by non-alphanumeric
  characters. Short and numeric values are not matched inside ledger positions and the
  identifiers generated from them (`offset`, `partition`, `seq`, `revision`, `digest`
  values, `<partition>/<offset>` deliveries, generated event ids such as
  `snap:<read id>:<n>` or `<partition>:row:<n>`) or inside RFC 3339 timestamps; they are
  still matched in field values, logical ids and declared event ids. Any hit refuses the
  export with `POLICY_DENIED`.
- When the finding itself is about a restricted field (its expected and actual values are
  clear text) the export is refused. A `pii`/`secret` field that is also an identifier
  (entity key or `id` field) is refused too: identifiers leave as reversible tokens, and a
  restricted value must only leave one-way.

## Identifiers

Identifiers never leave in clear text. These are replaced by tokens:

- logical entity ids (`order_line:10482|1` becomes `order_line:idt_…`: the entity type
  stays readable) wherever they occur, including parents and `unknown_at_cutoff`;
- values of identifier fields: the source's key fields, fields declared with type `id`,
  the logical entity keys and the logical names the rule set maps onto them;
- event ids (also in evidence references) and the envelope references
  `transaction_ref`, `causation_ref`, `correlation_ref`, `trace_ref`, `span_ref`,
  `parent_span_ref`, `before_ref`, `after_ref`.

A token is `idt_` followed by base32 of `nonce || AES-256-GCM(value)`, with the nonce an
HMAC-SHA256 of the value. Both keys are derived from the project's secret key, so:

- the same value always gets the same token within a project: joins, parents, impact
  counts and correlation survive, and bundles of one project can be compared;
- different projects get different tokens;
- a token turns back into the value only with the project key:
  `stateforensics detokenize <token>...` or `POST /v1/projects/{p}/bundles/detokenize`
  (`bundle.export` permission, audited). Restricted-field tokens (`tok:…`) are one-way
  digests and cannot be reversed.

The construction reveals equality of identifiers and nothing else. It is not differential
privacy: counts and timing stay visible.

Ledger positions (partition, offset), digests and timestamps are kept. Plan, trial and
verification files are rewritten as text (whole logical ids, then values of four or more
characters, numbers only as whole tokens).

Fail-closed checks before signing:

- tokenization preserves equality, so the finding re-derived from the tokenized views must
  have the same category as the original; a rule that reads the text of an identifier (a
  prefix, a pattern, a number) would change it, and the export is refused with
  `POLICY_DENIED`;
- every file and the manifest are searched for clear identifiers of four or more
  characters (numbers as whole tokens, outside ledger positions, digests, timestamps and
  tokens); any hit refuses the export with `POLICY_DENIED`. Shorter values such as line
  number `1` cannot be told apart from ordinary numbers and are not searched for; they are
  still tokenized wherever they are identifiers.

## Parquet tables

`events.parquet` and `views.parquet` hold one row per JSONL line: a `row` number, typed
string columns for the main fields (events: `event_id`, `source`, `partition`, `offset`,
`op`, `entity_type`, `logical_entity_id`, `event_time`, `observed_time`, `digest`;
views: `logical_id`, `entity_type`, `identity`, `parent`) and a `record` column with
the line exactly as written. They are uncompressed (the zip compresses) and written without
Arrow. Replay reads the tables back from Parquet; their rows must have the same SHA-256 as
the JSONL members listed in the manifest (`table_digest_match`).

## Replay

```sh
stateforensics replay case.zip --trusted-key <base64 ed25519 public key>
```

Replay runs fully offline: no server, no network, no model. It reports:

- `valid`: manifest and digests intact, signature internally consistent (any tampering
  fails here). The ZIP container must also be exactly in the form the exporter writes:
  - each local header repeats its central directory entry;
  - members follow each other without gaps;
  - there are no comments or extra fields, the attributes are those of regular files, and
    deflate padding bits are zero;
  - the host system recorded for each member is Unix on every platform the exporter runs
    on. Bundles exported on Windows before this was pinned record DOS and still verify.

  So a changed byte anywhere in the file is refused, including container metadata that the
  digests do not cover;
- `signer` and `trusted`: whether the signer is a key you trust;
- `finding_reproduced` and `reproduced_category`: the engine re-derives the same finding
  from the bundled evidence and rules, with the same `unknown_at_cutoff`, `unresolved` and
  `orphaned` inputs as the original run (bundles from earlier builds lack them and replay
  without them);
- `graph_digest_match`: the evidence graph is byte-identical. The graph's per-source
  coverage is not part of the digest. A bundle exported before edges carried a direction
  and event nodes carried positions and entity versions replays with
  `graph_digest_match: false` on a current engine, even with unchanged inputs;
- `tables_read` and `table_digest_match`: the events and views were read from the Parquet
  tables, and those read back to exactly the JSONL bytes (absent for a bundle without
  Parquet tables, which replays from JSONL).

The fresh-replay success rate over the benchmark corpus is measured by
`just bench-replay` (artifact `benchmarks/results/replay-*.json`).

Who decides trust differs by surface:

| Surface | Trusted keys |
|---|---|
| CLI `stateforensics replay` | every `--trusted-key`, plus the public key in the local data directory (`keys/bundle-signing.json`) if present. Exit 4 when the signer is not trusted. |
| `POST /v1/bundles/replay` and the SDKs | only this deployment's signing key. A key passed as `?trusted_key=` lets a foreign bundle be checked for integrity, but it is reported with `trusted: false`. |

Over the API, `signer_matches_supplied_key` is `true` only when the signer is not the
deployment key and equals one of the keys passed as `?trusted_key=`. It is `false` (and
omitted) for a deployment-signed bundle and for any other signer.

## The signing key

All pods of a deployment must sign with the same key. Either set
`SF_BUNDLE_SIGNING_KEY` (base64 32-byte Ed25519 seed) and optionally
`SF_BUNDLE_PUBLIC_KEY` (must match the seed), generated with `stateforensics keygen`, or
share `$SF_DATA_DIR`, where the first process generates `keys/bundle-signing.json` and every
other process reads the same key. See [operations](operations.md#bundle-signing-key).
Replacing the key means that bundles signed with the old key no longer verify as trusted on
this deployment.
