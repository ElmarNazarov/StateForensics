# StateForensics — полное техническое задание от нуля до GA

**Рабочее название:** StateForensics — Causal Data Reconciliation & Recovery Lab  
**Tagline:** Explain where business data diverged. Rehearse recovery before changing it.  
**Редакция документа:** 1.0-draft · 20.12.2026. **Продукт:** самостоятельная open-source платформа, self-hosted, предложенная лицензия Apache-2.0, утверждение владельцем перед публикацией. Не зависит от других продуктов. Свой движок, свои API, CLI, SDK, MCP, веб-интерфейс, batch и streaming modes.

## 0. Как пользоваться ТЗ, конечный scope

§§1–5 — цели, пользователи, требования; §§6–10 — стек, архитектура, модели, алгоритмы, API, структура; §§11–14 — безопасность, benchmark, эксплуатация, риски; §15 — этапы 0→GA; §§16–18 — обязательные SDD, эксплуатационный контракт и общая приёмка. Все SF-FR-01–40, SF-NFR-01–22, SF-T-01–34, SD-01–12 обязательны. Первый стабильный релиз закрывает весь заявленный scope. Core alpha и beta — этапы проверки, не MVP как финал. Точные patch-релизы и параметры подбираются в spikes, все targets должны быть измерены, не считать записанный план выполненной работой.

## 1. Продуктовая гипотеза

Компания хранит логические бизнес-сущности в нескольких автономных системах. Один заказ имеет разные идентификаторы, формат суммы/единиц, статусы, временные окна, кто-то получает события с задержкой, кто-то обрабатывает повторно. Сравнить CSV мало: нужно понять, какой объект действительно тот же, какая система авторитетна по конкретному полю и моменту, и возможно ли согласованное состояние получить без повторной оплаты, отгрузки или иной побочной операции.

**StateForensics** связывает наблюдаемые данные и технические события в evidence graph для конкретных логических объектов, отличает ожидаемую eventual consistency от подтверждённой ошибки, ранжирует гипотезы причин с указанием отсутствующих доказательств, превращает approved recovery actions в план и воспроизводит их на изолированных копиях/моделях сервисов. Главный артефакт — Forensic Case + Validated Recovery Plan: данные и правила сравнения, causal evidence, минимальный допустимый и проверенный план, dry-run effects, наблюдения и критерии оператора. Он **не записывает в production в GA**: operator отдельно выполняет допустимые штатные операции своей системы, после чего read-only verification может подтвердить состояние. Никаких реальных денежных операций, повторной отгрузки или произвольного SQL UPDATE.

| Prior art | Что известно | Hypothesis of differentiation |
|---|---|---|
| ReconCore https://github.com/ChayannFamali/reconcore | deterministic dataset matching exact/tolerance/fuzzy and audit | event-aware semantic entity matching, time windows, причинные evidence и тестирование recovery |
| Settler https://www.settler.dev/home | reproducible reconciliation and governance | cross-domain lifecycle, observed cause vs hypothesis, test corrective action in lab |
| OpenLineage https://openlineage.io/ | dataset/job/run lineage metadata | event/entity-level operational history, state divergence and recoverable actions |
| realtime-ecommerce-reconciliation https://github.com/arun-h/realtime-ecommerce-reconciliation | order/payment/inventory stream reconciliation | generic plugin contracts, multiple ERP/DB sources, gap/ambiguous classification and approved counterfactual tests |
| CausalReplay https://github.com/opencausality/CausalReplay | incident timeline, causal graph and counterfactual scenarios | relational/event cross-system invariants, logical authority rules, actual lab adapter execution and before/after reconciliation |
| Debezium https://debezium.io/ | change data capture | consume approved CDC as evidence, not replace CDC |
 
Это не claim "first in world". Потребность и преимущество проверить на synthetic demos и 5–10 интервью integration/backend/data инженеров, 3 authorized pilots без доступа к реальным production writes. Сравнить match accuracy, объяснимость, time-to-triage и recovery validation against simple SQL diff and event replay. Causal claims only supported by known event correlation/order or controlled experiments. Время события ≠ причинная связь.

## 2. Final support matrix, ограничения и данные

| Layer | Final mandatory certified scope | Conditions |
|---|---|---|
| Batch sources | CSV, JSON/JSONL, XLSX safe import; PostgreSQL/MySQL read-only snapshots/imports | limits, encoding and schema versions; no macro execution or formula injection |
| CDC | Debezium PostgreSQL/MySQL envelope via Kafka, transaction metadata and offsets where available | compatible source rights, dedicated externally authorized connector; no automatic creation on prod |
| Stream | Kafka, RabbitMQ approved read connector/fixtures, webhook and OTel trace JSON import | read consumer isolated groups; no ack/publish that affects business consumer; duplicates/lateness expected |
| APIs | OpenAPI REST(JSON), generic OData v3/v4 read adapter, generic 1C OData example on legal fixture server, versioned file/HTTP snapshot | human supplies schema, identity and authority. No real 1C account required for synthetic demo; external live compatibility marked separately |
| Identity | exact/composite keys, normalized IDs, crosswalk, fuzzy blocking + reviewed match | ambiguous identity never auto decisive in regulated/money contexts; no PII cloud default |
| Logical model | order, item, payment status, stock, shipment, account sync generic entity types with configurable fields, invariants and authorities | example entities non-financial advice and synthetic; no universal ERP semantics |
| Causal graph | explicit IDs (trace/span, correlation, causation, entity FK, outbox, offset, transaction) and partial order, evidence classifications | no reconstruct missing historical data by hallucination; clock/offset boundaries |
| Storage | metadata Postgres; analytical DuckDB for local snapshots; ClickHouse for team/stream fast scans; immutable sanitized CAS object refs | resource profiles exact tests; no vector DB required |
| Recovery | deterministic state model, re-delivery/compensating/backfill proposals through approved typed lab adapters, compare replay using test target | no real money, outbound messages, DB writes, arbitrary production executor |
| AI | local model + opt-in cloud provider; structured matching suggestions, explanations, action candidates | deterministic identity/invariant/solver decide, reviewer approvals |
| Delivery | local/team/cluster; CLI/REST/UI/Python & TS SDK/MCP/CI; signed Forensic Case bundle | independent offline verification with provided sanitized/synthetic evidence; no other pet-project dependency |

Permanent non-goals: replace payment/ERP, financial/accounting legal certification, ETL platform for arbitrary transformations, direct production repairs, auto-reversal of payments, scraping unauthorized SaaS, purporting exactly-once across distributed services, all-system time machine without history, universal fuzzy matching. No real sample without explicit data classification and scope. Connector-specific live checks where access available, otherwise documented conformance fixture status, no claims real production tested.

## 3. Actors and scenarios

Owner policy/data source authorizations, access and retention. Analyst/Developer creates source mappings, investigation and hypotheses, view sanitized evidence; Reviewer approves authoritative rules/crosswalk/plan/allowed lab; Operator manages ingestion offsets, workers/quota, not raw access automatically; Auditor read-only approved evidence and signed reports; Service principal scope by project and connector.

**S1. Fictional ERP ↔ 1C ↔ Warehouse ↔ Logistics**: ERP order Q=10, 1C order Q=10, Warehouse reserved=8, Logistics shipment planned=10. Contract states warehouse may lag up to 120s following approval; after watermark passes and window, discrepancy persists. Deduce from explicit event ID that warehouse ingested a batch with 8 items and failed processing 2 (if available); if no trace/transaction evidence, reason unknown. Build graph with mismatch, missing payload IDs, authority per field, event gaps. Review a synthetic retry of missing item events under idempotency keys against test copy; confirm reservations=10, no duplicate allocations, logical ack ledger, outbound delivery mocked; alternate direct mutation rejected by policy. Export plan "replay event E" only if lab and typed adapter demonstrate it, never publish to live topic.

S2 batch export: order numbers differ, approved crosswalk maps identifiers; duplicates ambiguous, no auto-merge if conflicting candidates. S3 eventual consistency: out-of-order payment event before order, watermark after agreed period marks pending then match; missing when actual source gap cannot be confirmed, label UNKNOWN_GAP not actual missing. S4 conflicting authorities: ERP order total vs accounting posted total includes tax basis; explicit unit/currency/tax policy defines comparison; absent rule -> needs review. S5 event replay: duplicated event under at-least-once confirmed same unique event; don't dedup genuinely distinct events with same payload. S6 source unavailable/CDC gap + backfill: detect gap and preserve uncertainty, approved resnapshot with boundary and retained audit. S7 controlled recovery: simulate action set in isolated lab under test implementation, compare initial inconsistency and final invariants; not promise actual source behavior without versioned adapter. S8 cross-recovery conflict: fix one field breaks another invariant, candidate rejected. S9 read-only post-repair verification: human uses actual source system elsewhere; ingest new approved evidence and compare logical state, do not infer operator executed when no trace. S10 scheduled reconciliation: workspace-provided rule schedule, scoped credentials, budget, result alert sanitized, no live mutation. S11 privacy consent: sanitized export, no customer data in prompts by default, purge across refs and derived views. S12 independent offline investigator opens case bundle and reruns matching/rules from pinned sanitized snapshot/settings without provider.

