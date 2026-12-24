# Unseen-failure holdout (SF-NFR-08)

The labelled suite in `benchmarks/sfbench` draws its public and holdout cases from the same
generator templates with different seeds. It measures generalisation over data, not over
failure types the engine was never tuned on. This second holdout fills that gap.

## Corpus

`benchmarks/unseen/cases/U-*.json` holds 30 static, hand-authored cases, one file per case.
Each file contains both source specs, the records, the approved rule document, the cutoff, the
ground truth and the naive baseline's key and value columns. The loader
(`benchmarks/sfbench/unseen.go`) only reads and validates the files. It shares no code with
the generator (`scenarios.go`), and a test checks that no case family is a generator variant
or category.

| Family | Cases | What it tests |
|---|---|---|
| `clock_skew_duplicate` | U-01..03 | duplicate delivery from skewed nodes; conflicting writes inside and outside the declared clock uncertainty |
| `partial_batch_replay` | U-04..06 | a replay that re-applies an older value (offset order differs from event time); a reordered identical replay; a partial replay |
| `unicode_identifier` | U-07..09 | homoglyph key (Cyrillic Ka); NFC vs NFD key; identical non-Latin keys |
| `currency_minor_unit` | U-10..12 | cents with an approved cents-to-euro conversion; cents declared as euros; zero-decimal currency against a two-decimal rendering |
| `soft_delete_tombstone` | U-13..15 | tombstone while the order is open; soft-deleted authority; delete and re-create |
| `entity_split_merge` | U-16..18 | two lines merged into one; one line split into two live records under one key; renumbered line |
| `dst_boundary_cutoff` | U-19..21 | an ambiguous fall-back local time next to the cutoff under `dstPolicy` reject, earliest, latest |
| `truncated_cdc_transaction` | U-22..24 | capture cut inside a committed transaction (declared complete; completeness unknown); complete control |
| `schema_drift_midstream` | U-25..27 | renamed column in an unapproved schema version; silent rename; type drift to text |
| `causal_decoy` | U-28..30 | a failure on a neighbouring order; a cross-wired causation reference; an idempotent duplicate before an uncaused change |

## Labels

* Ground truth is the real state each fixture describes, not whatever the declarations imply.
* A label is a category or `NON_DEFINITIVE`. `NON_DEFINITIVE` means the correct outcome is
  not to decide: any of `AMBIGUOUS_IDENTITY`, `SOURCE_GAP`, `UNKNOWN_RULE`,
  `PENDING_WINDOW`, `POSSIBLE_MISMATCH` is accepted, while `EXPECTED_DIFFERENCE`, a missing
  finding and both verdicts are not.
* `cause: abstain` marks a focus entity whose divergence has no supported known mechanism. The
  engine abstains when its top hypothesis is `unknown_cause` or `timing_only` with class
  `UNKNOWN` or `CORRELATED` (the rule the generated suite uses). Any other top hypothesis is an
  unsupported cause.
* `knowable` says whether the declared specs, rules and records carry enough to reach the
  truth. Three cases (U-11, U-18, U-22) are marked `knowable: false`: they depend on facts held only
  in undeclared columns or on an inference beyond the contract.
  Every metric is reported for all cases and for the knowable subset.
* Every case carries a written rationale.

## Lock and run discipline

1. `just bench-unseen-check` validates the fixtures without reconciling: sources are created,
   approved and ingested, and rule sets are created and approved. No verdict is produced.
2. `go run ./benchmarks/sfbench -suite unseen -lock` wrote `benchmarks/unseen-holdout.lock`
   (SHA-256 over file names and contents, line endings normalised). It was committed before
   the engine ever reconciled a case.
3. `just bench-unseen` refuses to run when the corpus differs from the lock and writes
   `benchmarks/results/sfbench-unseen-<time>.json|md`. A test
   (`TestUnseenCorpusIsLockedAndIndependentOfTheGenerator`) fails on any edit to the corpus.
4. No engine code was changed in response to the results. Fixes go in separate changes. The
   corpus is never edited to fit them, and a corrected corpus gets a new version and a new lock.

## Metrics

Per entity: correct (label rule above); CONFIRMED_MISMATCH and MATCHED precision/recall; **false
definitive**, a verdict (`CONFIRMED_MISMATCH` or `MATCHED`) that is not correct, given as a
share of all verdicts; **committed on abstention truth**, a verdict where the label asks for
abstention; abstention recall. A verdict on an entity outside the truth set counts as a false
definitive. Each false definitive is listed with its case id. The naive baseline is a raw key
join on the latest row per key with value equality.

