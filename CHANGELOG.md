# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project intends to adhere to [Semantic Versioning](https://semver.org/spec/v2.0.0.html) from
its first release. No version has been released yet; everything below is unreleased.
Measured results are listed only with the artifact that backs them.

## [Unreleased]

### Added

#### Engine (Rust)

- Deterministic canonical model, record matching, reconciliation, evidence graph, recovery
  planning and signed case bundles behind a JSON-lines process boundary (`sf-engine`);
  decimals are exact strings.
- List and set values, and validity-aware conversion rates.
- Closed rule documents, ambiguous-authority handling and scoped finding chains.
- Bounded fuzzy candidates scored over the whole block before capping; legal form treated as
  a separate attribute of organisation names, so sister companies are not matched.
- Completeness bounded by each read's boundary and allowed lateness (knowledge-time cutoffs,
  ADR-0004).
- Evidence graph with correlation, trace and outbox linkage, an edge contract, the
  divergence point and linked impact.
- Recovery planning that enforces the action registry, composes bounded multi-kind plans,
  records lab evidence and checks cause-injection experiments.

#### Sources

- Read-only adapters for CSV, JSON/JSONL, XLSX, PostgreSQL and MySQL snapshots, REST, OData
  v3/v4, Debezium, Kafka, RabbitMQ mirror queues, OTLP JSON and signed webhooks; catalog in
  `adapters/`.
- Source lifecycle with a single transition table, four-eyes approval, schema versions and
  reviewed revisions, source profiles, quarantine raw buffer and reprocessing.
- Declared CSV encodings, uniform row limits and XLSX sheet routing; deterministic entity
  types per table, topic and entity set; MySQL write-privilege check.
- Live read-only SQL snapshot tests against PostgreSQL and MySQL in CI.
- OData and REST delta links, provider-derived stream watermarks and complete OData reads;
  checkpoint reset and four-eyes gap attestation.
- `vault://` secret references resolved through HashiCorp Vault KV v2.
- Approved `nfc` key normalisation for contracts that want canonically equivalent keys
  merged.
- Kafka reads resume from checkpoints by partition without a consumer group.

#### Control plane, API and surfaces

- Go control plane with API, worker, connector, MCP and lab service binaries and the
  `stateforensics` CLI; OpenAPI 3.1 contract generated from the route table, with a drift test.
- Immutable reports, pinned case inputs, finding filters and crosswalk checks.
- `known_at` evaluation, per-entity-type retention horizons and stream back-off.
- Opaque cursor pagination for every list resource across API, CLI, SDKs and MCP; a parity
  test runs one token through every surface.
- Python and TypeScript SDKs with typed errors, job waiting and pagination.
- Bilingual (English/Russian) web UI with TanStack Query data fetching and a React Flow
  evidence graph; keyboard-only Playwright review with axe-core checks.

#### Security and access

- Revocable API tokens stored as hashes, browser sessions with CSRF protection, versioned
  project policy, break-glass access and a TLS listener.
- OAuth protected-resource metadata for the MCP server over HTTP.
- Automated canary test that source credentials never leave the connector boundary.
- Keyed audit chain: the chain head is signed with the deployment key (signed anchors,
  `audit verify` and `audit anchor` in the API and CLI, trusted keys for rotation;
  ADR-0005).

#### Recovery lab

- Approved-action SDK with a contract suite, authenticated and tokenized lab runs and lab
  evidence; second fixture profile `shipping-demo@1` next to `compose-demo@1`; catalog in
  `labs/`.
- Approved, controlled cause-injection experiments and plan manifest endpoints.
- Runtime check that lab containers have no egress and no access to the core network.

#### Plugins and schedules

- Transform and lab-adapter plugins executed in a WebAssembly sandbox with quotas, pinned
  digests, a conformance suite and four-eyes approval.
- Signed, approved schedules with sanitized alerts.

#### Bundles and replay

- Tokenized identifiers in exported bundles, export of every case category, finding-scoped
  export approvals and Parquet copies of bundle tables that are read back on verify.

#### Data lifecycle and operations

- Audit retention behind signed checkpoints, scheduled backups and restore.
- Content-addressed store that never overwrites an object, with an S3 contract test.
- Audit checkpoint and redaction, deletion cascade, outbox and a typed metadata schema.
- OpenTelemetry tracing, a metric catalogue, correlation ids, `doctor`, Prometheus alert rules
  and a Grafana dashboard; quota refusal, deferral and usage metrics and lease-renewal
  failure counters with alerts, and unit tests for every alert rule.