### UX
Projects/sources onboarding and connection test shows supported fields, PII preview, read scopes, time/offset gaps; Mapping Studio semantic entity model, field authority and null/unit rules, confidence and ambiguous review; Reconciliation Workbench filter by mismatch/expected pending/source gap, counts and pagination, links to logical entity; Timeline/Graph shows causality evidence vs temporal adjacency and missing events; Case Investigator combines snapshot/evidence, alternate causal hypotheses, contradiction and scope; Recovery Lab shows candidate action sequence, affected entities, before/after diffs, no-outbound side effects, idempotency and lab fidelity; Review / audit approvals safe and explicit; export case, CLI/MCP commands, impact report; Ops connector lag, watermarks, dead letters/quarantine, retry/backup/retention. English + Russian UI, accessible tables/timeline, keyboard use, non-color status, loading/cancel/error states. No false authoritative status.

## 4. Functional requirements

| ID | Requirement | Acceptance criterion |
|---|---|---|
| SF-FR-01 | Project/roles/auth/policies | project-scoped source/record/evidence and approval access; deny cross-tenant |
| SF-FR-02 | Source registry | source_id, capability, schema version, scope, cursor, field classifications, test adapter version |
| SF-FR-03 | Batch import | CSV/XLSX/JSON rows safely parsed, invalid quarantined, hash+counts, source unchanged |
| SF-FR-04 | SQL snapshot | approved read-only transaction/snapshot boundaries, schema/profile preserved |
| SF-FR-05 | REST/OData import | scoped pagination, retry/idempotence, version mapping, incremental tokens and failures |
| SF-FR-06 | CDC ingestion | Debezium events offsets/tx metadata stored; snapshot and streaming boundary explicit |
| SF-FR-07 | Kafka/RabbitMQ/webhook evidence | approved independent reader/fixture, event keys and partial order, signed webhook/malformed deny |
| SF-FR-08 | Canonical event envelope | typed source/subject/op/sequence/time/provenance/classification, exact decimal/time parsing |
| SF-FR-09 | Dedup and replay offsets | logical exact event ID and source partition offset, retain conflicts, stale/gap detection |
| SF-FR-10 | Schema history | version store/compat rules, unknown payload quarantined, no silent reinterpretation |
| SF-FR-11 | Identity model | stable logical entity type and composite key, source identity/crosswalk, approved mappings |
| SF-FR-12 | Match engine | deterministic exact first, candidate blocking/fuzzy scores, ambiguity queue, no unsafe merge |
| SF-FR-13 | Semantic transform | money/decimal units/timezones/null/missing/cardinality, reviewed deterministic maps, audit |
| SF-FR-14 | Authority registry | fields/lifecycle/time-specific source authority, scope/version and conflict policy |
| SF-FR-15 | Invariant DSL | typed predicates compare objects/sums/states/relations and temporal windows, approved definitions |
| SF-FR-16 | Completeness/watermark | lag/window/cursor/known universe, pending vs mismatch vs unknown gap, no global total order |
| SF-FR-17 | Batch reconciliation | deterministic matching and diffs, full/aggregate counts, same input+rules same result |
| SF-FR-18 | Streaming reconciliation | incremental per entity, bounded checkpoint/retry, late events revise versioned finding |
| SF-FR-19 | Evidence graph | typed nodes/edges, explicit identity/sequence/trace links, missing/ambiguous edges |
| SF-FR-20 | Forensic timeline | partial order and conflict/unreliable clocks; source links and coverage |
| SF-FR-21 | Hypotheses | rank rule/evidence based plus optional AI suggestions with support/conflict and confidence category |
| SF-FR-22 | Causal verification | distinguish observed correlation, mechanism supported, experimental support, unknown; interventions lab only |
| SF-FR-23 | Finding lifecycle/dedup | stable logical signature rules/authority version, preserve occurrences and affected entity set |
| SF-FR-24 | Impact scope | affected entities/count/scopes and uncertainty intervals/unknowns, no fabricated complete scope |
| SF-FR-25 | Recovery action registry | typed allowlisted repeat/reprocess/backfill/compensate/rebuild/manual with constraints, side effects & preconditions |
| SF-FR-26 | Plan synthesis | alternative order and action sets respecting authority, idempotency, dependency and approved limits |
| SF-FR-27 | State model simulation | deterministic toy/reference state reducer, initial state/effects, labeled simulated vs real |
| SF-FR-28 | Actual recovery rehearsal | isolated test services with synthetic snapshots, approved action adapters, mock outbound |
| SF-FR-29 | Reconciliation oracle post-action | verify target and unaffected invariants, ack ledger, duplicates and idempotent replay |
| SF-FR-30 | Recovery status | verified lab/only model/blocked/failed/inconclusive; no inferred live correction |
| SF-FR-31 | Evidence and bundles | immutable case/plan linked raw restricted and sanitized artifacts, replay by refs/digest |
| SF-FR-32 | Read-only live verification | fresh approved snapshots post human repair, compare state and provenance, never call repair source |
| SF-FR-33 | Web UX and review | mapping/invariants/case/recovery graph/audit/approval flows, accessibility |
| SF-FR-34 | CLI REST SDK | create/import/reconcile/investigate/rehearse/export/verify jobs consistent permissions |
| SF-FR-35 | MCP | scoped read and lab jobs, evidence, no live write tools |
| SF-FR-36 | AI integration | local/provider-off and opt-in, typed mapping/hypothesis, redaction, no privileged execution |
| SF-FR-37 | Plugins & schedules | approved connector/rule/action extensions, conformance, scoped approved schedule and budget |
| SF-FR-38 | Persistence and recovery | durable cursors/checkpoints, duplicate prevention, backup/restore/reaper/retention |
| SF-FR-39 | Team/cluster | OIDC/RBAC/quotas, ClickHouse/Kafka production-grade test profile and Helm, independent lab workers |
| SF-FR-40 | Final OSS release | independent docs/benchmark/install/verification/demo, signed artifacts and all gates |

## 5. NFR (targets, not measured facts)

| ID | Testable target |
|---|---|
| SF-NFR-01 | Local batch 1M synthetic rows per side on 8vCPU/32GiB, parse+exact match+compare ≤10 min cached local SSD; page 1000, stream chunks; measure |
| SF-NFR-02 | Bounded fuzzy candidates max 50 per record default, configurable cap, ambiguous/limit reported; no quadratic full cross join |
| SF-NFR-03 | Team stream target 5k synthetic events/s sustained 15min reference 3 nodes, payload 1KiB and 10 logical fields; measure accepted throughput/backlog, no unbounded queue |
| SF-NFR-04 | At reference load event-to-classification p95 ≤10s for already eligible exact matches after watermark (excluding defined business lag); explicit late window |
| SF-NFR-05 | Same snapshot+mapping+rules+ordered input→same match/finding/plan digest; nondeterministic evidence separated |
| SF-NFR-06 | Zero false definitive matches on curated ambiguous/negative suite; zero false recovery VERIFIED where control fails |
| SF-NFR-07 | Exact match ground-truth positive coverage ≥95% on declared deterministic keys; fuzzy precision target ≥95% on locked reviewed candidates, report uncertainty not full data |
| SF-NFR-08 | Known fault class cause support ≥70% on eligible labelled holdout with sufficient evidence; no unsupported universal causal certainty |
| SF-NFR-09 | Source lag/gap detects and quarantine; no false missing based on incomplete feed |
| SF-NFR-10 | At-least-once with idempotent per-source event handling; same offset/fingerprint conflict quarantined |
| SF-NFR-11 | Case evidence digest and replay outcome same for immutable inputs; ≥95% fresh replay certified cases, 100% demos |
| SF-NFR-12 | Local offline replay on pinned datasets/rules without LLM or live connectors |
| SF-NFR-13 | Read-only source policy, zero production mutations or unauthorized egress in threat tests |
| SF-NFR-14 | Cross-project isolation, source credentials not passed to matching/LLM, canary leak zero tested |
| SF-NFR-15 | Auditable approvals/version/hash, retention and revoke tests, export privacy checks |
| SF-NFR-16 | Metadata API p95 ≤500ms 50 concurrent clients; analytic query budget 30s default and pagination |
| SF-NFR-17 | Lost worker lease recovery ≤5min and replay checkpoint without duplicated accepted effects |
| SF-NFR-18 | Backup reference RPO≤15min, RTO≤2h, restore checkpoint and compare result |
| SF-NFR-19 | Coverage ≥85% target critical policy/match/rule/graph/ledger engine, property/negative tests required |
| SF-NFR-20 | Keyboard and readable evidence, English/Russian UI, error/pending/gap explicit |
| SF-NFR-21 | Versioned schemas/plugins/contracts, SBOM/license, zero unresolved critical/high applicable findings |
| SF-NFR-22 | Independent clean local/team install and tested certified profiles, exact prerequisites and known limits |

## 6. Architecture and stack

**Go** stable (pin at stage 0) control plane, connectors, Kafka/webhook consumers, HTTP via chi, pgx+sqlc, Goose migrations, connector interface. **Rust** stable edition 2024, serde, arrow-rs, rayon bounded, petgraph, proptest: deterministic keys, record blocking/matching, difference, graph traversal and action constraints, Arrow/JSONL process boundary. No live connector creds in Rust pure engine. **Python** ≥3.12 baseline, Pydantic structured AI, optional local model/OpenAI/Anthropic allowlisted adapters, Hypothesis tests; semantic mapping suggestions and grounded explanations. **Data store:** PostgreSQL for tenant metadata/transactions, immutable CAS local/S3 evidence, DuckDB local batch (single writer per job/read-only data), ClickHouse analytics team profile (derive rebuildable index, not metadata source of truth), Kafka for streaming input and private internal queue where required, Temporal Go durable jobs for case/recovery workflows, not required external cluster for local file replay. Debezium consumes approved CDC pipeline, no connector install against live source. Apache Arrow/Parquet versioned sanitized chunks with decimal values, not JSON float rounding. OTel/Prometheus/Grafana telemetry. Next.js React/TypeScript/TanStack Query/graph library, UI server no source secrets. Go Cobra CLI, official stable MCP SDK with stdio/Streamable HTTP, generated Python and TS SDK OpenAPI. Docker/Compose local, team/Helm cluster and dedicated hardened test lab, labs run provided test implementation or explicit model. CI go test/golangci-lint/cargo fmt test clippy, Python pytest/Ruff/mypy, Vitest/Playwright, SBOM/license/security. Exact supported versions pinned at stage 0 and verified per profile. Avoid language proliferation/add vector DB solely for trend.