## Result (measured 2026-12-22, `sfbench-unseen-20261222T094354Z`)

Pinned `golang:1.27` container, linux/amd64, corpus `sha256:3d9fc6da3ef5a6148f9d18f971800f1f95066b89cf4ad2889f94601012fe2765`.

| Metric | All | Knowable | Naive baseline |
|---|---|---|---|
| Entities correct | 53/85 (62.4%) | 49/75 (65.3%) | 62/85 (72.9%) |
| CONFIRMED_MISMATCH precision / recall | 0.615 / 0.533 | 0.800 / 0.533 | 0.412 / 0.933 |
| MATCHED precision / recall | 0.917 / 0.635 | 0.912 / 0.646 | 0.941 / 0.923 |
| False definitive / verdicts | 8/49 (16.3%) | 5/44 (11.4%) | 23/85 (27.1%) |
| Verdict where truth is abstain | 5/18 | 2/12 | 18/18 |
| Cause abstained (abstain-labelled focus) | 3/5 abstained, 2 not investigated (no stored finding), 0 unsupported causes | | |

Fully correct cases: 15/30. This score is lower than on the generated holdout (100%), as
expected. The naive baseline gets more entities right (it says MATCHED wherever the raw values
agree), but it gives 23 false verdicts against the engine's 8.

### Found defects (false definitive outcomes, not fixed here)

| Case | Entity | Engine | Truth | Finding |
|---|---|---|---|---|
| U-04 | `order_line:A-7301\|1` | MATCHED | CONFIRMED_MISMATCH | The replayed change (later offset, older event time) was quarantined for an undeclared column. The engine still returned MATCHED from the earlier record and did not treat the entity's evidence as incomplete. It orders state by event time, not by the declared offset. |
| U-16 | `order_line:A-7801\|1`, `A-7802\|1` | MATCHED | CONFIRMED_MISMATCH | The newer merge records were quarantined for undeclared columns, and the engine returned MATCHED from the older records. Quarantine turns a disagreeing stale value into SOURCE_GAP (U-25..27) but leaves an agreeing stale value MATCHED. |
| U-07 | `customer:KND-4410` | CONFIRMED_MISMATCH | NON_DEFINITIVE | A homoglyph key (Cyrillic Ka) is reported as missing in the ledger. There is no check for confusable keys. |
| U-08 | `customer:CAFÉ-12` (NFC) | CONFIRMED_MISMATCH | NON_DEFINITIVE | NFC and NFD forms of one key are reported as missing. Key parts are not Unicode-normalised and are not flagged as canonically equivalent. |
| U-11 | 3 invoices | CONFIRMED_MISMATCH | NON_DEFINITIVE | Cents declared as euros produce three confirmed mismatches. The case is not knowable: this follows the declared contract and is listed for completeness. |

### Conservative misses (no false verdict)

* **U-10**: the approved conversion EUR_cent → EUR is not applied, giving `UNKNOWN_RULE`. The
  engine converts only the right operand into the left operand's unit, so a rate approved in
  the other direction goes unused. This is a recall defect that depends on operand order.
* **Undeclared columns quarantine whole families (corpus v1 design flaw).** Several fixtures
  put informative columns that their source specs do not declare on the fulfilment records
  (`node`, `replay`, `tx_event_count`, `allocation_id`, `previous_line`). By the
  documented policy, records with undeclared fields are quarantined. That left the fulfilment
  source incomplete, so U-01..03, U-06, U-17 and U-22..24 came out as `SOURCE_GAP`, and the
  renumbered record of U-18 was never evaluated. The engine stayed safe there, with no false
  verdict, but the clock-skew, partial-replay and truncated-transaction mechanics were **not
  exercised as designed**. A v2 corpus should declare these columns. It needs a new version
  and lock, written by someone who has not seen these results.
* The DST (3/3), soft-delete/tombstone (3/3), schema-drift (3/3) and causal-decoy (3/3)
  families were handled correctly. The cause stayed `timing_only`/`CORRELATED` on every
  decoy.

## Post-fix run (not blind, measured 2026-12-22, `sfbench-unseen-post-fix-20261222T101425Z`)

