# Known limits

This page states what has **not** been built, measured or tested, and where a measured
result falls short of its target. The status of every requirement is in
[`specs/revision-manifest.json`](../../specs/revision-manifest.json). Items marked
*mitigated* are partly addressed but not closed; items marked *open* are not addressed yet.
Nothing is `accepted`: acceptance needs an independent reviewer (SD-08).

## Measured results that do not meet the target as specified

Artifacts are in [benchmarks/results](../../benchmarks/results). Each artifact records the
machine it ran on; the reference machines and clusters of the specification were not used.

| Target | Requirement | Measured | Status |
|---|---|---|---|
| Zero false definitive verdicts on a curated ambiguous/negative suite | SF-NFR-06 | generated suite v2: 104/104 exact, 0 false `CONFIRMED`, 0 false `LAB_VERIFIED` (`sfbench-labelled-v2-all-20261224T181453Z`); hand-authored unseen holdouts after their fixes (not blind): v1 3/32 false definitive, all on U-11 (`sfbench-unseen-post-fix-20261224T125227Z`), v2 1/61 on V-06 (`sfbench-unseen-v2-post-fix-20261224T125256Z`); both cases are labelled not knowable from their inputs | *open*: needs U-11 and V-06 resolved or an owner decision that puts not-knowable cases out of scope |
| 5k events/s for 15 min on 3 nodes | SF-NFR-03 | 5002.8 accepted events/s for 905 s, bounded backlog, no loss (`nfr03-stream-20261221T204504Z.json`) | *mitigated*: single-Docker-host simulation (3 worker containers on one host), not a 3-node cluster |
| p95 ≤ 10 s event-to-classification at reference load | SF-NFR-04 | p95 8.5 s, p99 11.0 s on one local node with 100k background lines per side | *mitigated*: not measured at the team reference load |
| backup RPO ≤ 15 min / RTO ≤ 2 h | SF-NFR-18 | PostgreSQL + S3 CAS + S3 backup bucket, PASS at 5, 10 and 25 % of the declared reference dataset (25 %: backup 11.3 s, restore 81.2 s, RPO bound 611 s; `nfr18-backup-pg-s3-20261224T122734Z`); at full size RPO 652 s and RTO 425 s are **extrapolated** | *mitigated*: full size not measured; the restore holds the metadata snapshot in memory (about 8 GiB peak heap extrapolated at full size); one Docker host |

Met on the measured setup: SF-NFR-01 at 1M rows per side, 173.6 s parse + exact match + compare
(target 600 s) on a host smaller than the reference (8 CPUs, 12 GiB container limit;
`nfr01-scale-1000000-20261224T153549Z`), SF-NFR-19 coverage (critical set 92.84 %, Go 93.29 %,
Rust 91.85 %, web 99.44 %, Python 87.30 %; `coverage-20261224.json`), SF-NFR-07 fuzzy top-1 precision 1.0000 on the locked holdout
(95 % CI 0.9854–1.0000; synthetic labels, and fee-deducted payments are deliberately not
proposed, so top-1 recall is 0.949), SF-NFR-11 fresh replay 127/127 (target ≥ 95 %; `replay-all-20261224T153115Z`), SF-NFR-16 API
p95 92 ms at 50 clients (target 500 ms; one local node, file store, load generator on the
same machine) and SF-NFR-17 lease recovery 31.1 s (target 300 s; on a multi-node kind cluster all
jobs finished 99 s after a core node was killed, `helm-multinode-20261224T123232Z`).

## What the benchmark does and does not show

`benchmarks/sfbench` has 104 labelled synthetic cases (80 public, 24 holdout locked by
digest). The current label set is suite v2 (`benchmarks/labelled-v2-holdout.lock`), where every
record of a partly read feed is `SOURCE_GAP` (§8.3, D-006-17); the original v1 and its lock stay
runnable as historical evidence (`just bench-v1`). That holdout comes from the same generator templates with other seeds, so it tests
generalisation across data, not across unseen fault types. Real customer systems have not
been used, and must not be used, as fixtures. The fuzzy and replay suites reuse the same
generator; their labels are synthetic ground truth, not a human review of real data.