```mermaid
flowchart LR
  S[Approved sources / snapshots / CDC] --> C[Scoped Go connectors]
  C --> Q[Validated stream / quarantine]
  Q --> A[(Immutable sanitized evidence)]
  Q --> I[Canonical identity and normalized events]
  I --> X[Rust match and invariant engine]
  X --> G[Evidence graph / finding index]
  G --> API[Go API / jobs PostgreSQL]
  G --> AI[Bounded Python hypothesis planner]
  G --> P[Recovery plan compiler]
  AI --> P
  P --> L[Isolated model or lab adapters]
  L --> V[Deterministic comparison / evidence]
  V --> A
  API --> UI[Web / CLI / MCP / SDK]
  V --> API
```

Trust: source connectors have read-only capabilities and minimal credentials external secret refs, no untrusted guest sees them. Approval for source scope; parse/redact within trusted ingestion boundary; raw quarantine restricted. Storage/compute and AI access only authorized sanitized fields. Worker executes lab action recipe in test network; real connector clients cannot be used by rehearsal process. Graph and observation evidence signed/digested. UI and MCP never invoke model handler directly with raw creds. 
Adapter protocols: SourceConnector.Discover/ReadPage/OpenStream(checkpoint,spec,credRef)→SourceRecords/GapMarkers; Normalize.Convert(record, mappingVersion)→CanonicalEnvelope or Quarantine; Match.Assign(records, crosswalk, ruleset)→LogicalEntityRefs/ambiguous; Reconcile.Compare(entityViews, snapshotWatermark, invariants)→Findings; Graph.Explain(findingRef,evidenceSet)→Hypotheses+provenance; Plan.Synthesize(approvedActionCatalog, constraints, evidence)→RecoveryCandidates; Lab.Prepare(profile, fixture, lease)→Sandbox; Lab.Execute(typedAction, precondition, sandbox)→Observation/blocked; Verify.Compare(before,after, controls, invariants)→qualified verdict; Bundle.PassSanitized(candidate,evidence,policy)→manifest. Deadlines, idempotency keys, cancellation and error taxonomy.

## 7. Data and canonical contracts

Metadata schema Postgres:
- projects, membership, policies/version/hash, source_connections (type, scope, secret_ref, profile, schema pointer, auth version), connector_runs, checkpoints(partition/offset/token/snapshot_version/commit boundary), schema_versions, classifications, quarantine_refs.
- artifacts (CAS digest,class,bytes,ACL,expiry), ingest_batches(source_id, revision, count, range, manifest), logical_entity_types, mappings/version, authorities/version, invariant_specs/version, crosswalk(source, namespace, external_id digest, logical_id, temporal validity, confidence/status, review id); unique active source key only when identity constraints permit; split/merge tracked as separate versions.
- normalized_event_refs(source,partition,offset,event_id,entity_ref,op,clock,tx,causation_id,trace_id,payload_ref,digest, schemaVersion), watermarks, snapshot_refs, entity_state_versions (source entity, logical ID, validity and observed time, mapping version/ref).
- campaigns (scope, frozen mapping/rule/authority versions, cutoff/watermark, seed, budget, status), match_candidates (score/components, reason, decision), findings (logical entity/group, rule_id, version, signature,class,status, evidence), finding_occurrences, graph_nodes/edges by case digest and evidence refs, hypotheses (evidence or missing, method, state).
- recovery_cases, allowed_actions catalog, candidate_plans, lab_trials, step_observations, verification_results, case_bundle_refs, approvals(hash/expiry/reviewer/scope), schedules, outbox, audit_events, worker_leases. Index project/status/time, source partition/event_id unique composite, logical_id/time, graph src/dst; hash duplicate conflict not overwritten. Analytical ClickHouse/Arrow derived rebuildable; commit cursor only after durable event/observation refs and dedup. Retention project and raw fields restricted. IDs synthetic/tokenized in artifacts when required, not guarantee differential privacy.

SourceSpec v1:
```yaml
project: fictional-commerce
sourceId: warehouse
adapter: debezium-postgres-v1
scope: {tables: [reservation, outbox], consumerGroup: forensic-read-demo}
schemaVersion: warehouse-1
checkpointRef: authorized-demo-checkpoint
piiPolicy: deny-raw-cloud
time:
  observedZone: UTC
  allowedLateSeconds: 120
  clockUncertaintyMs: 1000
keys: {reservation: [warehouse_id, external_order_id, sku]}
```
CanonicalEvent v1 (immutable):
```json
{
 "event_id":"synthetic-E7", "source":"warehouse", "partition":"p0",
 "offset":"1204", "transaction_ref":"tx-demo", "op":"UPDATE",
 "entity_type":"reservation", "source_key_ref":"token-order-10482-sku-1",
 "logical_entity_id":"order-10482-line-1", "schema_version":"reservation-v1",
 "event_time":"2026-12-20T00:00:01Z", "observed_time":"2026-12-20T00:00:03Z",
 "causation_ref":"synthetic-E6", "trace_ref":"trace-demo",
 "before_ref":"sha256:before", "after_ref":"sha256:after", "classification":"synthetic"
}
```
Offsets source-specific strings, not globally ordered. Snapshot carries start/end transaction/cursor or declared completeness, partition coverage, input digests, cutoff, observed time, schema and mapping refs, gaps. Batch inferred snapshots not claim consistency beyond method. 
RuleSpec: rule id/version, entity/group type, field maps and units, authority per field and lifecycle (e.g. posted accounting field not ERP draft), precondition/statement typed AST, tolerances (Decimal explicit scale, currency conversion only supplied approved rate+time, not implicit), null vs absent and timezone policy, lag window, source completeness condition, severity, source provenance, approved status, negative control. Example "warehouse_reserved = ERP_approved_quantity after 120s if approved and both feeds complete"; if partial reservations allowed, different contract. 
EvidenceEdge: src/dst node, edge_kind identity/transaction/explicit_causation/trace_parent/observed_precedes/dependency_hypothesis, supporting evidence refs, method, direction, confidence class (observed/inferred/unknown), clock and crosswalk validity, conflict flags. 
DiscrepancySpec: logical id/group, authority rule version, expected/actual normalized refs, relevant source offsets/cutoff, category, signature and severity, evidence. Categories MATCHED, PENDING_WINDOW, CONFIRMED_MISMATCH, POSSIBLE_MISMATCH, AMBIGUOUS_IDENTITY, SOURCE_GAP, EXPECTED_DIFFERENCE, UNKNOWN_RULE, INFRA_ERROR. 
RecoverySpec: case digest, target invariants, action kind + approved adapter + typed logical ID/params, precondition hashes and expected effect, dependencies, side effects declared, idempotency key, max touched entities/count/amount unit class, budget, controls, recovery/undo limits, environment fingerprint, approval; no raw production endpoint. 
ValidatedPlan manifest includes before/after/crosswalk/rule/invariant versions, candidate/rejected alternatives, action graph+effect diff, lab observations, idempotence test, untouched invariant checks, risk/limits, evidence digests, post-repair read-only validation recipe. Never claim globally minimal correction or actual source state changed.

Lifecycle ingestion CREATED/VALIDATING/SNAPSHOTTING/STREAMING/PAUSED/GAP_DETECTED/QUARANTINED/STOPPING/STOPPED/FAILED. Cursor update monotonic source-specific, restart safe. Campaign QUEUED→ALIGNING→MATCHING→RECONCILING→GRAPHING→TRIAGING→PLANNING→REHEARSING→VERIFYING→COMPLETED; approvals/input pause, cancel, budget/policy/infra terminal. Finding lifecycle observed→pending/ambiguous/review→confirmed or expected/unknown; superseded version if late event; prior report immutable. Plan verdict MODEL_ONLY, LAB_VERIFIED, FAILED, UNKNOWN, POLICY_DENIED, NEEDS_REVIEW; actual post-human validation separately VERIFIED_CURRENT_STATE/PARTIAL/UNKNOWN. Lab success is not live recovery. 

## 8. Core algorithms

### 8.1. Ingestion, snapshots, consistency windows
Inspect source schema/capabilities and fetch approved read-only records. Snapshot consistent within supported connector and boundary only; across multiple systems do not claim atomic global snapshot. Track event identity, transaction and partition sequence. Durable append of sanitized events + offset checkpoint with duplicate handling; on crash before checkpoint replay and dedup, after commit persistent ack. Kafka/RabbitMQ at-least-once; same source key/offset with different hash quarantine as inconsistent input. Some sources no offsets/history; store exact snapshot interval and pagination guarantees, mark gaps/unknown; resnapshot with approved scope and boundary, never fill missing historical events with model-generated fiction. Schema migration/unknown fields quarantine and explicit mapping revision, keep raw only permitted bounded. Slow/lagging source pauses confirmation under completeness policy; dead letter isolated.
Watermarks per source/partition represent observed reliable completion (when provider offers); heuristic event-time watermarks annotated, not proof absence. Determine comparable cutoff as safe minimum of applicable completeness bounds after uncertainty and allowed lateness; records outside cutoff PENDING; if gap or unavailable source no confirmed missing on that basis. On late events version recomputation and revise finding, retain audit and prior evidence. Use logical ordering explicit correlation/causation/offset, store local clock uncertainty, overlapping unrelated events incomparable. No global time sorting for cause.

