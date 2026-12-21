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

## Other measured artifacts

* `coverage-<date>.json` (SF-NFR-19): test coverage per unit and for the critical engine set,
  from `just coverage-record`. Floors in `scripts/coverage/floors.json` stop regressions in CI.
* `clean-install-<date>.json` (SF-NFR-22): a clean install from a fresh clone following the
  README, with each step's exit code, the defects it found and its limitations.

## Honest limitations

* The public split was used during development; the first run on it found two real
  defects (an undeclared file import was treated as complete; the generic "timing only"
  hypothesis outranked a specific mechanism of the same class), fixed before the holdout
  was locked and run once.
* Holdout cases come from the same templates with different seeds, so they test
  generalisation over data, not over unseen failure *types*. Independent, externally
  authored cases are still needed before claiming SF-NFR-08 in general.
* AI hints are not part of these numbers; throughput/scale benchmarks are separate.