A second, **unseen-failure holdout** ([method](../bench/unseen-holdout.md)) has 30
hand-authored cases in 10 failure families the generator does not produce, locked
(`benchmarks/unseen-holdout.lock`) before the engine first ran on it:

| Run | False definitive verdicts | Knowable subset | Entities correct | Artifact |
|---|---|---|---|---|
| v1 blind (before fixes) | 8/49 (16.3 %) | 5/44 | 53/85 (62.4 %) | `sfbench-unseen-20261222T094354Z` |
| v1 after the 2026-12-22 fixes (**not blind**) | 3/43 (all on U-11, not knowable) | 0/38 | 54/85 (63.5 %) | `sfbench-unseen-post-fix-20261222T101425Z` |
| v1 after the completeness-first change (**not blind**) | 3/32 (all on U-11) | 0/29 | 43/85 (50.6 %; naive key join 62/85) | `sfbench-unseen-post-fix-20261224T125227Z` |
| v2 blind (39 cases, 11 families) | 8/68 (11.8 %) | 7/66 | 82/92 | `sfbench-unseen-v2-20261224T122509Z` |
| v2 after its fixes (**not blind**) | 1/61 (V-06, not knowable) | 0/59 | 88/92 (95.7 %) | `sfbench-unseen-v2-post-fix-20261224T125256Z` |

The latest v1 run is more conservative than the earlier one: eleven entities that were
correctly `MATCHED` are now `SOURCE_GAP`, because a holding statement now needs complete
sources (D-006-11). It abstains more and is less often right than the naive key join, but
makes no new definitive error. A second corpus (v2, [method](../bench/unseen-holdout-v2.md))
was written and locked before its first run.

Limits of this evidence: the corpus was written in the project, not by an outside party, and
the post-fix runs are not blind. Some fixtures carry columns their source specs do not declare,
so the clock-skew, partial-replay and truncated-transaction families mostly measured the
quarantine policy rather than their own mechanics; fixing that needs a new corpus version
written by someone who has not seen these results.

With the current engine, labelled suite v2 agrees on 104/104 cases (`sfbench-labelled-v2-all-20261224T181453Z`); suite v1 agrees
on 97/104 (`sfbench-all-20261224T181505Z`) only because its `partial_feed` labels say `MATCHED` where the engine reports
`SOURCE_GAP` (D-006-11, D-006-17). Confirmed-mismatch precision and recall are 1.000 with 0 false
`CONFIRMED` on both.

The artifacts also report
20 findings outside the truth set (`AMBIGUOUS_IDENTITY` on `unresolved:*` records). They are
not verdicts, so they do not count as false positives; a verdict outside the truth set would.

## Reconciliation semantics

- **Default knowledge time is the job start** (by design, [ADR-0004](../adr/0004-knowledge-time-cutoffs.md)):
  a run uses everything recorded when it starts. A strict historical re-run must set
  `known_at` (CLI `--known-at`). `investigate` uses the knowledge time "now", not the
  reconciliation's `known_at`.
- **Unresolved identity is scoped per (entity type, source)** (*mitigated*, conservative):
  one unmatched or ambiguous record makes every missing record of that type in that source
  `AMBIGUOUS_IDENTITY` for the run. This errs towards fewer confirmed results.
- **Retention horizon per entity type, not per key** (*mitigated*, conservative): one purged
  entity makes cutoffs before its horizon a gap for the whole entity type of that source.
  Pruning works per source key, so with a crosswalk that maps several keys of one source to
  one entity, the kept history may not be contiguous.
- **Streaming reconciliation is not incremental per entity** (SF-FR-18, *open*): each
  reconciliation is a job that re-evaluates the source ledgers up to its cutoff; ingest does not
  recompute only the affected entities. Late events still revise versioned findings, and
  checkpoints and retries are bounded. SF-FR-18 is `implemented`, not `verified`.
- **Snapshot membership history is not kept**: with `known_at` before the latest snapshot,
  rows missing from it are unknown, not absent.