### 8.2. Matching identity and canonical transform
Define logical business type + per-source stable IDs, keys, normalization (case, whitespace, locale only if approved). Exact crosswalk or composite key match first. Unambiguous one-to-one matches checked for validity intervals and collisions. Many-to-one/one-to-many links require explicitly modeled parent-child/cardinality (e.g. order header vs item list), not fuzzy accidental merging. Candidate blocking on allowed key classes; fuzzy score features string similarity, normalized attributes and date tolerance; maximum 50 candidates per record, deterministic tie-break; use score threshold and margin threshold calibrated on reviewed labelled examples; require manual approval for ambiguous or regulated class, no irreversible action by fuzzy match. Same logical entity multiple sources allowed; key collisions create conflict queue. Mapping/version immutable; review merge/split creates new crosswalk revision, recalculates affected facts not silently change old case.
Normalize exact Decimal and unit conversions using explicit dimension/rate/version, timezone conversion with DST ambiguity reject/explicit policy, preserve null/absent distinctions, identifier strings preserve leading zeros, sets/lists order from contract, snapshot checksums. Money reconciliation is mechanical data validation, not accounting/financial advisory; owner defines accounting rules. Model suggests semantic mappings from redacted schemas and sample classes with evidence provenance, not raw source record; executable transform typed and reviewed.

### 8.3. Reconciliation engine
At comparable cutoff, construct per-source versioned entity projection and authority rule. Apply precondition; choose expected value from authoritative rule and calculate observed relation across participating sources. If no approved authority/invariant -> UNKNOWN_RULE. If no identity -> AMBIGUOUS, if known source incomplete -> SOURCE_GAP/PENDING, if clock window not elapsed -> PENDING_WINDOW. Only after completeness threshold and oracle approved -> compare difference. Use exact value, approved tolerance, aggregate sum preserving decimal, relational cardinality, status transition allowed and event expected presence. Produce deterministic signature (logical type/key, rule/version, expected vs observed class, cutoff profile) and evidence diff, group duplicate occurrences with separate source refs. Batch hash partition by key, join in DuckDB/Arrow to avoid full cartesian; external sorting/spilling bounded; streaming incremental keyed projection, recalc affected entities/group invariant and respect late event windows. At-least-once idempotence with persistent event ledger; no side effects to source. Never dedup records solely same payload because independent identical events legitimate.
```
for event in approved_source:
  validated = normalize(event, pinned_mapping)
  if source_key_offset_conflict: quarantine(event); mark_gap(); continue
  persist_event_if_new_and_checkpoint()
  update_versioned_projection(validated)
  for entity in impacted_logical_ids(validated):
    if !identity_resolved: classify(AMBIGUOUS_IDENTITY); continue
    if !rule_approved: classify(UNKNOWN_RULE); continue
    if !completeness_sufficient: classify(SOURCE_GAP or PENDING_WINDOW); continue
    classify(compare(authority, projections, rule))
    append_finding_revision_with_evidence()
```

### 8.4. Forensic graph and causes
Nodes: source record/state/event/transaction, request/span, queue message, handler, logical entity version, rule outcome, snapshot gap. Strong edges explicit causation id, parent trace, producer/consumer correlation, same transaction, declared FK/entity, contiguous offset within source. Weak edges timing proximity/context only (hypothesis labels). Build bounded ancestor/descendant subgraph around mismatch by explicit linkage and key scopes, mark unidentified edges and causal cycles/conflicting clocks rather than falsify. Distinct graph edge direction must reflect semantics, e.g. identity not causality; observed precedence is not causes. Rank candidate divergence at earliest observed violated invariant or missing expected event *within comparable window*, with evidence references, conflicting explanations and required next observations. AI receives redacted graph/contract context and returns structured likely mechanism, data gaps, source refs and intervention candidates; reject nonexistent IDs. 
Evidence classes: OBSERVED_FACT, CORRELATED, MECHANISM_SUPPORTED (explicit cause/reason plus observed dependency), EXPERIMENT_SUPPORTED (controlled versioned lab intervention leads to reproduced effect under matching preconditions), UNKNOWN. Causal support limited to evidence/profile; no confidence as probability without calibrated study. A gap in logging cannot prove missed processing. Counterfactual only about specific model or lab fixture, not historical fact. Impact set based on graph matching and rule; report covered entity count, incomplete sources/unknown counts, no invented total.

### 8.5. Recovery plan generation
Typed action registry: replay approved event in lab (synthetic payload preserving class), regenerate approved derived projection, re-run approved idempotent backfill, add compensating event in lab (never real payments/stock operations), recompute derived view, human manual correction proposal. Each action declares preconditions, authority, effect schema, dependencies, idempotency key/type, resource and side effects, affected entity limit, implementation profile and approved rollback/compensation if available. No arbitrary SQL/command or API endpoint generated by AI. Candidate derived from known mismatch and registry, choose minimal risk first (no changes on valid entities, no nonreversible action, known idempotency evidence, fewer touches, cost), not promise mathematical global optimal. Bound candidate count 10, actions per plan 100, affected entities 1k default, wall 30m, 2 labs; list rejected constraints. Unknown idempotency or authority -> blocked/manual, not retry automatically. 
ModelOnly: run deterministic reducer on explicit versioned adapter model, store before/after and modeled assumptions, no label LAB_VERIFIED. Actual lab: provide source code or test adapters capable of reproducing allowed business effects. Provision synthetic initial state with comparable rule outcome, freeze logical version, capture unaffected controls; verify mismatch baseline. Execute candidate in isolated test network, real world mail/payment/etc mocked, use stable idempotency keys, test duplicates/restarts and conflict on subsequent versions. Compare observed after state across all applicable rules incl unaffected entities, acknowledged action ledger and duplicate/out-of-order data. Rerun plan twice in fresh lab with same seed and run idempotence repeated action within lab; no unintended effects, negative control known bad plan fails. Only if actual compatible test adapter, baseline, guards, invariants, idempotence tests pass -> LAB_VERIFIED with exact profile and state preconditions. If model approximates actual system -> MODEL_ONLY. If impossible to restore fields or real-system authority ambiguous -> UNKNOWN/NEEDS_REVIEW. Report rollback/compensation possibilities separately; not automatically reverse. 
Prepare plan for independent operator: expected current snapshot digests/versions, action text and exact test artifact references, impact, discrepancy signatures, preflight version comparison, case digest/expiry; explicit warning that live state may have changed. No production mutator or external execution tool. After operator independently applies action through their authorized application, read-only compare new frozen snapshot and rules, record which invariant now passes and evidence of changes if available; if source incomplete no verified reconciliation.

### 8.6. Forensic Case Bundle
Versioned ZIP/dir with signed manifest (scope, input digests, source completeness, mapping/rule/crosswalk versions, graph/provenance, classified observations), sanitized snapshots and event extracts or authorized refs, match and finding report, recovery candidates/rejected reasons, modeled vs actual lab result, replay recipes/evidence, required adapter profile, hashes/README and policy. Source data not published by default; raw evidence separate protected bucket and not exportable if classified. Import safe validation (schema/hash/bounded extraction/signature), replay only approved isolated executor, no model requirement for reference matching/verification with available evidence. If source refs unavailable, inspect-only; honest replay limitation. Model explanation optional non-executable report.

## 9. API, CLI, SDK, MCP

/v1:
- POST/GET /projects, /projects/{id}/sources, POST /sources/{id}/validate, /snapshot, /stream/start|pause|stop; GET /sources/{id}/checkpoints and /gaps. Permissions source owner approval; no create live DB replication user/slot.
- POST /projects/{id}/mappings, /authorities, /invariants (versioned review); /match-candidates, POST /match-candidates/{id}/review; GET /entities/{id}/views.
- POST /projects/{id}/reconciliations, GET /reconciliations/{id}, /findings, /coverage, /events SSE; cancel/resume and review; filter by status/cutoff/sources.
- GET /findings/{id}, /timeline, /graph, /hypotheses; POST /findings/{id}/investigate and /review.
- POST /findings/{id}/recovery-plans; GET /recovery-plans/{id}, POST lab-rehearse, cancel, approvals; GET /recovery-plans/{id}/trials & /effects; POST /recovery-plans/{id}/export and /verify-current-state (read-only).
- GET /bundles/{id}, /download; POST /bundles/{id}/replay; /capabilities, authorized operator /connector-health, /worker-pools; schedule creation/revoke, signed webhook receiver.
No live execute-recovery endpoint. API job states separate, auth and errors §17.

CLI: `stateforensics init`, `doctor`, `source validate --spec source.yaml`, `snapshot pull --source id`, `reconcile run --spec rules.yaml`, `status id`, `findings id --status confirmed`, `explain finding-id`, `plan finding-id`, `rehearse plan-id`, `export case-id`, `replay case.zip`, `verify-current-state plan-id`; programmatic output status plus evidence hash and scope. Exit 3 confirmed mismatch under gate, 4 ambiguous/pending/unknown as configured (never "all consistent" on incomplete feeds). 
MCP tools list_sources, get_reconciliation_status, start_reconciliation, get_finding, get_evidence_timeline, propose_recovery_plan, rehearse_recovery_plan, get_recovery_evidence, export_forensic_case, verify_current_state, cancel_job. Resource summary URIs project/case IDs, sanitized pagination. Effectful lab jobs require project scopes/approval; no live writes or free-form commands. SDK Python/TS generated clients versioned, typed match/conflict and approval errors. OTel correlation, scopes, CLI and Web consistent. Optional source integration secrets in independent connector instance; use revocation/retest. Schedules signed approved, no existing production credentials implicitly available.

