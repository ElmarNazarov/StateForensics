# ADR-0005: Keyed audit chain (signed head anchors)

- Status: accepted for the current build
- Date: 2026-12-22

## Context

The audit trail (spec §11, §17.3, SF-NFR-15) is one SHA-256 hash chain over all projects.
A hash chain detects edits only by someone who cannot write the store: with write access to
PostgreSQL or the file store's data directory, every event can be edited and every later
hash recomputed, and the result is again a valid chain. Retention checkpoints are already
signed with the deployment's Ed25519 key, but the events after a checkpoint were protected by
their hash links only.

Options:

1. **HMAC per event** with a key from the secret store. Every replica that appends needs the
   key, and so does every verifier; verification is not possible without the secret, and a
   key rotation needs a re-keying scheme for old events. The deployment has no HMAC key
   management for audit today (the schedule HMAC key is a different purpose).
2. **Signed head anchors** with the existing deployment Ed25519 key (the bundle signing key,
   `SF_BUNDLE_SIGNING_KEY` or the generated key under `$SF_DATA_DIR/keys`). An anchor signs
   (seq, hash) of the chain head. Because each hash commits to all earlier events, one
   signature covers the whole history up to that head. Verification needs only public keys.
3. External timestamping or transparency logs: out of scope for a self-hosted deployment
   without outbound dependencies.

## Decision

Option 2.

- `storage.AuditAnchor` {seq, hash, time, reason, key_id, public_key, signature}; the
  signature covers a canonical payload (`sf-audit-anchor-1`). Anchors are stored apart from
  the chain (PostgreSQL table `audit_anchors`, migration 00003; the file store keeps them in
  its snapshot) and are not audit events, so anchoring never changes the chain.
- The store accepts an anchor only for an event of the chain with that hash.
- Anchors are made by the worker every `SF_AUDIT_ANCHOR_INTERVAL` (default 15 minutes, one
  worker per interval through a lease), when a worker stops (after the job drain), before
  every backup (so the backup carries an anchor over its whole chain), after a restore, and on
  demand (`POST /v1/ops/audit/anchor`, `stateforensics audit anchor`). An unchanged head is
  not anchored twice by the same key.
- Verification (`GET /v1/ops/audit/verify`, `stateforensics audit verify`, and
  `VerifyAuditTrail` used by restore checks and benchmarks) checks the retention checkpoint
  signature, the hash chain, every anchor signature, and that the chain still carries the
  head each trusted anchor signed (`storage.CheckAuditAnchors`). It reports one status:
  `verified`, `unanchored` (hash chain only), `tampered` (with the reason, e.g. the seq
  whose history was rewritten or the anchor beyond a cut chain) or `key_unavailable`.
  A missing key is never a silent pass.
- Restore requires every anchor in a backup to be signed by a trusted key and to match the
  backup's chain.
- Key rotation: each anchor carries its public key; the trusted set is the current key plus
  `SF_AUDIT_TRUSTED_KEYS` (previous public keys). Anchors by other keys are counted as
  untrusted and never count as proof. Retention checkpoints are verified against the same
  set, so a rotation keeps pruned trails verifiable.
- Retention drops anchors behind a new checkpoint (the signed checkpoint covers them).

## Consequences

- Rewriting history up to the latest anchor is detected without any secret on the verifier
  side. Events after the latest anchor are protected only by their hash links; the anchor
  interval bounds that window.
- Someone with write access who also deletes anchors rolls detection back to the newest
  remaining anchor (or to `unanchored`). Anchors can be exported (`audit anchor --output
  json`) and kept elsewhere; an external anchor store is not built.
- Losing the signing key without listing its public key as trusted makes old anchors
  untrusted and old checkpoints unverifiable: keep previous public keys.
- 17.3 audit retention: the default stays 90 days (`domain.DefaultRetention`,
  `SF_AUDIT_DAYS` unset), applied by the worker at start and hourly; covered by
  `TestAuditRetentionDefaultsToNinetyDays` and `TestWorkerAppliesAuditRetentionAndAnchorsHead`.