- **Quarantined records block the entity** (conservative): an entity with an open
  quarantined record whose key can be read is `SOURCE_GAP` for every rule reading that
  source, even when an older value agrees. So identical replays quarantined for an
  undeclared column now give `SOURCE_GAP` instead of `MATCHED` (unseen case U-05). A
  record whose key cannot be read leaves only the source-level gap, and the identity expires
  with the quarantine record (raw retention, 7 days by default).
- **Look-alike keys**: canonically equivalent (NFC/NFD) or confusable keys with a non-ASCII
  character are reported as `AMBIGUOUS_IDENTITY`, not merged; merging needs the approved
  `nfc` key normalisation. ASCII look-alikes (O/0) are not flagged, and ids assigned by a
  crosswalk are not checked.
- **Reverse unit conversion**: an approved rate converts either operand but is never
  inverted; with a non-zero tolerance or a scale, converting the left operand gives
  `UNKNOWN_RULE` because the tolerance is stated in the left operand's unit.

## Sources and ingest

- **Opaque REST delta tokens** are sent back only when the source declares `spec.delta`
  (query parameter or header); an undeclared token is recorded but not used.
- **Kafka** runs against a single-node Redpanda broker in CI (`team-profile`); **RabbitMQ**
  (mirror queue) and **Debezium** (PostgreSQL connector) run against throwaway live containers
  in the CI job `stream-live`, green on `main` in the last four runs and a required check.
  The Debezium MySQL envelope is tested with fixtures only, and **OTLP** reads JSON export files
  only (the specification asks for trace import, not a receiver).
  The status of each adapter is in [adapters/](../../adapters). Transactional topics whose tail is a control marker can stay
  `partial` until a newer record arrives.
- **Unsupported secret references** are not rewritten automatically. `doctor` lists refs
  outside the project's `SF_SECRET_<PROJECT>__*` prefix and missing `file://` secrets, but
  not env variables that are unset.
- **Env secrets per project** can be named only after the project exists, and the server
  reads its environment at start: adding one means restarting `api`, `worker` and
  `connector`. `file://` secrets avoid the restart.

## Investigation and recovery

- **Lab fixtures** are in-memory models (`compose-demo@1`, `shipping-demo@1`), not deployed
  ERP or warehouse services. Other systems need their own lab adapters or lab-adapter
  plugins. The second profile is deployed by Compose, not by the Helm chart.
- **`EXPERIMENT_SUPPORTED`** holds only for the lab profile and fixture version of the
  experiment; a fixture that does not model the case reproduces nothing. No benchmark case
  measures experiment precision.
- **Plans and approvals expire after 24 hours**, and plan inputs expire with the project's
  `sanitized_days`; after that, rehearsal and verification are `INCONCLUSIVE`.

## Bundles and export

- `MATCHED` and `INFRA_ERROR` findings cannot be exported (by design: no case, or no
  evidence of the data).
- **Restricted values** (fail closed): a finding about a `pii`/`secret` field, or a
  `pii`/`secret` field that is also an identifier, refuses the export instead of tokenizing
  it. Short or numeric restricted values can still match inside generated ids other than
  ledger positions (for example webhook or Debezium digests) and refuse an export.
- A bundle exported by an earlier engine can replay with `graph_digest_match: false` after
  the evidence-graph contract changed; the manifest's engine version does not say why.

## Surfaces

- **Schedule alerts are pull-based only** (by design, ADR-0003): `alert_webhook` is refused
  with `UNSUPPORTED`; results are read from the alerts list, the SSE stream or the
  `sf_schedule_alerts_total` metric.
- **Plugins**: transform and lab-adapter plugins run in a WebAssembly sandbox. Connector
  plugins are refused (source adapters are built in). Sandbox overhead under load is not
  measured.
- **Cross-surface parity**, the keyboard e2e and the live SQL, PostgreSQL and team-profile
  tests run in their own CI jobs (`parity`, `web-e2e`, `sql-live`, `postgres`,
  `team-profile`), not in `just test`.

## Operations

- **Audit chain** (*mitigated*): the chain head is signed with the deployment key at an
  interval (`SF_AUDIT_ANCHOR_INTERVAL`, default 15 min), at shutdown, before backups and
  after a restore ([ADR-0005](../adr/0005-keyed-audit-chain.md)). Events written after the
  newest anchor are protected by hash links only; someone who can also delete anchors moves
  detection back to the newest remaining one; there is no external anchor store.