## 10. Repository and distribution

```text
stateforensics/
  cmd/{cli,api,connector,worker,mcp}
  internal/{auth,policy,sources,ingestion,checkpoints,matching,reconciliation,cases,graph,recovery,lab,storage,integrations}
  crates/{canonical,match,diff,graph,plan,artifact}
  ai/{mapping,hypotheses,provider}
  adapters/{csv,json,xlsx,postgres,mysql,rest,odata,debezium,kafka,rabbitmq,otlp}
  labs/{state-model,compose-demo,approved-action-sdk}
  schemas/{event,snapshot,rule,crosswalk,finding,evidence,plan,bundle}
  apps/web; sdk/{python,typescript}; docs/{specifications,adr,guides,bench,security}; specs/; .specify/
  examples/{erp-demo,events-demo,late-data,ambiguous,1c-odata-mock}
  deploy/{compose,helm}; benchmarks/; tests/{contract,e2e,security,recovery}; AGENTS.md; .github/; justfile
```
Local binary Linux/macOS/Windows supported with pinned Rust helper; DuckDB local job data, Compose PostgreSQL+workers optional for UI/team. Team OCI images, Helm chart (Kafka/ClickHouse optional external reference instances for certified streaming), separate connector role vs lab worker, no live creds in sandbox. Pin checksums and build metadata; local replay standalone offline; compatibility matrix/min resource requirements exact at release. Plugins as approved connectors, transformations DSL, lab adapter catalogs; untrusted code not loaded in trusted process. 

## 11. Security-specific risk controls

| Threat or failure | Mitigation and behavior |
|---|---|
| Broad SQL/CDC rights/production write | explicit allowed read/snapshot inputs; dedicated least-privilege externally configured replication; source-side writes forbidden, no live recovery execution |
| RabbitMQ consumer ack steals business events | independent approved mirror/test fixture or read-only exported events; no consume original business queue destructively |
| PII in payload | pre-ingest classification, tokenized keys, redaction, raw restricted expiry, cloud no raw |
| Identity collision / fuzzy mistaken match | unique constraints, reviewed ambiguity, false definitive match gate |
| Timestamp/missing data mistaken cause | source cursor and clock uncertainty, evidence edge class, no causal inference from correlation alone |
| Late event invalidates prior report | immutable revisions, recompute, stale plans require reapproval/preflight |
| Amount/currency/ordinal/encoding | Decimal, explicit units/rates/scale + null/missing rules, no guessed financial conversion |
| Model suggests updating records | typed action allowed only lab, reviewer gate, no arbitrary SQL, no real external side effects |
| Idempotence failure creates duplicate | synthetic repeated action and ack ledger in test; reject unsafe/unknown |
| Event quarantine overflow / CDC lag | quotas, backpressure, gap state, alert, no silently drop known data |
| Lab service accidentally uses source creds | separate networks and secret scope, fixture-only endpoint allowlist, synthetic canary |
| Malicious file (Excel macro/formula/zip) | safe extraction without macro execution, CSV cells escaped on export, bounded schema and size |
| Bundle/graph reveals private identities | project ACL, sanitized digest references, redaction of derived artifacts, verify export policy |
| Human applied plan on stale live data | plan expiry/state preconditions, report-only, read-only verification not endorsement of operator action |

Logs/telemetry sanitized: source freshness lag, accepted/quarantine/duplicate/gap counts, unresolved identity mean, pending/confirmed rates, queue lag, model calls, lab time and action count, verified-in-lab not live, retention and evidence size. No business key in metric labels. Access audit separate from business events. Source connectivity errors safe retry backoff with jitter, external rate limits budget, cursor cryptographically immutable/import checkpoints. No direct external modifications through MCP.

## 12. Test strategy & benchmark

Pure Rust property tests equality/hash/match precision/units/FK/cardinality, graph cycle and action conflict; deterministic versioned rule engine. Go transaction/idempotency/auth/checkpoints tests; Python model mock and source grounding; connector contract tests per profile; fixture Debezium snapshots/CDC and late events, read-only SQL grants and OData mock; streaming/backpressure and recovery; actual lab demos with known faulty/recovered states; negative tests; UI and API/MCP/SDK; privacy and authorization; ops restart/restore/cleanup; independent offline bundle replay.
 
| ID | Test and expected result |
|---|---|
| SF-T-01 | guessed project/source/case/artifact IDs denied, revoke scope (FR01) |
| SF-T-02 | unsupported connector source scope rejected, credential never in evidence (FR02) |
| SF-T-03 | malformed CSV/JSON/XLSX/zip and formula export safe, quarantine verified (FR03) |
| SF-T-04 | approved SQL snapshot consistent boundary, original never changed (FR04) |
| SF-T-05 | OData pagination/token retry, missing page explicit gap, read only (FR05) |
| SF-T-06 | Debezium snapshot→stream boundary, restart duplicate event dedup (FR06/09) |
| SF-T-07 | Kafka/Rabbit approved reader and signed webhook no business ack/mutation (FR07) |
| SF-T-08 | Decimal/time/null/leading ID normalization explicit and deterministic (FR08/13) |
| SF-T-09 | same offset different digest conflicting input quarantines (FR09) |
| SF-T-10 | unknown schema version blocks comparison (FR10) |
| SF-T-11 | composite key identity and reviewed crosswalk multi-version (FR11) |
| SF-T-12 | fuzzy collision/duplicate and many-to-one ambiguity never silent merge (FR12) |
| SF-T-13 | unit/currency mismatches with missing mapping rule unknown, no guessed conversion (FR13/14) |
| SF-T-14 | authority changes by posted lifecycle, approved typed invariant (FR14/15) |
| SF-T-15 | late event inside allowed window pending then matched; missing feed source gap (FR16) |
| SF-T-16 | same immutable batch/rule rerun same result digest (FR17) |
| SF-T-17 | stream late/out-of-order events recompute finding revision, preserve history (FR18) |
| SF-T-18 | explicit causation/identity/precedes separated; missing edge not fabricated; graph cycle conflict (FR19/20) |
| SF-T-19 | skewed clocks never infer causation based solely time (FR20/21) |
| SF-T-20 | insufficient evidence returns unknown/hypothesis with supporting/missing refs (FR21/22) |
| SF-T-21 | controlled synthetic intervention supports declared mechanism with experiment, no historical claim (FR22) |
| SF-T-22 | dedup finding occurrence but distinct rule and logical entity preserved (FR23/24) |
| SF-T-23 | impacted count partial with incompleteness explanation, unrelated entities untouched (FR24) |
| SF-T-24 | invalid action arbitrary SQL/live endpoint rejected, stale precondition blocked (FR25/26) |
| SF-T-25 | plan candidates with bad authority/dependencies excluded and alternatives ranked (FR26) |
| SF-T-26 | model-only simulation cannot claim actual lab verification (FR27) |
| SF-T-27 | actual fixture ERP/warehouse mismatch baseline; approved missed event retry lab; no live connector (FR28) |
| SF-T-28 | lab recovery repeated idempotently; duplicate event bad alternative fails; unaffected rules pass (FR29/30) |
| SF-T-29 | signed sanitized bundle replay offline no AI; tampering/secret export denied (FR31/36) |
| SF-T-30 | user independently changes synthetic source; fresh read-only verification confirms or unknown gap (FR32) |
| SF-T-31 | keyboard Source→Mapping→Case→Recovery review, no false green (FR33) |
| SF-T-32 | CLI/API/MCP/SDK scopes/approval parity, schedule revoke, unapproved connector rejected (FR34/35/37) |
| SF-T-33 | worker loss/checkpoint retry not duplicated accepted record, backup/reaper, cross-project lab attacks denied (FR38/39) |
| SF-T-34 | clean install Compose/Helm and all certified profiles, signed release and docs (FR40) |

### StateForensicsBench
At least 80 curated scenarios grouped by primary category: 20 exact matches/tolerance expected differences, 15 ambiguous/wrong mappings, 15 pending/late/gap, 20 confirmed mismatches with known supported root mechanism, 10 verified or rejected recovery variants (include negative, idempotency, unsupported source). Locked holdout ≥24 stratified; approved synthetic ERP plus distinct non-ERP order/event fixture. Store ground truth of identity, expected rule, cause where observably supported, allowed actual lab action; do not use same holdout for prompt tuning. Every certified input type, event broker, lab action class has positive/negative contract cases. Public fixtures no real records. Evaluate exact matching precision/recall on declared eligible keys; fuzzy separately reviewed. Definitive mismatches precision/recall scoped; zero false confirmed missing on incomplete feed and ambiguity test suites; zero false LAB_VERIFIED on negative tests. Cause classification on eligible evidence ≥70% correct supported mechanism, abstain separately measured (target not fabricate). For feasible actual lab recovery subset target ≥70% verified corrective plan within budget, exact idempotency/untouched invariants, zero live side effects. Compare baseline SQL key join + simple event replay and rule-only engine vs AI hints with same evidence and budget. Publish correctness, timing, human review count, egress/bytes, queue lag, cost, false alarms, uncovered sources and negative cases; not a universal detection guarantee. 
Performance workload: streaming generator listed NFR-03, report ingest and classify throughput separate from lag windows, backlog drain and p50/p95/p99, CPU/RAM/disk (payload dimensions, rule count, key distribution); local data 1M x2, exact match and group diff measured with source files pinned; fuzzy max candidates/time and blocked counts. Team reference 3 nodes or equivalent declared topology with Kafka/ClickHouse/PG dedicated resources; don't claim results before measured. Read-only verification and backup/recovery drills.

