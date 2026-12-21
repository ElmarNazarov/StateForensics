# Checklists: Knowledge-time completeness

## Safety (constitution)

- [x] No write to a production source. The OAuth2 token request is an authentication call to
      an allowlisted token URL, not a write to the source.
- [x] No consumer group joined or committed. Partitions are consumed directly from
      StateForensics checkpoints.
- [x] Credentials are redacted from errors and gaps, tokens are kept in memory only, and
      fixtures use synthetic secrets.
- [x] A gap is never closed by a note alone. An attestation needs evidence and a second
      subject.

## Correctness

- [x] No confirmed result from a snapshot older than the change (test).
- [x] A historical re-run with `known_at` reproduces the original result (test).
- [x] Gaps detected after `known_at` are ignored, and earlier ones apply (test).
- [x] A cutoff before a closing boundary keeps the gap (test).
- [x] An accepted-loss interval never yields a confirmed result inside it (test).
- [x] A Debezium snapshot in progress is partial (test).
- [x] A stream read stopped before its end offsets is partial with no watermark (test).

## Documentation

- [x] ADR-0004, this folder, `docs/guides/sources.md`, `docs/guides/rules.md`.
- [x] Changes needed in traceability and known-limits are reported to the integrator (not
      edited here).
