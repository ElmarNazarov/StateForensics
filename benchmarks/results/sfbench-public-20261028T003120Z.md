## sfbench (public) — MEASURED

| Metric | StateForensics | Naive key-join baseline | Target |
|---|---|---|---|
| Cases / errors | 80 / 0 | | |
| Exact category agreement | 100.0% | | |
| Confirmed mismatch precision | 1.000 | 0.545 | |
| Confirmed mismatch recall | 1.000 | 1.000 | |
| False CONFIRMED on incomplete/ambiguous/pending/unknown | 0 | 15 | 0 (pass) |
| Cause on supported evidence | 15/15 (100%) | n/a | ≥70% (pass) |
| Abstained when evidence insufficient | 5/5 | n/a | all |
| Feasible recovery LAB_VERIFIED | 6/6 (100%) | n/a | ≥70% (pass) |
| False LAB_VERIFIED on negatives | 0 | n/a | 0 (pass) |
| Live side effects | 0 | n/a | 0 (pass) |
| Case latency p50 / p95 | 33 / 59 ms | | |

- ambiguous_wrong_mapping: 100.0% exact
- confirmed_with_cause: 100.0% exact
- exact_tolerance_expected: 100.0% exact
- pending_late_gap: 100.0% exact
- recovery_variants: 100.0% exact

Synthetic fixtures only; this is not a universal detection guarantee. AI hints are not part of this run.
