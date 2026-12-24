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

## Suite versions and locked holdouts

The labelled suite is versioned. A version shares the generator and its data and differs only
in ground-truth labels; a corrected label set is a new version with its own lock and artifact
prefix, and a locked version is never edited or re-locked (`-lock` refuses an existing lock).

| Version | `-suite` / recipe | Lock (24 holdout cases) | Artifacts | Labels |
|---|---|---|---|---|
| `labelled/v2` (default) | `labelled` or `labelled-v2` / `just bench` | `benchmarks/labelled-v2-holdout.lock` (`sha256:a1e97222…094d1`) | `results/sfbench-labelled-v2-<split>-<time>` | `partial_feed`: every entity `SOURCE_GAP` (§8.3) |
| `labelled/v1` (historical) | `labelled-v1` / `just bench-v1` | `benchmarks/holdout.lock` (`sha256:1dde8045…36b1`, locked 2026-12-19) | `results/sfbench-<split>-<time>` | `partial_feed`: missing record `SOURCE_GAP`, agreeing records `MATCHED` |

v2 follows an owner decision of 2026-12-24 (`specs/006-reconciliation/decisions.md`,
D-006-17): with a known source incomplete, §8.3 yields `SOURCE_GAP` before any comparison, so
records of a partly read feed whose values agree are not `MATCHED`. Only the 7 `partial_feed`
cases (5 public, 2 holdout; 21 records) are relabelled; the other variants were reviewed against
§8.3 and keep their labels. The runner refuses to run a version whose generated holdout does not
match its lock.

## Results

`benchmarks/results/*.json|md` are **measured** artifacts (environment profile embedded).

Measured 2026-12-24, one engine build, pinned `golang:1.27` container (linux/amd64, 20 CPUs
visible):

| Suite | Exact category agreement | Holdout exact | `MATCHED` recall | Confirmed precision / recall | False `CONFIRMED` (baseline) | Artifact |
|---|---|---|---|---|---|---|
| `labelled/v2` | 100.0% (104/104) | 24/24 | 1.000 | 1.000 / 1.000 | 0 (20) | `results/sfbench-labelled-v2-all-20261224T181453Z` |
| `labelled/v1` | 93.3% (97/104; `pending_late_gap` 65.0%) | 22/24 | 0.930 | 1.000 / 1.000 | 0 (20) | `results/sfbench-all-20261224T181505Z` |

Both runs: cause 20/20, abstained 6/6, feasible recovery 8/8 `LAB_VERIFIED`, 0 false
`LAB_VERIFIED`, 0 live side effects. The v1 misses are exactly the 21 agreeing `partial_feed`
records, which the engine reports `SOURCE_GAP` since D-006-11.

Earlier labelled/v1 results committed on 2026-12-19 in the pinned `golang:1.27` container (linux/amd64; see the
`environment` block of the JSON artifact):

* holdout (24): 100% category agreement, 0 false CONFIRMED on incomplete/ambiguous/pending/
  unknown (baseline: 5), cause 5/5, abstain 1/1, recovery 2/2 LAB_VERIFIED, 0 false
  LAB_VERIFIED, 0 live side effects.
* public (80): same gates, baseline produced 15 false confirmed mismatches.

## sfops — persistence and recovery

`go run ./benchmarks/sfops` (or `just bench-ops`) measures SF-NFR-17 and SF-NFR-18 on one
machine: a worker that crashed right after renewing its job lease is replaced by a second
worker running the production job loop and reaper (lease TTL 30 s, reaper every 15 s), and
the time until the job has succeeded is recorded together with the number of handler runs
(an accepted effect must happen once). A scheduled backup of a synthetic reference dataset
is restored into an empty deployment and compared (documents, CAS objects, audit head,
audit chain). The RPO figure is a bound (backup interval plus measured backup duration), not
an end-to-end loss measurement.

Committed artifact `results/sfops-20261221T192838Z.*` (pinned `golang:1.27` container,
linux/amd64, file store and FS CAS): lease recovery 31.0–31.1 s in 3 trials (target 300 s),
one handler run each; backup 3.9 s and restore 1.9 s for 3000 documents, 3000 audit events
and 1000 × 4 KiB objects; restored state identical. The dataset is small (the file store
persists on every write, so generating a large dataset through it is slow); PostgreSQL, S3
and production-sized datasets have not been measured.

## Fresh bundle replay (SF-NFR-11)