- A `helm test` pod that checks `/healthz` and `/readyz`.
- Team profile: worker pools with separate lab workers, cluster-wide quotas, an optional
  ClickHouse index, and Compose and Helm configuration.
- Single multi-stage container image, local Compose stack with an egress-less lab network and
  a Helm chart with a lab NetworkPolicy.

#### Benchmarks

- Labelled benchmark suite with a locked holdout, fuzzy candidate suite, fresh bundle replay,
  persistence and recovery (`sfops`), performance (`sfperf`) and stream throughput benchmarks;
  results per requirement in `docs/bench/README.md`.
- Hand-authored unseen-failure holdout (30 cases, 10 failure families), locked before its
  first run; measured blind: 8/49 false definitive verdicts (5/44 on the knowable subset).
  The run after the fixes below (not blind) has 0/38 on the knowable subset.

#### Project and process

- Feature folders for every requirement ID, a traceability registry with honest statuses and
  the spec gates (`just spec-check`, `spec-contract-check`, `spec-trace`,
  `spec-release-check`); a drift check between the `adapters/` and `labs/` catalogs and the code.
- Feature readiness gate (SD-03) in `just spec-check` and a test-first gate for pull
  requests (SD-05, workflow `sdd`).
- Cross-cutting test suites under `tests/`: storage, plugin and adapter contracts, a
  four-eyes CLI end-to-end run, cross-project attacks on every API route and on the lab,
  secrets at rest, audit tampering, worker loss, graceful drain and a PostgreSQL upgrade
  rehearsal.
- CI jobs for a native Windows CLI smoke test, a full-history secret scan, alert rule tests,
  a Helm install on a kind cluster, a clean Compose install and the cross-cutting suites.
- CI on GitHub-hosted runners: spec gates, Rust, Go, live SQL, PostgreSQL, Python, web,
  parity, lint, supply chain (SBOM, licence policy, cargo audit, govulncheck, npm audit),
  coverage, lab isolation, team profile and image jobs; a tag-triggered signed release workflow
  (not run yet).
- Guides, threat model, ADRs, security policy, contributing guide, RFC process
  (`docs/rfcs/`), code of conduct and issue templates.

### Changed

- Labelled benchmark suite v2 is the default (`just bench`): the `partial_feed` variant labels
  every entity of the partly read feed `SOURCE_GAP` (spec §8.3; owner decision 2026-12-24),
  with its own lock `benchmarks/labelled-v2-holdout.lock`. Suite v1 and `benchmarks/holdout.lock`
  are unchanged and run with `just bench-v1`. Measured 2026-12-24 with one engine build: v2
  100.0% exact category agreement (104/104), v1 93.3% (97/104)
  (`benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z`, `sfbench-all-20261224T181505Z`).
- `main` is protected: required CI checks, no force-push or deletion, resolved
  conversations.

- The file store journals object and job writes instead of rewriting its snapshot; the
  engine keeps less input in memory (lower reconciliation peak memory).
- Page-level ledger append and serialised migrations on PostgreSQL.
- Dependencies: `zip` 9 and `ed25519-dalek` 3 in the artifact crate; `golang.org/x/net` 0.65
  and `golang.org/x/crypto` 0.62.

### Fixed

- A missing downstream record without an applicable authority is `UNKNOWN_RULE`, not a
  confirmed mismatch.
- A shared handler no longer widens the focused evidence subgraph.
- Job read rules apply when listing a project's jobs.
- A streaming source is not polled while an ingest job for it is in flight.
- Finding export approvals follow the project's self-approval policy and go stale when it
  changes.
- `just go-build` works and names binaries like the image.
- A newer quarantined record of an entity makes it `SOURCE_GAP` instead of leaving an older,
  agreeing record `MATCHED`.
- Canonically equivalent or confusable keys are `AMBIGUOUS_IDENTITY` instead of being
  confirmed missing.
- An approved conversion also applies when only the left operand can be converted.
- A worker takes no queued job after the shutdown signal.
- A failed start releases the store and its lock.

### Security

- CI fails on known vulnerabilities in Rust, Go and npm dependencies.
- Vulnerabilities are reported through GitHub private vulnerability reporting
  (see [SECURITY.md](SECURITY.md)).
