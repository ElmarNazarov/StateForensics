## sfbench unseen-failure holdout — MEASURED

**Run label: post-fix.** Post-fix run, not blind: the corpus and the first (blind) results were seen before the engine changes this run measures. The pre-fix blind result is sfbench-unseen-20261222T094354Z.

Corpus unseen-holdout/v1, sha256:3d9fc6da3ef5a6148f9d18f971800f1f95066b89cf4ad2889f94601012fe2765 (hand-authored, locked before the first engine run).

Cases 30, errors 0, cases fully correct 17/30.

| Metric | All cases | Knowable subset | Naive key-join baseline |
|---|---|---|---|
| Entities / correct | 85 / 54 (63.5%) | 75 / 50 (66.7%) | 85 / 62 (72.9%) |
| CONFIRMED_MISMATCH precision / recall | 0.750 / 0.600 | 1.000 / 0.600 | 0.412 / 0.933 |
| MATCHED precision / recall | 1.000 / 0.596 | 1.000 / 0.604 | 0.941 / 0.923 |
| False definitive / definitive verdicts | 3 / 43 (7.0%) | 0 / 38 (0.0%) | 23 / 85 (27.1%) |
| Committed a verdict where truth is abstain | 3 / 18 (16.7%) | 0 / 12 (0.0%) | 18 / 18 (100.0%) |
| Abstention recall | 0.778 | 1.000 | 0.000 |

Cause on abstain-labelled focus entities: abstained 3/5, not investigated (no stored finding) 2.

### Per family

| Family | Cases ok | Entities correct | False definitive | Committed on abstain truth |
|---|---|---|---|---|
| causal_decoy | 3/3 | 7/7 | 0 | 0/0 |
| clock_skew_duplicate | 0/3 | 1/9 | 0 | 0/1 |
| currency_minor_unit | 2/3 | 6/9 | 3 | 3/3 |
| dst_boundary_cutoff | 3/3 | 6/6 | 0 | 0/1 |
| entity_split_merge | 0/3 | 4/8 | 0 | 0/3 |
| partial_batch_replay | 0/3 | 2/11 | 0 | 0/0 |
| schema_drift_midstream | 3/3 | 6/6 | 0 | 0/3 |
| soft_delete_tombstone | 3/3 | 7/7 | 0 | 0/1 |
| truncated_cdc_transaction | 0/3 | 5/12 | 0 | 0/2 |
| unicode_identifier | 3/3 | 10/10 | 0 | 0/4 |

### False definitive outcomes (found defects)

| Case | Entity | Kind | Truth | Engine | Knowable from inputs |
|---|---|---|---|---|---|
| U-11 | invoice:INV-32001 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | false |
| U-11 | invoice:INV-32002 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | false |
| U-11 | invoice:INV-32003 | false_confirmed_mismatch | NON_DEFINITIVE | CONFIRMED_MISMATCH | false |

Synthetic, hand-authored fixtures; NON_DEFINITIVE accepts any non-verdict category. Not a universal detection guarantee.
