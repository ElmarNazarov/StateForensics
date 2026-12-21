# sfbench — labelled benchmark suite

`go run ./benchmarks/sfbench` (or `just bench`) generates the suite from fixed seeds and runs
every case through the real service layer, the `sf-engine` binary and the in-process
fixture lab — the same code paths as the CLI and API. No network, no real systems,
synthetic data only.

## Suite (spec §12)

| Category | Public | Holdout | Variants |
|---|---|---|---|
| Exact / tolerance / expected difference | 20 | 6 | exact match, approved tolerance (`within`), approved expected-difference rule |
| Ambiguous / wrong mapping | 15 | 4 | key collision after approved normalisation, unit mismatch without conversion |
| Pending / late / gap | 15 | 5 | inside lag window, partial feed missing a record, undeclared completeness |
| Confirmed with known mechanism | 20 | 6 | failed downstream handler, duplicate processing, unobserved cause, unknown (must abstain) |
| Recovery variants | 10 | 3 | feasible low/high, negative: only non-idempotent action, only direct mutation |

Ground truth per case: expected category per entity, supported cause (or `abstain`),
expected recovery class. The baseline is a naive exact key join with value equality.

## Locked holdout

`benchmarks/holdout.lock` pins the digest of the 24 holdout cases. The runner refuses to
run if the generator changes them. Re-locking needs owner approval (D2).

## Results

`benchmarks/results/*.json|md` are **measured** artifacts (environment profile embedded).
Results committed on 2026-12-19 in the pinned `golang:1.27` container (linux/amd64; see the
`environment` block of the JSON artifact):

* holdout (24): 100% category agreement, 0 false CONFIRMED on incomplete/ambiguous/pending/
  unknown (baseline: 5), cause 5/5, abstain 1/1, recovery 2/2 LAB_VERIFIED, 0 false
  LAB_VERIFIED, 0 live side effects.
* public (80): same gates, baseline produced 15 false confirmed mismatches.

## sfops — persistence and recovery

`go run ./benchmarks/sfops` (or `just bench-ops`) measures SF-NFR-17 and SF-NFR-18 on one
machine: a worker that crashed right after renewing its job lease is replaced by a second
worker running the production job loop and reaper (lease TTL 30 s, reaper every 15 s), and
the time until the job has succeeded is recorded together with the number of handler runs
(an accepted effect must happen once). A scheduled backup of a synthetic reference dataset
is restored into an empty deployment and compared (documents, CAS objects, audit head,
audit chain). The RPO figure is a bound (backup interval plus measured backup duration), not
an end-to-end loss measurement.

Committed artifact `results/sfops-20261221T192838Z.*` (pinned `golang:1.27` container,
linux/amd64, file store and FS CAS): lease recovery 31.0–31.1 s in 3 trials (target 300 s),
one handler run each; backup 3.9 s and restore 1.9 s for 3000 documents, 3000 audit events
and 1000 × 4 KiB objects; restored state identical. The dataset is small (the file store
persists on every write, so generating a large dataset through it is slow); PostgreSQL, S3
and production-sized datasets have not been measured.

## Honest limitations

* The public split was used during development; the first run on it found two real
  defects (an undeclared file import was treated as complete; the generic "timing only"
  hypothesis outranked a specific mechanism of the same class), fixed before the holdout
  was locked and run once.
* Holdout cases come from the same templates with different seeds, so they test
  generalisation over data, not over unseen failure *types*. Independent, externally
  authored cases are still needed before claiming SF-NFR-08 in general.
* AI hints are not part of these numbers; throughput/scale benchmarks are separate.
