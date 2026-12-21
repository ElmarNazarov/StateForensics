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

## Fresh bundle replay (SF-NFR-11)

`just bench-replay` (`go run ./benchmarks/sfbench -replay`) runs the same 104 cases and, for
every stored finding of an exportable category, records a finding-scoped export approval,
exports a signed bundle (tokenized identifiers, Parquet tables), and replays it offline
through a separate engine invocation that gets only the zip and the trusted public key. A
replay is certified when the bundle is valid and trusted, the finding is reproduced with
the same signature and category, the graph digest matches and the Parquet tables read back
to the JSONL bytes. Refused exports are reported by error code and are not counted as
replays.

Measured on 2026-12-21 in the pinned `golang:1.27` container
(`benchmarks/results/replay-all-20261221T201706Z.json`): 105 exportable findings, 105
exported, 105 certified fresh replays (100%; target >= 95%), across
`CONFIRMED_MISMATCH`, `AMBIGUOUS_IDENTITY`, `SOURCE_GAP`, `UNKNOWN_RULE`,
`EXPECTED_DIFFERENCE` and `PENDING_WINDOW`. The corpus is synthetic and shares the
generator of the suite above; it measures replay of bundles this deployment produced, not
replay on independent installations.

## Honest limitations

* The public split was used during development; the first run on it found two real
  defects (an undeclared file import was treated as complete; the generic "timing only"
  hypothesis outranked a specific mechanism of the same class), fixed before the holdout
  was locked and run once.
* Holdout cases come from the same templates with different seeds, so they test
  generalisation over data, not over unseen failure *types*. Independent, externally
  authored cases are still needed before claiming SF-NFR-08 in general.
* AI hints are not part of these numbers; throughput/scale benchmarks are separate.
