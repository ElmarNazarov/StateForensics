# Case bundles and offline replay

`export` writes a **Forensic Case Bundle**. It is a zip with a manifest, the sanitized
canonical evidence (`events.jsonl`, `views.jsonl`), the finding, the evidence graph,
timeline, hypotheses, the divergence point (`divergence.json`) and impact, the replay inputs
(`replay.json`: rules, cutoff, completeness, the pipeline's other reconcile inputs
`unknown_at_cutoff`, `unresolved` and `orphaned`, and the graph's identity provenance,
crosswalk revision and truncation marker) and coverage. A plan export adds the plan, its lab
trials, its verifications and `LIMITATIONS.md`. It is signed with the deployment's Ed25519
key, and every member is listed by SHA-256 digest. Bundles are kept for 30 days.

## Who may export what

Export needs `bundle.export` permission and a valid reviewer approval with scope `export`.
Approvals live on recovery plans (see [recovery lab](recovery-lab.md#approval)):

| Request | Allowed when | Otherwise |
|---|---|---|
| `export <plan-id>` | the plan is not expired, not rejected, and has an unexpired `export` approval for its current input hash | `CONFLICT` (expired), `APPROVAL_REQUIRED` |
| `export <finding-id>` of a `CONFIRMED_MISMATCH` | some recovery plan of that finding passes the row above | `APPROVAL_REQUIRED` |
| `export <finding-id>` of any other category | never: recovery plans exist only for `CONFIRMED_MISMATCH`, and there is no finding-scoped export approval yet | `UNSUPPORTED` (400) |

A `lab_rehearsal` approval is never export authority. The web UI shows the finding export
button only for `CONFIRMED_MISMATCH` findings and explains why otherwise; the MCP tool
`export_forensic_case` states the same limit.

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
- Identifiers are not tokenized. A `pii`/`secret` field that is part of an entity key ends
  up in logical ids, so such a finding cannot be exported. The same holds when the finding
  itself is about a restricted field (its expected and actual values are clear text).

## Replay

```sh
stateforensics replay case.zip --trusted-key <base64 ed25519 public key>
```

Replay runs fully offline: no server, no network, no model. It reports:

- `valid`: manifest and digests intact, signature internally consistent (any tampering
  fails here);
- `signer` and `trusted`: whether the signer is a key you trust;
- `finding_reproduced` and `reproduced_category`: the engine re-derives the same finding
  from the bundled evidence and rules, with the same `unknown_at_cutoff`, `unresolved` and
  `orphaned` inputs as the original run (bundles from earlier builds lack them and replay
  without them);
- `graph_digest_match`: the evidence graph is byte-identical. The graph's per-source
  coverage is not part of the digest. A bundle exported before edges carried a direction
  and event nodes carried positions and entity versions replays with
  `graph_digest_match: false` on a current engine, even with unchanged inputs.

Who decides trust differs by surface:

| Surface | Trusted keys |
|---|---|
| CLI `stateforensics replay` | every `--trusted-key`, plus the public key in the local data directory (`keys/bundle-signing.json`) if present. Exit 4 when the signer is not trusted. |
| `POST /v1/bundles/replay` and the SDKs | only this deployment's signing key. A key passed as `?trusted_key=` lets a foreign bundle be checked for integrity, but it is reported with `trusted: false`. |

Over the API, `signer_matches_supplied_key` is set to `true` for every valid bundle whose
signer is not the deployment key, whether or not a matching key was supplied. Read it only
together with `signer`.

## The signing key

All pods of a deployment must sign with the same key. Either set
`SF_BUNDLE_SIGNING_KEY` (base64 32-byte Ed25519 seed) and optionally
`SF_BUNDLE_PUBLIC_KEY` (must match the seed), generated with `stateforensics keygen`, or
share `$SF_DATA_DIR`, where the first process generates `keys/bundle-signing.json` and every
other process reads the same key. See [operations](operations.md#bundle-signing-key).
Replacing the key means that bundles signed with the old key no longer verify as trusted on
this deployment.