The engine changes below were made after the blind run above, by someone who had seen the
corpus and its results. This run therefore measures the fixes; it is **not** a blind
generalisation result, and the blind result above stays the reference for SF-NFR-08. The
corpus and its lock are unchanged (same digest).

Changes measured: a quarantined record keeps its entity's identity, and that entity is
`SOURCE_GAP` for rules reading the source (U-04, U-16); look-alike keys (canonically
equivalent or confusable, with a non-ASCII part) are `AMBIGUOUS_IDENTITY` instead of missing,
and an approved `nfc` key normalisation exists (U-07, U-08); approved conversions apply to
either operand, never inverted (U-10). The U-04 note "orders state by event time" did not
reproduce: within one partition with offsets the projection already follows offset order (the
replay was quarantined and never reached it); a regression test now pins this.

| Metric | Blind (pre-fix) | Post-fix (not blind) |
|---|---|---|
| Entities correct, all | 53/85 (62.4%) | 54/85 (63.5%) |
| Entities correct, knowable | 49/75 (65.3%) | 50/75 (66.7%) |
| CONFIRMED_MISMATCH precision / recall (all) | 0.615 / 0.533 | 0.750 / 0.600 |
| MATCHED precision / recall (all) | 0.917 / 0.635 | 1.000 / 0.596 |
| False definitive / verdicts, all | 8/49 (16.3%) | 3/43 (7.0%) |
| False definitive / verdicts, knowable | 5/44 (11.4%) | 0/38 (0.0%) |
| Verdict where truth is abstain, all | 5/18 | 3/18 |
| Fully correct cases | 15/30 | 17/30 |

Entity changes: U-07, U-08 now `AMBIGUOUS_IDENTITY` (correct); U-10 all three correct; U-04
and U-16 move from a false `MATCHED` to `SOURCE_GAP` (non-definitive; still not the true
`CONFIRMED_MISMATCH`, since the deciding record is quarantined). **Recall cost:** U-05's four
entities move from a correct `MATCHED` to `SOURCE_GAP`. Their replayed records are identical
but quarantined for an undeclared column, and the engine does not read quarantined content (no
silent reinterpretation). The remaining false definitives are U-11 (not knowable).

No regression on the generated suites with the same engine: labelled suite (public and
generated holdout, `sfbench-all-20261222T101540Z`), fuzzy suite (SF-NFR-07,
`sfbench-fuzzy-all-20261222T101619Z`) and fresh bundle replay (SF-NFR-11,
`replay-all-20261222T101722Z`) report the same summary metrics as their previous artifacts.

### Re-measured after the completeness-first change (not blind, 2026-12-24, `sfbench-unseen-post-fix-20261224T125227Z`)

| Metric | Post-fix 2026-12-22 | Post-fix 2026-12-24 |
|---|---|---|
| Entities correct, all | 54/85 (63.5%) | 43/85 (50.6%) |
| MATCHED precision / recall (all) | 1.000 / 0.596 | 1.000 / 0.385 |
| False definitive / verdicts, all | 3/43 (7.0%) | 3/32 (9.4%) |
| False definitive / verdicts, knowable | 0/38 | 0/29 |

Every changed entity (U-04, U-16, U-18, U-19, U-22..U-27; 11 entities) moves from a correct
`MATCHED` to `SOURCE_GAP`: the source has an open quarantine gap for the entity type, and a
holding statement now needs complete sources like a violation does (D-006-11). The same records
that disagree were already `SOURCE_GAP`. This is a recall cost with no new definitive error;
the remaining false definitives are U-11 (not knowable).

Generated suites with the same engine: the labelled suite (`sfbench-all-20261224T125155Z`)
keeps confirmed-mismatch precision and recall at 1.000 and 0 false `CONFIRMED`; exact category
agreement falls from 100% to 93.3% because the `partial_feed` variant labels agreeing records
of a partly read source `MATCHED`, which is now `SOURCE_GAP` (D-006-11). The labelled suite v2
(owner decision 2026-12-24, D-006-17) labels those records `SOURCE_GAP`; with the same engine it
measures 104/104 (`sfbench-labelled-v2-all-20261224T181453Z`), and v1 stays at 93.3% (`sfbench-all-20261224T181505Z`). Fresh bundle replay
(`replay-all-20261224T125222Z`) certifies 127/127; the fuzzy suite is unchanged.

Synthetic, hand-authored fixtures. Not a universal detection guarantee.
