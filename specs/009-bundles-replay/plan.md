# Plan — Case bundles and offline replay

## Where it lives

- `crates/artifact/src/bundle.rs` — signed zip, bounded extraction, Parquet members
- `crates/artifact/src/table.rs` — JSONL ⇄ Parquet tables (`parquet` crate, no Arrow, no codecs)
- `internal/service/bundle.go` — export, finding export approvals, replay
- `internal/service/bundle_tokens.go` — identifier tokenization, leak check, detokenize
- `benchmarks/sfbench/replay.go` — fresh-replay measurement (`just bench-replay`)
- `crates/engine/tests/dispatch.rs`
- `examples/erp-demo/run.sh`

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml` (adds
  `POST /v1/projects/{project}/findings/{finding}/approvals` and
  `POST /v1/projects/{project}/bundles/detokenize`; `ReplayResult` adds `tables_read`,
  `table_digest_match`), engine JSON protocol in `crates/engine` (`bundle_create` takes
  `tables`; `bundle_verify` returns `tables`).

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- Identifier tokens: deterministic AEAD (nonce = HMAC of the value, AES-256-GCM), keys
  derived from the project's secret salt. Deterministic so that joins and cross-bundle
  comparison within a project survive; reversible only with the project key. Restricted
  fields keep their one-way digest tokens, and a restricted identifier refuses the export.
- Derived files are re-derived by the engine from the tokenized evidence instead of being
  rewritten as text, so signatures and graph digests stay reproducible on replay. Plan,
  trial and verification files are not replayed and are rewritten as text, then
  leak-checked.
- Parquet: one row per JSONL line with the exact line in `record`, so a read-back has the
  same SHA-256 as the JSONL member; uncompressed because the zip compresses.
- Exportable categories: all but `MATCHED` (not a case) and `INFRA_ERROR` (no evidence of
  the data).
