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
| 1M rows per side in ≤ 10 min on 8 vCPU / 32 GiB | SF-NFR-01 | 100k and 500k rows per side (500k: 150.9 s parse + exact match + compare, exact coverage 1.0) on 8 CPUs / 15.6 GiB; the 1M run ran out of memory on that host | *open*: missed on this host, not run on the 32 GiB reference machine |
| 5k events/s for 15 min on 3 nodes | SF-NFR-03 | 5002.8 accepted events/s for 905 s, bounded backlog, no loss (`nfr03-stream-20261221T204504Z.json`) | *mitigated*: single-Docker-host simulation (3 worker containers on one host), not a 3-node cluster |
| p95 ≤ 10 s event-to-classification at reference load | SF-NFR-04 | p95 8.5 s, p99 11.0 s on one local node with 100k background lines per side | *mitigated*: not measured at the team reference load |
| backup RPO ≤ 15 min / RTO ≤ 2 h | SF-NFR-18 | backup 3.9 s, restore 1.9 s, RPO bound 604 s on 3000 documents and 1000 CAS objects (file store) | *mitigated*: small dataset only; PostgreSQL, S3 and reference-size data not measured |
| ≥ 85 % coverage on critical engine parts | SF-NFR-19 | critical set 90.5 %, Rust 91.3 %, web 99.3 %, Python 87.0 %, **Go overall 71.0 %** (`coverage-20261221.json`) | *open*: met only if the critical-set mapping in `scripts/coverage/summarize.py` is accepted as the scope |

Met on the measured setup: SF-NFR-07 fuzzy top-1 precision 1.0000 on the locked holdout
(95 % CI 0.9854–1.0000; synthetic labels, and fee-deducted payments are deliberately not
proposed, so top-1 recall is 0.949), SF-NFR-11 fresh replay 105/105 (target ≥ 95 %), SF-NFR-16 API
p95 92 ms at 50 clients (target 500 ms; one local node, file store, load generator on the
same machine) and SF-NFR-17 lease recovery 31.1 s (target 300 s).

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

| Run | False definitive verdicts | Knowable subset | Artifact |
|---|---|---|---|
| Blind (before fixes) | 8/49 (16.3 %) | 5/44 | `sfbench-unseen-20261222T094354Z` |
| After fixing the defects it found (**not blind**) | 3/43 (all on U-11, not knowable) | 0/38 | `sfbench-unseen-post-fix-20261222T101425Z` |

Limits of this evidence: the corpus was written in the project, not by an outside party, and
the post-fix run is not blind. Some fixtures carry columns their source specs do not declare,
so the clock-skew, partial-replay and truncated-transaction families mostly measured the
quarantine policy rather than their own mechanics; fixing that needs a new corpus version
written by someone who has not seen these results.

The committed artifact (`benchmarks/results/sfbench-all-20261219T112024Z.*`) also reports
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

- **Opaque REST delta tokens** are recorded but not followed; only OData v4 delta links and
  REST `deltaLink`/`delta_link` URLs are.
- **Kafka** runs against a single-node Redpanda broker in CI; **RabbitMQ and Debezium** are
  tested with fixtures only, and **OTLP** reads JSON export files only (no OTLP receiver).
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
  in CI (`helm-kind`); it has not run on a multi-node or production cluster, and the job does not
  test that the lab NetworkPolicy is enforced.
  Kafka and ClickHouse are tested against local single-node containers, not production
  clusters.
- **Clean install** (SF-NFR-22): the README Compose team install runs from a fresh checkout in
  CI (`compose-clean-install`), and the maintainers recorded a fresh-clone install
  (`benchmarks/results/clean-install-20261221.json`); no independent person has installed it
  yet.
- **Windows**: the CLI and engine are built and smoke-tested natively in the CI job
  `cli-windows` (locally only under Wine). The `internal/service` tests are not
  Windows-clean (their helpers leave the store open, so temporary-folder cleanup fails) and
  are left out of that job.
- **Review on `main`**: branch protection requires the CI checks, forbids force-push and
  deletion and requires resolved conversations, but requires no approving review while there
  is a single maintainer and is not enforced for administrators (SD-06, SD-08).

## Stack deviations from the specification (ADR-0002)

- **Orchestration** (*open*, owner decision): jobs run on a PostgreSQL/file-backed queue
  with leases, worker pools and quotas. Temporal is not used;
  [RFC 0001](../rfcs/0001-lease-queue-instead-of-temporal.md) proposes keeping it and awaits
  the owner's decision.
- **Analytics** (*open*, owner decision): reconciliation runs in the Rust engine over JSON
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

- **Master specification and its principles** are still drafts (revision facts in
  `specs/revision-manifest.json`); approving them, and the
  support matrix, is for the owner (SD-01 records the draft, not an approval).
- **Acceptance** (SD-08, SD-09): no requirement is `accepted`; that needs an independent
  reviewer, and `just spec-release-check` fails until every mandatory ID is accepted.
- **Test-first gate** (SD-05): the red/green step covers Go fixes only; Rust, Python and web
  fixes get the static rules (tests changed, requirement ID named). The runner has no engine or
  services, so only the failing base half is its own evidence; the CI jobs show the head green.
- **RFCs** (SD-10): the process exists, but no RFC has been accepted yet.