`just bench-replay` (`go run ./benchmarks/sfbench -replay`) runs the same 104 cases and, for
every stored finding of an exportable category, records a finding-scoped export approval,
exports a signed bundle (tokenized identifiers, Parquet tables), and replays it offline
through a separate engine invocation that gets only the zip and the trusted public key. A
replay is certified when the bundle is valid and trusted, the finding is reproduced with
the same signature and category, the graph digest matches and the Parquet tables read back
to the JSONL bytes. Refused exports are reported by error code and are not counted as
replays.

Measured on 2026-12-21 in the pinned `golang:1.27` container
(`benchmarks/results/replay-all-20261221T201706Z.json`): 105 exportable findings, 105
exported, 105 certified fresh replays (100%; target >= 95%), across
`CONFIRMED_MISMATCH`, `AMBIGUOUS_IDENTITY`, `SOURCE_GAP`, `UNKNOWN_RULE`,
`EXPECTED_DIFFERENCE` and `PENDING_WINDOW`. The corpus is synthetic and shares the
generator of the suite above; it measures replay of bundles this deployment produced, not
replay on independent installations.

## Fuzzy candidate suite (SF-NFR-07)

`just bench-fuzzy` (`go run ./benchmarks/sfbench -suite fuzzy`) scores the bounded fuzzy review
candidates (SF-NFR-02) of a legacy payment system that shares no key with the ERP: blocked by
day, scored by payer name (Jaro-Winkler, weight 2) and amount (within 0.01, weight 1),
threshold 0.90, margin 0.05, at most 5 candidates. 10 cases (6 public, 4 holdout pinned by
`benchmarks/fuzzy-holdout.lock`), 1,122 labelled legacy records: hand-typed spelling variants
(case, typo, transposition, deletion, punctuation, dropped legal form), a same-amount
distractor from another line of business or a sister company, same customer with another
amount, a sister company's payment with no ERP order, a payment net of a bank fee (outside
the tolerance), duplicated orders (must be held as ambiguous) and unrelated payments.

Measured 2026-12-21 (`sfbench-fuzzy-all-20261221T195657Z`):

| Policy | Top-1 precision (95% CI) | Top-1 recall | Ambiguous held | Verdict (≥ 0.95) |
|---|---|---|---|---|
| threshold 0.90 (suite policy) | 0.9472 (0.9281–0.9615) | 0.9418 | 57/57 | MEASURED_MISSED |
| threshold 0.95 (sensitivity, `-fuzzy-threshold 0.95`) | 0.9521 (0.9335–0.9657) | 0.9305 | 57/57 | met on the point estimate; CI lower bound below 0.95 |

