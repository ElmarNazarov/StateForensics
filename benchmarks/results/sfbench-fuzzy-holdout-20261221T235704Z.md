## sfbench fuzzy (holdout) — MEASURED

4 cases, 439 legacy records (274 with a true ERP order, 139 without, 26 ambiguous duplicates).

| Metric | Value | 95% CI (Wilson) | Target |
|---|---|---|---|
| Top-1 candidate precision (proposals incl. on negatives) | 1.0000 | 0.9854 – 1.0000 | ≥ 0.95 (MEASURED_MET) |
| Clear-winner precision (margin met) | 1.0000 | 0.9853 – 1.0000 | |
| Top-1 recall on true pairs | 0.9489 | | |
| Recall within the kept candidates (k ≤ 5) | 0.9489 | | |
| Ambiguous duplicates held for review (no clear winner) | 1.0000 | | all |

Outcomes: tp 260, fp_wrong 0, fp_negative 0, fn 14, tn 139, ambiguous_held 26, ambiguous_forced 0.

| Variant | Outcomes |
|---|---|
| case | tp 32 |
| deletion | tp 23 |
| distractor_other_business_case | tp 6 |
| distractor_other_business_deletion | tp 3 |
| distractor_other_business_exact | tp 4 |
| distractor_other_business_no_legal_form | tp 6 |
| distractor_other_business_punctuation | tp 6 |
| distractor_other_business_transposition | tp 2 |
| distractor_other_business_typo | tp 3 |
| distractor_sister_company_case | tp 1 |
| distractor_sister_company_exact | tp 2 |
| distractor_sister_company_no_legal_form | tp 3 |
| distractor_sister_company_punctuation | tp 4 |
| distractor_sister_company_transposition | tp 6 |
| distractor_sister_company_typo | tp 1 |
| duplicate_order | ambiguous_held 26 |
| exact | tp 37 |
| fee_deducted | fn 14 |
| hard_negative_amount | tn 34 |
| hard_negative_sister_company | tn 9 |
| negative_unrelated | tn 96 |
| no_legal_form | tp 35 |
| punctuation | tp 28 |
| transposition | tp 26 |
| typo | tp 32 |

Fuzzy candidates are review proposals only, never decisive. Labels come from the generator (synthetic ground truth), not from a human review of real data.
