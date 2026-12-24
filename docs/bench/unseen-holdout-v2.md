# Unseen-failure holdout, version 2 (SF-NFR-08)

Version 1 of the unseen-failure holdout (`benchmarks/unseen/cases`, see
[unseen-holdout.md](unseen-holdout.md)) has fixtures with columns that their own source specs do
not declare, so many cases reached quarantine instead of the mechanic they were written for.
Version 1 stays locked and unchanged. Version 2 is a new corpus with its own lock, written so
that every fixture is valid against its declared source spec.

## Corpus

`benchmarks/unseen-v2/cases/V-*.json` holds 39 static, hand-authored cases in 11 families,
one file per case, in the version 1 case format plus two optional fields:

- `crosswalk`: crosswalk revisions applied in order after the rule set is approved (merge,
  split and re-key histories with validity windows);
- `intendedInputAnomalies`: the ingest anomalies (`quarantine`, `gap`) that are the case's
  mechanic.

The sources use the `jsonl-v1`, `kafka-v1` and `debezium-postgres-v1` adapters (stream
and CDC adapters read their fixture file). No family is a generator variant or category, and
the domains (payments, invoices, accounts, stock, customers, prices, profiles, parcels,
devices, stays, subscriptions, weights, customs, payroll, loyalty points) avoid the
generator's order and reservation templates.

| Family | Cases | What it tests |
|---|---|---|
| `clock_skewed_duplicates` | V-01..V-03 | settlements relayed twice by nodes with skewed clocks; conflicting writes inside the declared clock uncertainty; a short settlement next to skewed copies (cause must abstain) |
| `partial_replay_reordered` | V-04..V-06 | a replayed segment with reordered keys and original event ids; a replay that re-delivers an older revision; a re-publication under fresh event ids (not knowable) |
| `truncated_cdc_transaction` | V-07..V-09 | a Debezium transfer with a lost offset; a transaction missing one change (total_order gap) at contiguous offsets; a complete control |
| `late_across_cutoff` | V-10..V-13 | changes dated after the cutoff; a change within the clock uncertainty of the cutoff; items observed only after the cutoff; back-dated and post-dated corrections |
| `crosswalk_split_merge` | V-14..V-17 | a merge that retires a customer; the same history at a cutoff before the merge; a split that moves an account; a re-keyed account whose new mapping is only a candidate |
| `approved_fx_scale` | V-18..V-20 | EUR against USD with an approved rate and scale; an expired approved rate with only a draft current rate; cents against euros with an approved scale conversion |
| `null_missing_default` | V-21..V-23 | absent field and JSON null against a value; a declared null token; an explicit default in the rule |
| `redelivery_metadata_only` | V-24..V-26 | redelivery with only the trace id changed; with an attempt counter changed; the same event id with a different status |
| `offset_out_of_order` | V-27..V-29 | out-of-order offsets with timestamps that disagree inside the uncertainty; a key moved across partitions; one offset delivered twice with different content |
| `mixed_timezones` | V-30..V-33 | explicit offsets against Z; naive local times in the declared zone; an ambiguous fall-back time under dstPolicy reject and earliest |
| `insufficient_evidence` | V-34..V-39 | unknown completeness; a draft authority; kg against lb without a conversion; a never-populated field; two confirmed differences whose cause must stay unknown |

Six cases declare an ingest anomaly as their mechanic: V-07 and V-27 (`gap`: a lost offset; an
out-of-order arrival), and V-25, V-26, V-29 and V-32 (`quarantine`: a redelivery whose content
changed, an event id redelivered with another status, one offset with two contents, an
ambiguous local time under `dstPolicy: reject`). Every other case ingests without quarantine
or gaps.

## Labels

The label rules are those of version 1 (real state, `NON_DEFINITIVE` = any non-verdict,
`cause: abstain`, `knowable`, written rationale). Ground truth was derived from the
technical specification and the rules and sources guides (sections 7, 8.1-8.4, SF-T-08, -09,
-11, -13, -19, -20), never from engine output. 28 of the 92 labelled entities are
`NON_DEFINITIVE`. Eleven cases have no definitive label at all or a cause that must abstain
(V-03, V-12, V-19, V-29, V-32, V-34..V-39). One case (V-06, two entities) is
`knowable: false`: a replay re-published under new event ids, which the inputs cannot prove
to be a replay.

## Lock and run discipline

1. `just bench-unseen-v2-check` registers, approves and ingests both sources, creates and
   approves the rule set and applies the crosswalk revisions, without reconciling. It fails a
   case whose ingest quarantines records or records gaps that the case does not declare, or that
   does not produce a declared anomaly. All 39 cases passed before the lock.
2. `go run ./benchmarks/sfbench -suite unseen-v2 -lock` wrote
   `benchmarks/unseen-v2-holdout.lock` (`sha256:680e305d...a529`). It refuses to overwrite an
   existing lock. Corpus and lock were committed before the engine reconciled any case.