All false positives come from sister companies whose names differ only in the legal form
(35 proposals for a sister company's payment with no ERP order, 2 wrong top candidates); all
false negatives are fee-deducted payments outside the amount tolerance. The precision depends
on that mix, which is a choice of the generator, and labels are synthetic ground truth, not a
human review of real data. Fuzzy candidates are never decisive.

## Unseen-failure holdout (SF-NFR-08)

`just bench-unseen` (`go run ./benchmarks/sfbench -suite unseen`) runs 30 hand-authored cases
(`benchmarks/unseen/cases`) in ten failure families the generator does not produce: clock-skewed
duplicates, partial batch replay, Unicode identifiers, currency minor units, soft delete vs
tombstone, entity split/merge, DST cut-offs, truncated CDC transactions, mid-stream schema drift
and causal decoys. Labels include `NON_DEFINITIVE`, where the correct outcome is not to decide,
cause abstentions and a `knowable` flag. The corpus is pinned by `benchmarks/unseen-holdout.lock`,
which was committed before the first engine run. `just bench-unseen-check` validates the
fixtures without reconciling. Method, labels and the full analysis are in
[docs/bench/unseen-holdout.md](../docs/bench/unseen-holdout.md).

Measured 2026-12-22 (`results/sfbench-unseen-20261222T094354Z`): 15/30 cases fully correct,
53/85 entities correct, CONFIRMED_MISMATCH precision 0.615 and recall 0.533, **false definitive
8/49 verdicts (16.3%)**, 5/44 (11.4%) on the knowable subset. The naive
baseline gave 23/85 false verdicts. Cause: 3/5 abstained, 2 not investigated, 0 unsupported. Found
defects: U-04 and U-16 (MATCHED from a stale record while a newer record of the entity was
quarantined), and U-07 and U-08 (homoglyph and NFC/NFD keys confirmed as missing). U-11 (cents
declared as euros) follows the declared contract and is not knowable. Corpus v1 also carries
undeclared columns on some fixtures; their records were quarantined, so the clock-skew,
partial-replay and truncated-transaction families measured SOURCE_GAP, not their intended
mechanics. This is a lower score than on the generated holdout, as expected.

## Performance (sfperf: SF-NFR-01, SF-NFR-04, SF-NFR-16)

`benchmarks/sfperf` runs the real service, the `sf-engine` binary and the REST handler on
synthetic ERP ↔ warehouse data in a container limited to `SF_BENCH_CPUS` (default 8, the
SF-NFR-01 reference vCPU count; `SF_BENCH_MEMORY` optionally caps memory). Each artifact
(`benchmarks/results/nfr*.json|md`) records the method, raw numbers, CPUs visible and the
cgroup limit, CPU model, host memory, load average at start, Go/engine versions, images and
commit. The Docker host used on 2026-12-21: 20 logical CPUs (Intel Core Ultra 7 265KF),
15.6 GiB memory — **below the 32 GiB reference** — and shared with other builds (load average
recorded per run).

| Recipe | Requirement | Measured | Verdict |
|---|---|---|---|
| `just bench-scale 100000` | SF-NFR-01 scaling point | 17.4 s parse+match+compare (`nfr01-scale-100000-20261224T124711Z`; 30.4 s on 2026-12-21 before the memory work) | scaling point |
| `just bench-scale 500000` | SF-NFR-01 scaling point | 99.6 s (`nfr01-scale-500000-20261224T124948Z`; 150.9 s on 2026-12-21) | scaling point |
| `just bench-scale 1000000` (12 GiB container limit) | SF-NFR-01 | 173.6 s parse+match+compare, exact-match coverage 1.0000, 1,000/1,000 planted mismatches, peak RSS service + engine 7.3 GiB (`nfr01-scale-1000000-20261224T153549Z`; 197.2 s under higher host load, `…T125330Z`). On 2026-12-21, before the engine streamed entity by entity, the 1M reconciliation ran out of memory and wrote no artifact | **MEASURED_MET** on a host smaller than the 32 GiB reference |
| `just bench-latency` (100k lines per side, 30 × 100 pairs) | SF-NFR-04 (local profile) | p95 8,520 ms (`nfr04-latency-100000-20261221T203346Z`, load 14); p95 12,668 ms in an earlier run under heavy host load (load 286, `…T201805Z`) | met on the local profile under normal load, not robust under contention; team reference load not measured |
| same run | investigation latency (reported alongside) | p95 7,693 ms (8,922 ms under heavy load) | within 10 s |
| `just bench-api` (50 clients, 60 s) | SF-NFR-16 | p95 92.0 ms, p99 194.7 ms, 128,733 requests, 0 errors | MEASURED_MET (local node, file store) |

Scaling to 1M is roughly linear in time and memory (measured points from 100k to 1M on
2026-12-24). The 2026-12-21 projection of about 9 GiB service + 14 GiB engine at 1M is
superseded by the measured 7.3 GiB peak; the 32 GiB reference machine itself was not used.
Fixes made while measuring (before these artifacts): the file store journals object writes
instead of rewriting `objects.json` on every write (the store phase at 300k rows went from
47 s to 4 s, ingest became linear), and the engine pipeline no longer keeps copies of its
input events and views alive (engine peak at 300k rows from 7.2 GiB to 4.2 GiB).

The latency benchmark re-reconciles the whole ledger on every run, so latency grows with the
ledger (about 7 s of the 8.5 s p95 is the reconciliation of 2 × 100k lines); the connector poll
interval of a deployment adds to it and is not included.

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
* Holdout cases of the generated suite come from the same templates with different seeds, so
  they test generalisation over data, not over unseen failure *types*. The hand-authored
  unseen-failure holdout above covers new types. It was written by the project, not externally,
  so externally authored cases are still needed before claiming SF-NFR-08 in general.
* AI hints are not part of these numbers; throughput/scale benchmarks are separate (sfperf).
* sfperf runs share the Docker host with other work; the load average at the start of each run
  is in its artifact. SF-NFR-03 (team stream throughput on 3 nodes), SF-NFR-17 and SF-NFR-18 are
  not measured here.