## 13. Deployment, observability and operational readiness

Local sample: `stateforensics doctor`, install Compose (metadata+UI optional, offline CLI DuckDB mode), import `examples/erp-demo` source snapshots and event CSV/JSON, load mapping and invariants, reconcile and inspect suspected gap, simulate lab recovery and export; no source credentials. Team: OIDC/TLS, private storage, connector pool with least-privilege source access, separate lab nodes, Kafka/ClickHouse profile with per-tenant row and query isolation, raw-data retention defaults per §17, internal app logs only normalized IDs. Cluster charts and controlled network/limits; resource planning based on input rate and retention. ClickHouse derived materializations rebuildable from authorized event refs; metadata persistent cursor checkpoint restore drill, reprocessing tested with dedup. Alert on source stale/gap, clock skew, failed parse, queue lag/load shed, unresolved entity and invariant drift, storage quota, lab worker lease, quarantine growth. Untrusted credentials cannot be imported from arbitrary user prompt. Connection test read-only confirms scope before real reads; external account optional, supported live docs explicitly mark verification status. Delete credentials revokes access and stops/suspends schedules; explicit retention/deletion cascade through event projections and embeddings if any. 
Public docs: initial setup, fictional ERP walkthrough, connector/schema/transform examples, OData read limitations, event identity/lateness, mapping/rule authority review, performance/known limits, recovery dry-run meaning and evidence, offline export, disaster recovery, security, API/SDK/MCP config, contributor adapter guide. English primary, Russian UI and quickstart. No customer data or proprietary source public.

## 14. Risks and sources

| Risk | Decision/mitigation |
|---|---|
| Competitors already reconcile data | Prove differentiation with causal evidence + recovery assessment, not matching UI |
| Insufficient history | explicit source gaps/unknown; cannot reconstruct nonexistent facts |
| Authority ambiguity | versioned approved per-field rules and reviewer workflow |
| Unreliable correlation ID and clock | observed vs hypothesized edges, partial order, uncertainty |
| Exact identity impossible | review ambiguous, stable crosswalk, no automatic authoritative merge |
| Source API pagination consistency | capture interval/completeness, respect limits, expose gaps |
| Dedupe drops legitimate repeats | source-specific immutable event ID/offset; conflicts quarantine |
| Replay is model only | separate actual lab verdict, versioned fixture test required |
| Real correction and regulated data risk | no live mutation, no money/messaging side effects, human authorized separate tools |
| Operational overhead and large CDC | local batch first, streaming later, measured caps, derived indexes rebuildable |
| LLM errors, leakage, spend | provider off replay, bounded local/default, typed proposals, no raw data |
| 1C real compatibility unknown | reference legal mock of generic OData, live profile only after permitted test |
 
Primary implementation sources: Debezium source/snapshot privileges and boundaries https://debezium.io/documentation/reference/connectors/postgresql.html ; Kafka https://kafka.apache.org/documentation/ ; OpenLineage https://openlineage.io/ ; OpenTelemetry https://opentelemetry.io/docs/ ; DuckDB https://duckdb.org/docs/ ; Apache Arrow https://arrow.apache.org/docs/ ; ClickHouse https://clickhouse.com/docs/ ; OData https://www.odata.org/documentation/ ; Go Temporal https://docs.temporal.io/develop/go ; MCP https://modelcontextprotocol.io/ . Prior art in §1. Check pin-compatible version and exact connector feature in stage 0 not claim live providers tested. Defaults: synthetic import, local no cloud, exact keys first, no raw cloud; no source without permission. Resource expense, public naming/license, cloud or real data ingestion and live connection require D2 decision.

## 15. Roadmap 0 → full GA

Each stage uses independent SDD feature spec and tests, explicit dependencies, exit gate. Core batch alpha does not cover streaming/recovery final. Evidence-based milestone transitions.

| Stage | Depends | Tasks / deliverables | Exit gate and trace |
|---|---|---|---|
| 0 Research + architecture | none | interview, competitor analysis, benchmark ground truth, source authority model, CSV and event mismatch spike, legal synthetic dataset, pinned tool ADR, Constitution | known mismatch/unknown gap distinguished; root cause evidence assumptions and privacy approved |
| 1 Repo / CI / contracts | 0 | Go, Rust, Python, TS workspace, spec guard, schemas, lint/test, sample docs, dependency lock | clean clone + contract invalid rejected, SD |
| 2 Domain & security | 1 | metadata migrations, project RBAC, policy/approvals, CAS, source secret refs, job states | unauthorized project read denied, immutable spec (FR01/02, T01/02) |
| 3 Batch adapters | 2 | CSV/XLSX/JSON, safe import, SQL read-only consistent snapshot | counts/quarantine/schema/data unchanged (FR03/04, T03/04) |
| 4 API/OData adapter | 3 | pagination, scoped REST/OData fixture, optional legal live setup instructions | missing pages and retry boundary explicit (FR05, T05) |
| 5 Canonical envelope and schema registry | 3/4 | Arrow/JSONL typed normalization, Decimal/time/null, schema history, deterministic mapping | schema mismatch quarantined; versioned transformations (FR08/10/13, T08/10/13) |
| 6 Rust match engine | 5 | exact/composite/crosswalk, bounded candidate blocking, ambiguity review model | key/duplicate ambiguity preserved, deterministic match digest (FR11/12, T11/12) |
| 7 Authority and invariant DSL | 5/6 | typed field authority, tolerance, lifecycle, time rules, reviewer version controls | approved rule vs missing semantic mapping differentiated (FR14/15, T14) |
| 8 Batch reconciliation engine | 6/7 | DuckDB/Arrow streaming batch partitions, compare and finding signatures, logical impacts | deterministic snapshot idempotent result; no ambiguous match (FR17/23/24, T16/22/23) |
| 9 CDC ingestion | 2/5/8 | Debezium source offsets, snapshot boundary, durable checkpoint, dedup and quarantine | restart duplicate doesn't corrupt state, conflicting offset flagged (FR06/09, T06/09) |
| 10 Additional stream connectors/windows | 9 | Kafka/Rabbit independent ingestion and signed webhook, watermarks, lag/gaps, late-event revisions, ClickHouse profile | pending/gap/late distinct, no business-source side effects (FR07/16/18, T07/15/17) |
| 11 Evidence graph | 8/10 | node/edge canonical refs, partial order and timeline, source graph with missing links and cycle handling | timestamp not causation; explicit evidence edge (FR19/20, T18/19) |
| 12 Cause and impact engine | 11/7 | deterministic hypothesis/rule support/conflict and AI structured proposals, missing info, affected scope | eligible case cause supported vs absent unknown, no invented source refs (FR21/22/24/36, T20/21/23) |
| 13 Recovery action typed registry & planner | 8/11/12 | allowlisted action models, dependency/authority/idempotence and alternative search | arbitrary live operation rejected, candidate conflicts blocked (FR25/26, T24/25) |
| 14 Model simulator | 13 | reference state reducer, before/after effect diff, negative and idempotence controls | model-only verdict labeled, no actual claim (FR27, T26) |
| 15 Actual recovery lab | 14 | isolated test services, source synthetic snapshots, mock external effects, replay/compensation and guarded action, verification oracle | original bug state observed, approved recovery passes fresh tests/idempotence; bad alternative fails (FR28–30, T27/28) |
| 16 Case evidence/replay + current verification | 15 | signed sanitized bundle, import/replay, read-only fresh snapshot verification/expiry | independent no-model case replay, no live write/no false post-repair status (FR31/32, T29/30) |
| 17 Public surfaces | 16 | REST/OpenAPI, CLI, Python/TS SDK, MCP, typed jobs and scoped approval | parity/cancel/deny, safe MCP text fallback (FR34/35, T32) |
| 18 UI, schedule and plugins | 17/10 | Mapping/Workbench/Timeline/Recovery/Audit, accessibility, reviewed source adapters and schedule, revoke | complete demo + keyboard, trusted plugins, schedule no implicit writes (FR33/37, T31/32) |
| 19 Team/cluster and ops | 10/15/18 | OIDC, Helm, shared CAS/metadata, stream throughput, separated lab/connector pools, alert/backup/recovery retention | real isolation tests, source checkpoint recovery and backup drill (FR38/39, T33) |
| 20 Full benchmark and certification | 0–19 | 80 cases/holdout, measure throughput and accuracy, live adapter status, security review/pilots, docs and compare prior tools | SF-FR/NFR/T all evidence, negative/unknown gates, no P0/P1 |
| 21 Stable GA | 20 | freeze API/DSL/event bundle v1, signed distribution/SDK/Helm, clean setup, README demos and release support | complete §18/SD and tested matrix, release owner sign-off (FR40, T34) |

Trace: FR29/30 verified in stage 15; FR38 checks at 9/19 and FR39 at 19; all NFR measured across 6/8/10/12/15/16/19/20, reference profiles stage 0. Preliminary effort 36–60 full-time person-weeks solo, ranges depend on source adapters/streaming/actual lab/hardware, recompute stage 6/10/15/19. Don't promise speed or omit security/full verification. User may publish alpha after safe independent batch; final stable only full GA.

