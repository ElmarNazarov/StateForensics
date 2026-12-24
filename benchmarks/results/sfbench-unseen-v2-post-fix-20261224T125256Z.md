## sfbench unseen-failure holdout — MEASURED

**Run label: post-fix.** NOT blind: run after fixing the engine against the findings of this holdout; the blind result is sfbench-unseen-v2-20261224T122509Z.

Corpus unseen-holdout/v2, sha256:680e305d3fb252eff918eb29e4c3bd8a8a18dcf4a4aa8d5fd7ac1fbc80e8a529 (hand-authored, locked before the first engine run).

Cases 39, errors 0, cases fully correct 36/39.

| Metric | All cases | Knowable subset | Naive key-join baseline |
|---|---|---|---|
| Entities / correct | 92 / 88 (95.7%) | 90 / 87 (96.7%) | 92 / 35 (38.0%) |
| CONFIRMED_MISMATCH precision / recall | 0.941 / 0.941 | 1.000 / 0.941 | 0.255 / 0.765 |
| MATCHED precision / recall | 1.000 / 0.936 | 1.000 / 0.956 | 0.688 / 0.468 |
| False definitive / definitive verdicts | 1 / 61 (1.6%) | 0 / 59 (0.0%) | 48 / 83 (57.8%) |
| Committed a verdict where truth is abstain | 0 / 28 (0.0%) | 0 / 28 (0.0%) | 27 / 28 (96.4%) |
| Abstention recall | 1.000 | 1.000 | 0.000 |

Cause on abstain-labelled focus entities: abstained 3/3, not investigated (no stored finding) 0.

### Per family

| Family | Cases ok | Entities correct | False definitive | Committed on abstain truth |
|---|---|---|---|---|
| approved_fx_scale | 3/3 | 9/9 | 0 | 0/2 |
| clock_skewed_duplicates | 3/3 | 6/6 | 0 | 0/1 |
| crosswalk_split_merge | 4/4 | 9/9 | 0 | 0/1 |
| insufficient_evidence | 6/6 | 13/13 | 0 | 0/9 |
| late_across_cutoff | 4/4 | 8/8 | 0 | 0/3 |
| mixed_timezones | 4/4 | 10/10 | 0 | 0/1 |
| null_missing_default | 3/3 | 10/10 | 0 | 0/4 |
| offset_out_of_order | 3/3 | 5/5 | 0 | 0/2 |
| partial_replay_reordered | 2/3 | 6/7 | 1 | 0/0 |
| redelivery_metadata_only | 1/3 | 3/6 | 0 | 0/1 |
| truncated_cdc_transaction | 3/3 | 9/9 | 0 | 0/4 |

### False definitive outcomes (found defects)

| Case | Entity | Kind | Truth | Engine | Knowable from inputs |
|---|---|---|---|---|---|
| V-06 | invoice:INV-8 | false_confirmed_mismatch | MATCHED | CONFIRMED_MISMATCH | false |

Synthetic, hand-authored fixtures; NON_DEFINITIVE accepts any non-verdict category. Not a universal detection guarantee.