3. `just bench-unseen-v2` refuses to run on a corpus that differs from the lock and writes
   `benchmarks/results/sfbench-unseen-v2-<time>.json|md`. The test
   `TestUnseenV2CorpusIsLockedAndCoversAbstention` fails on any edit to the corpus.
4. The run below is the first and only one on this corpus. No engine code was changed. Fixes go
   in separate changes; the corpus is never edited to fit them, and any re-run after a fix must
   be labelled (`-label`) as not blind.

## Result (measured 2026-12-24, `sfbench-unseen-v2-20261224T122509Z`, blind)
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

#### Per family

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

#### False definitive outcomes (found defects)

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

### Reading the found defects

Each row is a definitive verdict that contradicts the label. They are reported, not fixed here.

| Case | Entity | What the engine did | Why the label differs |
|---|---|---|---|
| V-02 | PAY-2001 | CONFIRMED_MISMATCH | two writes from different nodes 1.2 s apart, inside the declared 2 s clock uncertainty, no offsets: the order, and so the PSP state, is not observable |
| V-06 | INV-8 | CONFIRMED_MISMATCH | not knowable: the re-published revision has a new event id, an earlier event time and a later offset; the label is the described real state |
| V-07 | ACC-1 | MATCHED | the lost offset 4 comes after ACC-1's last captured change, so ACC-1 may have changed again; the gap was recorded but not applied to ACC-1 |
| V-08 | ACC-11, ACC-12 | MATCHED, CONFIRMED_MISMATCH | the Debezium transaction blocks jump from total_order 1 to 3 at contiguous offsets; the missing change is not treated as a gap |
| V-13 | SKU-G | CONFIRMED_MISMATCH | a correction with the later event time (17:30) is written before the 17:00 row in the file; the engine kept the row that comes later in the file. The label takes event time as the order of a file source without offsets |
| V-28 | DEV-5 | CONFIRMED_MISMATCH | the key appears in two partitions 0.5 s apart within the 2 s uncertainty; offsets of different partitions are not comparable |
| V-34 | SUB-1 | MATCHED | the comparison source declares `completeness: unknown`; a match was still reported for a record present in both |

Conservative misses (no false verdict): V-25 (SHP-3 and SHP-4 are `SOURCE_GAP`: the redelivered
copy with a changed attempt counter was quarantined, and the type-scoped gap blocks both
entities, including the confirmed difference on SHP-4).

Unexpected findings (not in the truth set, all non-verdicts): V-14 and V-17 report
`AMBIGUOUS_IDENTITY` for the retired or re-mapped accounts that no crosswalk entry resolves at
the cutoff.

## Post-fix run (not blind, measured 2026-12-24, `sfbench-unseen-v2-post-fix-20261224T125256Z`)

The engine was changed after the blind run, with its own synthetic regression tests and
without editing the locked corpus. This run is therefore **not blind**.

| Metric | Blind | Post-fix (not blind) |
|---|---|---|
| Entities correct, all | 82/92 (89.1%) | 88/92 (95.7%) |
| Entities correct, knowable | 81/90 (90.0%) | 87/90 (96.7%) |
| CONFIRMED_MISMATCH precision / recall (all) | 0.762 / 0.941 | 0.941 / 0.941 |
| MATCHED precision / recall (all) | 0.936 / 0.936 | 1.000 / 0.936 |
| False definitive / verdicts, all | 8/68 (11.8%) | 1/61 (1.6%) |
| False definitive / verdicts, knowable | 7/66 (10.6%) | 0/59 (0.0%) |
| Verdict where truth is abstain, all | 6/28 | 0/28 |
| Fully correct cases | 31/39 | 36/39 |

- V-02, V-28: changes ordered only by time whose clock-uncertainty intervals overlap leave the
  fields they disagree on unknown: `SOURCE_GAP`.
- V-07, V-34: completeness is decided before a holding statement; an offset gap blocks the
  entities whose last change precedes it (and only those).
- V-08: a Debezium `total_order` jump inside a transaction is a gap.
- V-13: file rows are ordered by event time, not row number.
- V-27 (correct before only because of the completeness defect): offsets delivered out of order
  within a read are no longer recorded as gaps.
- The one remaining false definitive is V-06 (labelled not knowable): the engine keeps the
  declared offset order in one partition, as §8.1 orders by explicit offset before time.

## Limits

Synthetic, hand-authored fixtures written in-project by the maintainers, not by an independent
party. One run; per-family counts are small (3-6 cases). The labels in V-02, V-07, V-08, V-13 and
V-28 rest on ordering and completeness readings of the specification that the rationale in
each case states; a reviewer may disagree with a reading without that changing the measured
engine output.
