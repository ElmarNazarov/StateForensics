## sfbench fuzzy (all) — MEASURED (threshold override 0.95, sensitivity run)

10 cases, 1122 legacy records (705 with a true ERP order, 360 without, 57 ambiguous duplicates).

| Metric | Value | 95% CI (Wilson) | Target |
|---|---|---|---|
| Top-1 candidate precision (proposals incl. on negatives) | 0.9521 | 0.9335 – 0.9657 | ≥ 0.95 (MEASURED_MET) |
| Clear-winner precision (margin met) | 0.9529 | 0.9339 – 0.9666 | |
| Top-1 recall on true pairs | 0.9305 | | |
| Recall within the kept candidates (k ≤ 5) | 0.9333 | | |
| Ambiguous duplicates held for review (no clear winner) | 1.0000 | | all |

Outcomes: tp 656, fp_wrong 2, fp_negative 31, fn 47, tn 329, ambiguous_held 57, ambiguous_forced 0.

| Variant | Outcomes |
|---|---|
| case | tp 88 |
| deletion | fn 3, tp 64 |
| distractor_other_business_case | tp 12 |
| distractor_other_business_deletion | fn 1, tp 8 |
| distractor_other_business_exact | tp 10 |
| distractor_other_business_no_legal_form | tp 11 |
| distractor_other_business_punctuation | tp 11 |
| distractor_other_business_transposition | tp 8 |
| distractor_other_business_typo | tp 8 |
| distractor_sister_company_case | tp 6 |
| distractor_sister_company_deletion | tp 5 |
| distractor_sister_company_exact | tp 5 |
| distractor_sister_company_no_legal_form | fp_wrong 2, tp 6 |
| distractor_sister_company_punctuation | tp 8 |
| distractor_sister_company_transposition | tp 9 |
| distractor_sister_company_typo | fn 1, tp 3 |
| duplicate_order | ambiguous_held 57 |
| exact | tp 89 |
| fee_deducted | fn 39 |
| hard_negative_amount | tn 85 |
| hard_negative_sister_company | fp_negative 31, tn 4 |
| negative_unrelated | tn 240 |
| no_legal_form | tp 75 |
| punctuation | tp 83 |
| transposition | tp 74 |
| typo | fn 3, tp 73 |

Fuzzy candidates are review proposals only, never decisive. Labels come from the generator (synthetic ground truth), not from a human review of real data.