---

## 16. Engineering standards, Spec-Driven Development и управление изменениями

### 16.1. Source of truth

Этот документ — Master Product Specification для полного GA. Утверждается владельцем на этапе 0, переносится в `docs/specifications/technical-specification.md` с git revision и checksum. Название и номер редакции документа не являются версией приложения. Все FR/NFR, тестовые группы и этапы, перечисленные как обязательные, относятся к первому стабильному релизу. Alpha, beta и internal RC — промежуточные вехи, а не основания закрыть ТЗ. Новую необязательную функциональность добавлять через RFC только при доказанной ценности; не переносить обязательные требования в backlog без явного изменения Master.

SDD обязателен от первого коммита до GA и для поддержки. Основной dev workflow — GitHub Spec Kit (pin совместимую версию на этапе 0; не runtime dependency). При несовместимости клиента допустимы локальные templates/scripts, сохраняющие тот же процесс. Официальный ориентир: https://github.github.io/spec-kit/quickstart.html и https://github.com/github/spec-kit. Выбирается living-spec модель: спецификация не архивируется после coding, а развивается в git вместе с контрактами.

### 16.2. Project constitution

- Источник ожидаемого поведения — утверждённые contracts и invariants, не текст LLM и не случайно сложившийся код. Неизвестное отмечать UNKNOWN / BLOCKED.
- AI предлагает структурированные решения с provenance; deterministic executor, solver или человек по политике определяет допустимость. Никакого обхода approvals.
- Contract-first: REST/CLI/MCP, схемы, события, plugins, migration compatibility. Генерация SDK из versioned API, не ручное дублирование.
- Test-first для алгоритмов, проверок безопасности, state machines, data integrity и bugfix: Red → Green → Refactor. Для throwaway spikes допустимо исключение с пометкой, не переносить spike в production без review.
- Reproducibility: immutable source, input/seed/version/digest, test environment profile, offline replay where certified. Измеренные результаты отдельно от прогнозов.
- Privacy and security: наименьшие права; secrets не в prompts, telemetry, artifact, source или test fixture. Изоляция проекта, контроль egress, side effects и quotas по умолчанию.
- Не добавлять инфраструктуру ради списка технологий. ADR только при измеренной необходимости, фиксировать ограничения и trade-off.
- Open source: воспроизводимая установка, понятные контракты, sample data с лицензией, документация, отсутствие зависимости от чужого собственного pet project.
- Без fabricated approvals, подгонки thresholds, скрытых изменений scope, молчаливого игнорирования ошибок или выдачи гипотезы за подтверждённый факт.
- Maintainer отвечает за критерии accepted; инструменты CI и агенты не имитируют независимое human approval.

### 16.3. Lifecycle feature

| Шаг | Artifact | Gate |
|---|---|---|
| Constitution | project principles, Master revision | Утверждены scope/границы |
| Specify | `spec.md`, requirement IDs, user scenarios, non-goals | Каждое правило проверяемо, include error/deny/edge cases |
| Clarify | `decisions.md` | Разрешить блокирующие вопросы; default обратимых решений указан |
| Plan | `plan.md`, state model, API/contracts, ADR, threat model | Проектные интерфейсы/версии и отказоустойчивость согласованы |
| Checklist | review checklists | Согласованность, приватность, полнота, измеримость |
| Tasks | `tasks.md`, deps and test IDs | Каждый task имеет результат и проверку, порядок выполнения |
| Analyze | independent consistency check | Нет orphan IDs, конфликтов, неразрешённых критических допущений |
| Implement | tests, source, docs | Red/Green/Refactor; не менять требования задним числом |
| Converge | acceptance evidence, review report | Все gaps превращаются в задачи, а не удаляются из spec |
| Merge | protected PR, CI, trace links | Успешные tests/security checks, approved changes, актуальная документация |

Для каждой крупной части сделать feature folder `specs/NNN-short-name/` со spec/plan/tasks, contracts, checklists, decisions, test-plan, acceptance. В `docs/specifications/requirements.yaml` — stable IDs и source sections; `traceability.yaml` — ID→feature→task→test→PR→release evidence. Runtime evidence хранится в защищённом CAS/CI с checksums и expiry, в git только безопасные ссылки. Статусы planned, specified, ready, implemented, verified, accepted, blocked; состояние accepted требует фактического результата и подтверждения. Изменение spec делает зависимое evidence stale до rerun.

### 16.4. SDD / CI

- `.specify/memory/constitution.md`, `AGENTS.md` (инструкции агентам), `docs/adr/`, `docs/rfcs/`, `specs/`, `scripts/spec/`; `just spec-check`, `just spec-trace`, `just spec-contract-check`, `just spec-release-check`.
- Gate SD-01: Master revision и Constitution до production implementation; draft не считается approved.
- SD-02: 100% обязательных requirement IDs имеют feature и acceptance test/review criterion; no duplicates, no orphan IDs.
- SD-03: готовность feature до coding — spec/clarify/plan/checklist/tasks/analyze; исключение только явно маркированный research spike.
- SD-04: изменения public contracts соответствуют schemas; compatibility and regeneration tests.
- SD-05: failing/regression tests до исправления; проверены positive, negative, missing info, denial.
- SD-06: PR template содержит IDs/spec link/tasks/tests, security impact, contract diff, measured evidence; main protected.
- SD-07: CI check detects missing artifacts, invalid schema, unmapped requirement, stale evidence, unapproved changes; semantic review обязателен дополнительно.
- SD-08: независимый acceptance и review; no skipped failing tests for mandatory scope.
- SD-09: final traceability 100% accepted с фактическими artifacts; no unresolved critical/major gaps.
- SD-10: bug fixes связывать с исходным spec; change behavior requires RFC and test changes before implementation.
- SD-11: AI agent работает в разрешённом scope; не отправляет secret, не создаёт remote PR/release без полномочий.
- SD-12: аудит revision + approvals, возможность повторить CI по pinned checkout и tooling.

Разрешение решений: D0 локальные обратимые детали решает developer; D1 техническая архитектура — spike, benchmark, ADR и review; D2 право доступа, покупка/публикация, лицензия, облачная отправка конфиденциального материала, изменения безопасности, изменение обязательных scope/threshold — отдельное согласование владельца; D3 доказанный blocker — documented evidence и варианты. Независимые готовые задачи продолжаются. Не обещать полное отсутствие вопросов: реальные права, внешние аккаунты, vendor behavior и performance неизвестны до проверки. Не подменять их assumptions.

## 17. Общие эксплуатационные контракты, управление доступом и сопровождение

### 17.1. API и jobs

Все REST endpoints versioned (/v1), JSON schema + OpenAPI и problem+json errors. Общие fields: `request_id`, stable `code` (INVALID_INPUT, POLICY_DENIED, APPROVAL_REQUIRED, CONFLICT, RESOURCE_LIMIT, UNSUPPORTED, INCONCLUSIVE, INTERNAL_ERROR), human message, field errors, correlation ref. Human message не используется как verdict. List pagination cursor opaque, sort deterministic, filter by project. 404 по неизвестному/неразрешённому object as policy; authZ проверяется на каждой сущности/download/SSE. POST создания jobs принимает idempotency key (scope + hash input), одинаковый запрос возвращает logical job, иной body с тем же key — 409. Job state durable and separate from verdict; cancellation и approval idempotent. SSE event id, reconnect cursor, ordered per job; events не доверяют raw payload. Large artifacts stored CAS, metadata DB stores reference, size, hash, classification, ACL. No direct browser object-store credentials. CLI machine-readable output, documented exit codes: 0 operation completed as expected (не значит universal safety), 2 policy/validation/block, 3 known failed condition / unsafe, 4 incomplete/inconclusive/unsupported, 5 infra error; cancellation separate documented signal/128+ convention. All configurable hard limits server-enforced.

### 17.2. MCP, SDK, plugins

MCP server uses official SDK, stdio local first, Streamable HTTP authenticated via tested supported flow; apply server-side project scopes to tools/resources, typed structured outputs, pagination/size cap, jobs return handle, tool errors explicit. No payment, production writes, deployments, account connection or secret exposure by model. Approval belongs to external authenticated reviewer, not a free-text agent instruction. Resource IDs opaque, no arbitrary path/URL. Tool descriptors explain read-only vs effectful lab job; enforce policy independent of hints. Optional embedded MCP Apps only read-only evidence views with text fallback; MCP base client compatibility tested. Python/TS SDK generated or validated from OpenAPI with async job polling and idempotency, no admin token in browser. Document tested host integrations with config examples; no universal claim.

Plugins pinned digest/version, SPDX license, declared capabilities, typed input/output contracts, compatibility preflight, contract suite for normal/denied/timeout/cancel/retry/mismatch/cleanup. Trusted admin installs explicitly; no issue/message-triggered downloads or arbitrary code execution. Untrusted logic runs in sandbox with declared rights and resource quotas. Update cannot silently change execution policy, evidence or supported contract. Publish plugin guide and one third-party-style reference plugin.

### 17.3. Security, storage and operation