- **Local file store** is single-process: the CLI cannot run while another process (other
  than the per-request local MCP server) holds the data directory.
- **Deployment**: the Helm chart is installed with `helm test` on a single-node kind cluster
  (`helm-kind`) and on a multi-node kind cluster with Calico (`helm-multinode`), both required
  checks, which checks pod placement on core and lab nodes, enforcement of the lab
  NetworkPolicy (26 probes), lab-worker secret scope and recovery from a killed node
  (`benchmarks/results/helm-multinode-20261224T123232Z.json`). All kind nodes share one Docker
  host; the chart has not run on a production cluster.
  Kafka and ClickHouse are tested against local single-node containers, not production
  clusters.
- **Clean install** (SF-NFR-22): the README Compose team install runs from a fresh checkout in
  CI (`compose-clean-install`), and the maintainers recorded a fresh-clone install
  (`benchmarks/results/clean-install-20261221.json`); no independent person has installed it
  yet.
- **Windows**: the CLI and engine are built natively in the CI job `cli-windows`, which runs
  the whole Go test suite (`cmd`, `internal`, `benchmarks`, `examples`, `tests`) and the S1
  smoke test on Windows. Tests that need Docker services (live SQL, PostgreSQL, streams) run on
  Linux only.
- **Review on `main`**: branch protection requires the CI checks, forbids force-push and
  deletion and requires resolved conversations, but requires no approving review while there
  is a single maintainer and is not enforced for administrators (SD-06, SD-08).

## Stack deviations from the specification (ADR-0002)

Both deviations are accepted by the owner on 2026-12-24, recorded on the owner's written
instruction of 2026-12-24 ([decision record](../../specs/001-governance/decisions.md)); the
specification text in section 6 is not edited.

- **Orchestration** (*accepted deviation*): jobs run on a PostgreSQL/file-backed queue
  with leases, worker pools and quotas. Temporal is not used
  ([RFC 0001](../rfcs/0001-lease-queue-instead-of-temporal.md), accepted).
- **Analytics** (*accepted deviation*): reconciliation runs in the Rust engine over JSON
  lines. DuckDB and Apache Arrow are not used; Parquet is used only for bundle tables, and
  ClickHouse is an optional derived index, never the source of truth.

## Supply chain and release

- **Licence exceptions** (*open*, owner decision): three dependencies pass the licence
  policy only through reviewed exceptions in `scripts/license/allowlist.toml`:
  `segmentio/asm` (MIT-0, not classified by the scanner), `@img/sharp` (LGPL-3.0 libvips,
  build-time only, not shipped) and `caniuse-lite` (CC-BY-4.0 build-time data).
- **No signed release** (SF-FR-40, SD-11): the tag-triggered release workflow
  (`.github/workflows/release.yml`, [release guide](release.md)) has never run: no tag has been
  pushed. The workflow file passes actionlint. Tagging and publishing are for the owner.

## Specification and process

- **Master specification, constitution and support matrix**: approved by the owner; recorded
  on the owner's written instruction of 2026-12-24 ([decision record](../../specs/001-governance/decisions.md)).
  There is no signature, and the approval was recorded after implementation, so SD-01 is
  `implemented`, not `verified`. The specification file keeps its `1.0-draft` edition line
  because it is kept byte for byte.
- **Acceptance** (SD-08, SD-09): no requirement is `accepted`; that needs an independent
  reviewer, and `just spec-release-check` fails until every mandatory ID is accepted. Two
  independent AI-assisted audits are recorded as review evidence
  ([record](../reviews/2026-12-24-independent-ai-audits.md)); they are not acceptance.
- **Test-first gate** (SD-05): the red/green step covers Go fixes only; Rust, Python and web
  fixes get the static rules (tests changed, requirement ID named). The runner has no engine or
  services, so only the failing base half is its own evidence; the CI jobs show the head green.
- **RFCs** (SD-10): RFC 0001 is accepted (owner, 2026-12-24); it documents a decision that was
  already implemented, so for it the RFC did not precede the implementation.
