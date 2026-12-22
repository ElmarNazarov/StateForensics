# Known limits

This page states what has **not** been built, measured or tested, and where a measured
result falls short of its target. The status of every requirement is in
[traceability-report.md](../specifications/traceability-report.md). Items marked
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
| fuzzy-match precision ≥ 95 % | SF-NFR-07 | top-1 precision 0.947 (95 % CI 0.928–0.962) at the default threshold 0.90; 0.952 in a sensitivity run at threshold 0.95 | *open*: below target at the default policy; labels are synthetic, not reviewed candidates |
| backup RPO ≤ 15 min / RTO ≤ 2 h | SF-NFR-18 | backup 3.9 s, restore 1.9 s, RPO bound 604 s on 3000 documents and 1000 CAS objects (file store) | *mitigated*: small dataset only; PostgreSQL, S3 and reference-size data not measured |
| ≥ 85 % coverage on critical engine parts | SF-NFR-19 | critical set 90.5 %, Rust 91.3 %, web 99.3 %, Python 87.0 %, **Go overall 71.0 %** (`coverage-20261221.json`) | *open*: met only if the critical-set mapping in `scripts/coverage/summarize.py` is accepted as the scope |

Met on the measured setup: SF-NFR-11 fresh replay 105/105 (target ≥ 95 %), SF-NFR-16 API
p95 92 ms at 50 clients (target 500 ms; one local node, file store, load generator on the
same machine) and SF-NFR-17 lease recovery 31.1 s (target 300 s).

## What the benchmark does and does not show

`benchmarks/sfbench` has 104 labelled synthetic cases (80 public, 24 holdout locked by
digest). The holdout comes from the same generator templates with other seeds. So it tests
generalisation across data, not across unseen fault types. Real customer systems have not
been used, and must not be used, as fixtures. The fuzzy and replay suites reuse the same
generator; their labels are synthetic ground truth, not a human review of real data.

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

## Sources and ingest

- **Opaque REST delta tokens** are recorded but not followed; only OData v4 delta links and
  REST `deltaLink`/`delta_link` URLs are.
- **Kafka** runs against a single-node Redpanda broker in CI; **RabbitMQ and Debezium** are
  tested with fixtures only. Transactional topics whose tail is a control marker can stay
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

- **Audit chain** (*mitigated*): retention prunes behind a checkpoint signed with the
  deployment key, and restore recomputes and checks the chain, but the chain itself is
  unkeyed (anyone who can write a backup can recompute it), and a cut tail shows only in the
  `ops.restore` event.
- **Local file store** is single-process: the CLI cannot run while another process (other
  than the per-request local MCP server) holds the data directory.
- **Deployment**: the Helm chart (including the team profile and the lab NetworkPolicy)
  passes lint and template checks only; it has not been installed on a real cluster.
  Kafka and ClickHouse are tested against local single-node containers, not production
  clusters.
- **Clean install** (SF-NFR-22): a fresh-clone install was recorded by the maintainers
  (`benchmarks/results/clean-install-20261221.json`); no independent person has installed it
  yet.
- **Source approval** is four-eyes, but **branch protection** on `main` is a hosting
  setting and is not configured (SD-06).

## Stack deviations from the specification (ADR-0002)

- **Orchestration** (*open*, owner decision): jobs run on a PostgreSQL/file-backed queue
  with leases, worker pools and quotas. Temporal is not used.
- **Analytics** (*open*, owner decision): reconciliation runs in the Rust engine over JSON
  lines. DuckDB and Apache Arrow are not used; Parquet is used only for bundle tables, and
  ClickHouse is an optional derived index, never the source of truth.

## Supply chain and release

- **Licence exceptions** (*open*, owner decision): three dependencies pass the licence
  policy only through reviewed exceptions in `scripts/license/allowlist.toml`:
  `segmentio/asm` (MIT-0, not classified by the scanner), `@img/sharp` (LGPL-3.0 libvips,
  build-time only, not shipped) and `caniuse-lite` (CC-BY-4.0 build-time data).
- **No signed release** (SF-FR-40, SD-11): the tag-triggered release workflow
  (`.github/workflows/release.yml`, [release guide](release.md)) has never run. GitHub marks
  it as a failed run with a workflow-file error on pushes to `main`; this needs fixing before
  the first tag. Tagging and publishing are for the owner.