Threat model includes untrusted inputs (repo, payload, schema, prompt injection, malformed files, plugin, artifact), guest→host escapes, IDOR, cross-tenant access, credential leakage, replay/double side effect, confused deputy, supply-chain and denial of service. Threat matrix: asset, attacker assumptions, entry, mitigation, verification ID, residual risk. Treat LLM output as untrusted typed data; separate policy/authorization from AI. Parse with limits, sanitize paths, verify digests, reject symlink/traversal, zip bombs, and untrusted commands. Use read-only approved imports and synthetic fixtures; any real sample ingestion is separately approved, minimized, classified, redacted before provider egress, raw restricted buffer expires. No production mutation in supported GA workflow. Local personal mode defaults to loopback; team OIDC plus TLS and scoped service principals. Server-side project membership Owner/Admin/Reviewer/Developer/Operator/Service scoped; operator not automatic data reader. Signed webhook validation and replay protection; OAuth scopes minimal; unavailable external accounts block live certification (contract tests alone not claim live).
 
Execution profiles: trust-level and network policy explicit. Rootless Docker trusted local own material; team workers isolated dedicated Linux machines/sandbox or appropriate hardened runtime, no Docker socket, host mounts/namespaces, arbitrary privileged or direct control-plane creds in guests. Kubernetes namespace alone not security boundary. Build/download from allowed registry through reviewed route separate from experiment; offline with pinned cached inputs as supported. Job CPU, RAM, time, concurrency, model tokens, bytes and storage budgets; cancellation, retries only for idempotent logical operation. Leases and ownership persisted, cleanup and orphan reaper drills. Outbox for state and events, at-least-once delivery with dedup; no claim global exactly-once. 

Retention per project: defaults 30d sanitized evidence, 7d raw quarantined materials if allowed, audit metadata 90d, configurable retention respecting obligations. Delete/revoke applies filesystem/CAS refs, DB, derived artifacts, indexes, eventual backups by expiry. Legal hold with explicit authority and audit; no automatic irreversible wipe outside scope. OIDC/TLS, short-lived session/service credentials, encrypted storage according to deployment profile, rotate secrets, policy version; secrets in approved secret manager not environment dumps. Logs structured OTel trace and correlation ID, counters, durations, queue depth, cancellations, artifact bytes, cost/budgets and verdict rates; no raw sensitive payload or unbounded labels. Alert topics: backlog, lease expiry, data gap/coverage as appropriate, resource limits, provider failures, cleanup and backup. Operator runbook incident response, recovery, access revocation, secret rotate and restore check.

### 17.4. Reliability and deployment lifecycle

Local reference install via Compose without mandatory SaaS, `doctor` command checks versions, memory/disk, runtime, capabilities and permissions. Team profile with persistent PostgreSQL metadata and private S3-compatible CAS, separated API/worker roles; cluster profile where certified with Helm, network policy, secret references, dedicated sandbox worker nodes, scaling and pod disruptions, queues/load shed. PostgreSQL transactions protect metadata state; no distributed consistency assumed outside explicit contracts. CAS creates immutable content digest, reference lifecycle and retention GC with race-safe locks. Migration rehearsal with backups; forward-compatible metadata schema, tested older artifact/contract migrations, rollback or roll-forward plan. Graceful drain on update, no silent loss of outstanding approval/run state. Backup of metadata, configs and evidence according to project policy; optional PITR profile, documented reference RPO≤15 min / RTO≤2h targets verified via drill (not guarantee for arbitrary infra). 
CI: lint, type, unit/property, contract schemas, integration with pinned service images, E2E/negative and threat tests, deterministic replay, license/secret scan/dependency audit, SBOM, docs command smoke, release sign. Untrusted PR workflow never has publish secrets/privileged runner. Required CI checks; test isolation; controlled dedicated security runners. Release: Apache-2.0 proposed, owner approves before publication; SPDX notices, provenance/SBOM, signed OCI/container and downloadable artifacts, exact version compatibility + known limits, reproducible reference install from clean host, independent replay or verification without model. Bundle and container digests verified; don't execute arbitrary imported scripts; public README English, localizations and contributor guide; SECURITY.md, CODE_OF_CONDUCT, CONTRIBUTING, templates, changelog. Patch security fixes, backward-compatible minors, breaking majors with RFC/deprecation/migration; mandatory features not deferred to release after GA.

## 18. Финальная Definition of Done и проектная полнота

- [ ] Master / Constitution / final support matrix approved and all requirement IDs linked to accepted evidence; all original tests and SD gates pass.
- [ ] Все этапы roadmap завершены, no hidden mandatory TODO, no P0/P1. P0: unauthorized access/production change, leak, false safety/proof, corrupted evidence/data, privilege escalation. P1: mandatory supported workflow invalid, incorrect determinism, resource recovery failure, install/replay impossible on certified profile. P2 minor cosmetic/nonblocking documented with issue.
- [ ] Каждый claimed support profile has real positive and negative tests; unsupported modes honestly reported, live-provider compatibility separately marked; release docs exact versions and platform prerequisites.
- [ ] Actual measured benchmark + negative suites + security/ops drills and independent reproducibility demonstrate promised behavior; no fabricated accuracy, cost, stars or time saved.
- [ ] All user surfaces (CLI/API/SDK/MCP and web UI) available, consistent authorized behavior; works independently of other portfolio projects; example walkthrough in README runs from clean setup.
- [ ] Signed release artifacts/checksums, dependency licenses, synthetic/public sample permissions + no private user data, install/upgrade/rollback/migration docs, operator and contributor handbook, security policy are present.
- [ ] Human maintainer approves release and external publication; CI verifies trace; missing rights/hardware/benchmark evidence blocks affected certification.
- [ ] No automatic unapproved irreversible actions. Documented data limits, model limits and scope of proof vs empirical evidence. First 1.0 GA is final target; later patch/minor releases are maintenance or genuinely new optional scope.

Этот текст — полноценная конечная спецификация продукта, но не уже выполненная реализация и не попытка заранее предсказать неизвестные версии библиотек или реальные результаты benchmark. На каждом этапе SDD уточняет технический implementation plan, tests, file paths and exact pinned versions до coding. Если обнаружено противоречие, не переделывать цели молча: использовать предыдущие правила change control. Основные решения о технологии, scope, безусловных ограничениях, контрактах, acceptance и порядке разработки зафиксированы здесь.

## 19. Матрица трассировки обязательных требований (RTM)

Матрица фиксирует основной этап интеграции требования и обязательные тесты из §12; зависимые этапы из §15 также обязательны. Это план проверки, а не утверждение о выполненных тестах. На этапе 1 формируется машиночитаемая RTM (requirement → stage → implementation path → test ID → run artifact → acceptance status); gate RC сверяет её с этой таблицей. При дополнении покрытия новые test ID добавляются без удаления исходных требований. Все NFR должны иметь отдельный воспроизводимый test/benchmark artifact и фактическое измерение на этапе сертификации, а также профиль среды и актуальный статус.

| Requirement ID | Primary implementation stage | Required acceptance tests |
|---|---:|---|
| SF-FR-01 | 2 | SF-T-01 |
| SF-FR-02 | 2 | SF-T-02 |
| SF-FR-03 | 3 | SF-T-03 |
| SF-FR-04 | 3 | SF-T-04 |
| SF-FR-05 | 4 | SF-T-05 |
| SF-FR-06 | 9 | SF-T-06 |
| SF-FR-07 | 10 | SF-T-07 |
| SF-FR-08 | 5 | SF-T-08 |
| SF-FR-09 | 9 | SF-T-06, SF-T-09 |
| SF-FR-10 | 5 | SF-T-10 |
| SF-FR-11 | 6 | SF-T-11 |
| SF-FR-12 | 6 | SF-T-12 |
| SF-FR-13 | 5 | SF-T-08, SF-T-13 |
| SF-FR-14 | 7 | SF-T-13, SF-T-14 |
| SF-FR-15 | 7 | SF-T-14 |
| SF-FR-16 | 10 | SF-T-15 |
| SF-FR-17 | 8 | SF-T-16 |
| SF-FR-18 | 10 | SF-T-17 |
| SF-FR-19 | 11 | SF-T-18 |
| SF-FR-20 | 11 | SF-T-18, SF-T-19 |
| SF-FR-21 | 12 | SF-T-19, SF-T-20 |
| SF-FR-22 | 12 | SF-T-20, SF-T-21 |
| SF-FR-23 | 8 | SF-T-22 |
| SF-FR-24 | 12 | SF-T-22, SF-T-23 |
| SF-FR-25 | 13 | SF-T-24, SF-T-25 |
| SF-FR-26 | 13 | SF-T-24, SF-T-25 |
| SF-FR-27 | 14 | SF-T-26 |
| SF-FR-28 | 15 | SF-T-27 |
| SF-FR-29 | 15 | SF-T-28 |
| SF-FR-30 | 15 | SF-T-28 |
| SF-FR-31 | 16 | SF-T-29 |
| SF-FR-32 | 16 | SF-T-30 |
| SF-FR-33 | 18 | SF-T-31 |
| SF-FR-34 | 17 | SF-T-32 |
| SF-FR-35 | 17 | SF-T-32 |
| SF-FR-36 | 16 | SF-T-29 |
| SF-FR-37 | 18 | SF-T-32 |
| SF-FR-38 | 19 | SF-T-33 |
| SF-FR-39 | 19 | SF-T-33 |
| SF-FR-40 | 21 | SF-T-34 |

Нефункциональные требования SF-NFR-01…22: отдельные stage-20 gates с ID каждого NFR, метрикой/ожидаемым результатом из §5 и тестовым artefact; release review stage-21 не допускает отсутствующих evidence.

Общие требования SD-01…SD-12 (§16) контролируются на каждом feature gate и итоговом RC. Все спецификации публичных протоколов также включаются в RTM (ссылка на контрактную схему и conformance suite).

