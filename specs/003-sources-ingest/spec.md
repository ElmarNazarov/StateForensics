---
status: verified
---
# 003 Read-only sources and ingestion ledger

Status: see `specs/revision-manifest.json`.

## Scope

SourceSpec v1, read-only adapters (files, SQL, REST/OData, Debezium, Kafka, RabbitMQ mirror, webhooks, OTLP), checkpoints, gaps and quarantine. Also: deterministic entity type routing, the source lifecycle, four-eyes source approval, schema version history with reviewed revisions, the restricted quarantine raw buffer and reprocessing, SQL snapshot dedup with membership manifests, declared CSV encodings, the configurable reconciliation event budget and per-project ingest quotas with refusal, backpressure and quota gaps (see `decisions.md`).

## Requirements

- **SF-FR-02** — Source registry  
  Acceptance: source_id, capability, schema version, scope, cursor, field classifications, test adapter version
- **SF-FR-03** — Batch import  
  Acceptance: CSV/XLSX/JSON rows safely parsed, invalid quarantined, hash+counts, source unchanged
- **SF-FR-04** — SQL snapshot  
  Acceptance: approved read-only transaction/snapshot boundaries, schema/profile preserved
- **SF-FR-05** — REST/OData import  
  Acceptance: scoped pagination, retry/idempotence, version mapping, incremental tokens and failures
- **SF-FR-06** — CDC ingestion  
  Acceptance: Debezium events offsets/tx metadata stored; snapshot and streaming boundary explicit
- **SF-FR-07** — Kafka/RabbitMQ/webhook evidence  
  Acceptance: approved independent reader/fixture, event keys and partial order, signed webhook/malformed deny
- **SF-FR-09** — Dedup and replay offsets  
  Acceptance: logical exact event ID and source partition offset, retain conflicts, stale/gap detection
- **SF-FR-10** — Schema history  
  Acceptance: version store/compat rules, unknown payload quarantined, no silent reinterpretation
- **SF-NFR-09** — Source lag/gap detects and quarantine; no false missing based on incomplete feed
- **SF-NFR-10** — At-least-once with idempotent per-source event handling; same offset/fingerprint conflict quarantined
- **SF-T-02** — unsupported connector source scope rejected, credential never in evidence (FR02)
- **SF-T-03** — malformed CSV/JSON/XLSX/zip and formula export safe, quarantine verified (FR03)
- **SF-T-04** — approved SQL snapshot consistent boundary, original never changed (FR04)
- **SF-T-05** — OData pagination/token retry, missing page explicit gap, read only (FR05)
- **SF-T-06** — Debezium snapshot→stream boundary, restart duplicate event dedup (FR06/09)
- **SF-T-07** — Kafka/Rabbit approved reader and signed webhook no business ack/mutation (FR07)
- **SF-T-09** — same offset different digest conflicting input quarantines (FR09)
- **SF-T-10** — unknown schema version blocks comparison (FR10)

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands (CONTRIBUTING.md hard rules).

## Readiness

Feature readiness before coding (SD-03); `just spec-check` verifies every ticked item.

- [x] Specify — this file lists the requirement IDs, scope and non-goals
- [x] Clarify — blocking questions are resolved in `decisions.md` (or none were raised)
- [x] Plan — `plan.md`
- [x] Checklist — review checklist (`checklists.md` where present, otherwise this list)
- [x] Tasks — `tasks.md`
- [x] Test plan — `test-plan.md` names the acceptance tests
- [x] Acceptance — `acceptance.md`
- [x] Analyze — `just spec-check` passes (no orphan IDs, references resolve)
