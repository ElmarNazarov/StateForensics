## sfbench unseen-failure holdout — MEASURED

Corpus unseen-holdout/v1, sha256:3d9fc6da3ef5a6148f9d18f971800f1f95066b89cf4ad2889f94601012fe2765 (hand-authored, locked before the first engine run).

Cases 30, errors 0, cases fully correct 15/30.

| Metric | All cases | Knowable subset | Naive key-join baseline |
|---|---|---|---|
| Entities / correct | 85 / 53 (62.4%) | 75 / 49 (65.3%) | 85 / 62 (72.9%) |
| CONFIRMED_MISMATCH precision / recall | 0.615 / 0.533 | 0.800 / 0.533 | 0.412 / 0.933 |
| MATCHED precision / recall | 0.917 / 0.635 | 0.912 / 0.646 | 0.941 / 0.923 |
| False definitive / definitive verdicts | 8 / 49 (16.3%) | 5 / 44 (11.4%) | 23 / 85 (27.1%) |
| Committed a verdict where truth is abstain | 5 / 18 (27.8%) | 2 / 12 (16.7%) | 18 / 18 (100.0%) |
| Abstention recall | 0.667 | 0.833 | 0.000 |

Cause on abstain-labelled focus entities: abstained 3/5, not investigated (no stored finding) 2.

### Per family

| Family | Cases ok | Entities correct | False definitive | Committed on abstain truth |
|---|---|---|---|---|
| causal_decoy | 3/3 | 7/7 | 0 | 0/0 |
| clock_skew_duplicate | 0/3 | 1/9 | 0 | 0/1 |
| currency_minor_unit | 1/3 | 3/9 | 3 | 3/3 |
| dst_boundary_cutoff | 3/3 | 6/6 | 0 | 0/1 |
| entity_split_merge | 0/3 | 4/8 | 2 | 0/3 |
| partial_batch_replay | 1/3 | 6/11 | 1 | 0/0 |
| schema_drift_midstream | 3/3 | 6/6 | 0 | 0/3 |
| soft_delete_tombstone | 3/3 | 7/7 | 0 | 0/1 |
| truncated_cdc_transaction | 0/3 | 5/12 | 0 | 0/2 |
| unicode_identifier | 1/3 | 8/10 | 2 | 2/4 |

### False definitive outcomes (found defects)

| Case | Entity | Kind | Truth | Engine | Knowable from inputs |
|---|---|---|---|---|---|
| U-04 | order_line:A-7301|1 | false_matched | CONFIRMED_MISMATCH | MATCHED | true |
| U-07 | customer:KND-4410 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | true |
| U-08 | customer:CAFÉ-12 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | true |
| U-11 | invoice:INV-32001 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | false |
| U-11 | invoice:INV-32002 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | false |
| U-11 | invoice:INV-32003 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | false |
| U-16 | order_line:A-7801|1 | false_matched | CONFIRMED_MISMATCH | MATCHED | true |
| U-16 | order_line:A-7802|1 | false_matched | CONFIRMED_MISMATCH | MATCHED | true |

Synthetic, hand-authored fixtures; NON_DEFINITIVE accepts any non-verdict category. Not a universal detection guarantee.
