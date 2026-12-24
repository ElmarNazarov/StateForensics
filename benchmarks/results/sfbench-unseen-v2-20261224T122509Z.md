## sfbench unseen-failure holdout — MEASURED

Corpus unseen-holdout/v2, sha256:680e305d3fb252eff918eb29e4c3bd8a8a18dcf4a4aa8d5fd7ac1fbc80e8a529 (hand-authored, locked before the first engine run).

Cases 39, errors 0, cases fully correct 31/39.

| Metric | All cases | Knowable subset | Naive key-join baseline |
|---|---|---|---|
| Entities / correct | 92 / 82 (89.1%) | 90 / 81 (90.0%) | 92 / 35 (38.0%) |
| CONFIRMED_MISMATCH precision / recall | 0.762 / 0.941 | 0.800 / 0.941 | 0.255 / 0.765 |
| MATCHED precision / recall | 0.936 / 0.936 | 0.935 / 0.956 | 0.688 / 0.468 |
| False definitive / definitive verdicts | 8 / 68 (11.8%) | 7 / 66 (10.6%) | 48 / 83 (57.8%) |
| Committed a verdict where truth is abstain | 6 / 28 (21.4%) | 6 / 28 (21.4%) | 27 / 28 (96.4%) |
| Abstention recall | 0.786 | 0.786 | 0.000 |

Cause on abstain-labelled focus entities: abstained 3/3, not investigated (no stored finding) 0.

### Per family

| Family | Cases ok | Entities correct | False definitive | Committed on abstain truth |
|---|---|---|---|---|
| approved_fx_scale | 3/3 | 9/9 | 0 | 0/2 |
| clock_skewed_duplicates | 2/3 | 5/6 | 1 | 1/1 |
| crosswalk_split_merge | 4/4 | 9/9 | 0 | 0/1 |
| insufficient_evidence | 5/6 | 12/13 | 1 | 1/9 |
| late_across_cutoff | 3/4 | 7/8 | 1 | 0/3 |
| mixed_timezones | 4/4 | 10/10 | 0 | 0/1 |
| null_missing_default | 3/3 | 10/10 | 0 | 0/4 |
| offset_out_of_order | 2/3 | 4/5 | 1 | 1/2 |
| partial_replay_reordered | 2/3 | 6/7 | 1 | 0/0 |
| redelivery_metadata_only | 2/3 | 4/6 | 0 | 0/1 |
| truncated_cdc_transaction | 1/3 | 6/9 | 3 | 3/4 |

### False definitive outcomes (found defects)

| Case | Entity | Kind | Truth | Engine | Knowable from inputs |
|---|---|---|---|---|---|
| V-02 | payment:PAY-2001 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | true |
| V-06 | invoice:INV-8 | false_confirmed_mismatch | MATCHED | CONFIRMED_MISMATCH | false |
| V-07 | account:ACC-1 | false_matched | NON_DEFINITIVE | MATCHED | true |
| V-08 | account:ACC-11 | false_matched | NON_DEFINITIVE | MATCHED | true |
| V-08 | account:ACC-12 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | true |
| V-13 | stock:ST-07|SKU-G | false_confirmed_mismatch | MATCHED | CONFIRMED_MISMATCH | true |
| V-28 | device:DEV-5 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | true |
| V-34 | subscription_plan:SUB-1 | false_matched | NON_DEFINITIVE | MATCHED | true |

Synthetic, hand-authored fixtures; NON_DEFINITIVE accepts any non-verdict category. Not a universal detection guarantee.
