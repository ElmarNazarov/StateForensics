-- Typed metadata schema (spec §7), data lifecycle (§17.3) and integrity constraints.
--
-- The document table `objects` stays the write path and source of truth (ADR in
-- specs/019-data-lifecycle/decisions.md). This migration adds:
--   * typed, read-only views for the §7 entities stored as documents;
--   * crosswalk_entries, a typed table kept in step with crosswalk revisions by a trigger in
--     the same transaction, with the identity exclusion constraint (one approved logical id
--     per external key and entity type at any instant);
--   * the transactional outbox and its consumer positions;
--   * the signed audit checkpoint behind which audit retention prunes the chain;
--   * typed actor/action columns on audit_events for the access-audit stream.
-- Existing rows are backfilled, so an upgraded database is indistinguishable from a new one.

-- +goose Up
CREATE EXTENSION IF NOT EXISTS btree_gist;

-- A validity bound as the engine reads it: RFC 3339 with an offset, or a date at UTC midnight.
-- Anything else (naive local time, garbage) is NULL: the engine never applies such an entry.
-- +goose StatementBegin
CREATE FUNCTION sf_crosswalk_instant(t text) RETURNS timestamptz LANGUAGE plpgsql STABLE AS $$
BEGIN
    IF t IS NULL OR t = '' THEN
        RETURN NULL;
    ELSIF t ~ '^\d{4}-\d{2}-\d{2}$' THEN
        RETURN (t || 'T00:00:00Z')::timestamptz;
    ELSIF t ~ '^\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})$' THEN
        RETURN t::timestamptz;
    END IF;
    RETURN NULL;
EXCEPTION WHEN others THEN
    RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TABLE crosswalk_entries (
    project_id  text    NOT NULL,
    revision_id text    NOT NULL,
    revision    integer NOT NULL,
    ordinal     integer NOT NULL,
    source      text    NOT NULL,
    namespace   text    NOT NULL DEFAULT '',
    external_id text    NOT NULL,
    logical_id  text    NOT NULL,
    entity_type text    NOT NULL,
    status      text    NOT NULL,
    valid_from  text,
    valid_to    text,
    -- [valid_from, valid_to); NULL when a bound is unreadable (the entry is never applied).
    validity    tstzrange,
    confidence  text,
    review_id   text,
    PRIMARY KEY (project_id, revision_id, ordinal),
    CONSTRAINT crosswalk_active_key EXCLUDE USING gist (
        project_id WITH =, revision_id WITH =, source WITH =, namespace WITH =, external_id WITH =, entity_type WITH =, validity WITH &&
    ) WHERE (status = 'approved' AND entity_type <> '' AND validity IS NOT NULL)
);
CREATE INDEX crosswalk_entries_logical ON crosswalk_entries (project_id, logical_id);

-- +goose StatementBegin
CREATE FUNCTION sf_sync_crosswalk() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP IN ('UPDATE', 'DELETE') THEN
        DELETE FROM crosswalk_entries WHERE project_id = OLD.project_id AND revision_id = OLD.id;
    END IF;
    IF TG_OP IN ('INSERT', 'UPDATE') THEN
        INSERT INTO crosswalk_entries (project_id, revision_id, revision, ordinal, source, namespace, external_id, logical_id,
                                       entity_type, status, valid_from, valid_to, validity, confidence, review_id)
        SELECT NEW.project_id, NEW.id, coalesce((NEW.doc->>'revision')::integer, 0), e.ord::integer,
               coalesce(e.v->>'source', ''), coalesce(e.v->>'namespace', ''), coalesce(e.v->>'externalId', ''),
               coalesce(e.v->>'logicalId', ''),
               CASE WHEN strpos(coalesce(e.v->>'logicalId', ''), ':') > 0 THEN split_part(e.v->>'logicalId', ':', 1) ELSE '' END,
               coalesce(e.v->>'status', ''), e.v->>'validFrom', e.v->>'validTo',
               CASE
                   WHEN (nullif(e.v->>'validFrom', '') IS NOT NULL AND sf_crosswalk_instant(e.v->>'validFrom') IS NULL)
                     OR (nullif(e.v->>'validTo', '') IS NOT NULL AND sf_crosswalk_instant(e.v->>'validTo') IS NULL) THEN NULL
                   WHEN sf_crosswalk_instant(e.v->>'validTo') IS NOT NULL AND sf_crosswalk_instant(e.v->>'validFrom') IS NOT NULL
                     AND sf_crosswalk_instant(e.v->>'validTo') <= sf_crosswalk_instant(e.v->>'validFrom') THEN 'empty'::tstzrange
                   ELSE tstzrange(sf_crosswalk_instant(e.v->>'validFrom'), sf_crosswalk_instant(e.v->>'validTo'), '[)')
               END,
               e.v->>'confidence', e.v->>'reviewId'
        FROM jsonb_array_elements(coalesce(NEW.doc->'entries', '[]'::jsonb)) WITH ORDINALITY AS e(v, ord);
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER objects_crosswalk_sync AFTER INSERT OR UPDATE ON objects
    FOR EACH ROW WHEN (NEW.kind = 'crosswalk') EXECUTE FUNCTION sf_sync_crosswalk();
CREATE TRIGGER objects_crosswalk_drop AFTER DELETE ON objects
    FOR EACH ROW WHEN (OLD.kind = 'crosswalk') EXECUTE FUNCTION sf_sync_crosswalk();

-- Backfill from existing crosswalk revisions (fails the upgrade on a revision that breaks
-- the identity constraint: such data must be corrected before upgrading).
INSERT INTO crosswalk_entries (project_id, revision_id, revision, ordinal, source, namespace, external_id, logical_id,
                               entity_type, status, valid_from, valid_to, validity, confidence, review_id)
SELECT o.project_id, o.id, coalesce((o.doc->>'revision')::integer, 0), e.ord::integer,
       coalesce(e.v->>'source', ''), coalesce(e.v->>'namespace', ''), coalesce(e.v->>'externalId', ''), coalesce(e.v->>'logicalId', ''),
       CASE WHEN strpos(coalesce(e.v->>'logicalId', ''), ':') > 0 THEN split_part(e.v->>'logicalId', ':', 1) ELSE '' END,
       coalesce(e.v->>'status', ''), e.v->>'validFrom', e.v->>'validTo',
       CASE
           WHEN (nullif(e.v->>'validFrom', '') IS NOT NULL AND sf_crosswalk_instant(e.v->>'validFrom') IS NULL)
             OR (nullif(e.v->>'validTo', '') IS NOT NULL AND sf_crosswalk_instant(e.v->>'validTo') IS NULL) THEN NULL
           WHEN sf_crosswalk_instant(e.v->>'validTo') IS NOT NULL AND sf_crosswalk_instant(e.v->>'validFrom') IS NOT NULL
             AND sf_crosswalk_instant(e.v->>'validTo') <= sf_crosswalk_instant(e.v->>'validFrom') THEN 'empty'::tstzrange
           ELSE tstzrange(sf_crosswalk_instant(e.v->>'validFrom'), sf_crosswalk_instant(e.v->>'validTo'), '[)')
       END,
       e.v->>'confidence', e.v->>'reviewId'
FROM objects o, jsonb_array_elements(coalesce(o.doc->'entries', '[]'::jsonb)) WITH ORDINALITY AS e(v, ord)
WHERE o.kind = 'crosswalk';

-- Transactional outbox (§17.3): written in the same transaction as the state it announces;
-- consumers read after their acknowledged position (at-least-once) and dedup by id.
CREATE TABLE outbox (
    id         bigserial   PRIMARY KEY,
    project_id text        NOT NULL,
    topic      text        NOT NULL,
    key        text        NOT NULL,
    payload    jsonb       NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX outbox_project ON outbox (project_id, id);
CREATE TABLE outbox_consumers (
    consumer text   PRIMARY KEY,
    position bigint NOT NULL
);

-- Signed checkpoint behind which audit retention pruned the head of the chain (one row).
CREATE TABLE audit_checkpoint (
    id  integer PRIMARY KEY CHECK (id = 1),
    doc jsonb   NOT NULL
);

ALTER TABLE audit_events
    ADD COLUMN actor  text GENERATED ALWAYS AS (doc->>'actor') STORED,
    ADD COLUMN action text GENERATED ALWAYS AS (doc->>'action') STORED;
CREATE INDEX audit_project_action ON audit_events (project_id, action, seq);

-- Typed read views over the document store. Columns follow the §7 entity names; the
-- documents remain authoritative (writes go through the store, never through these views).
CREATE VIEW projects AS
SELECT id, doc->>'name' AS name, doc->>'created_by' AS created_by, (doc->>'created_at')::timestamptz AS created_at,
       (doc->'retention'->>'sanitized_days')::integer AS sanitized_days, (doc->'retention'->>'raw_days')::integer AS raw_days,
       (doc->'retention'->>'audit_days')::integer AS audit_days, coalesce((doc->'retention'->>'legal_hold')::boolean, false) AS legal_hold,
       doc->'retention'->>'legal_hold_by' AS legal_hold_by, doc->>'ai_provider' AS ai_provider
FROM objects WHERE kind = 'project';

CREATE VIEW memberships AS
SELECT project_id, doc->>'subject' AS subject, doc->>'role' AS role, (doc->>'created_at')::timestamptz AS created_at
FROM objects WHERE kind = 'membership';

CREATE VIEW source_connections AS
SELECT project_id, id, doc->'spec'->>'sourceId' AS source_id, doc->'spec'->>'adapter' AS adapter, doc->'spec'->'scope' AS scope,
       doc->'spec'->>'secretRef' AS secret_ref, doc->'spec'->>'schemaVersion' AS schema_version, doc->>'adapter_version' AS adapter_version,
       doc->>'spec_hash' AS spec_hash, doc->>'state' AS state, doc->>'completeness' AS completeness,
       coalesce((doc->>'approved')::boolean, false) AS approved, coalesce((doc->>'revoked')::boolean, false) AS revoked,
       doc->>'watermark' AS watermark, (doc->>'created_at')::timestamptz AS created_at, (doc->>'updated_at')::timestamptz AS updated_at
FROM objects WHERE kind = 'source';

CREATE VIEW schema_versions AS
SELECT DISTINCT project_id, doc->'spec'->>'sourceId' AS source_id, doc->'spec'->>'schemaVersion' AS schema_version
FROM objects WHERE kind = 'source' AND coalesce(doc->'spec'->>'schemaVersion', '') <> '';

CREATE VIEW checkpoints AS
SELECT project_id, id, doc->>'source_id' AS source_id, doc->>'partition' AS partition, doc->>'cursor' AS cursor,
       doc->>'snapshot_version' AS snapshot_version, doc->>'commit_boundary' AS commit_boundary, (doc->>'seq')::bigint AS seq,
       (doc->>'committed_at')::timestamptz AS committed_at
FROM objects WHERE kind = 'checkpoint';

CREATE VIEW watermarks AS
SELECT project_id, id AS source_ref, doc->'spec'->>'sourceId' AS source_id, doc->>'watermark' AS watermark,
       doc->>'history_purged_until' AS history_purged_until
FROM objects WHERE kind = 'source';

CREATE VIEW ingest_batches AS
SELECT project_id, id, doc->>'source_id' AS source_id, (doc->>'revision')::integer AS revision, doc->>'method' AS method,
       (doc->>'count')::integer AS count, (doc->>'accepted')::integer AS accepted, (doc->>'quarantined')::integer AS quarantined,
       doc->>'input_digest' AS input_digest, doc->'boundary' AS boundary
FROM objects WHERE kind = 'batch';

CREATE VIEW quarantine_refs AS
SELECT project_id, id, doc->>'source_id' AS source_id, doc->>'batch_id' AS batch_id, doc->>'reason' AS reason,
       doc->>'raw_digest' AS raw_digest, doc->>'raw_ref' AS raw_ref, (doc->>'expires_at')::timestamptz AS expires_at
FROM objects WHERE kind = 'quarantine';

CREATE VIEW artifacts AS
SELECT project_id, id, doc->>'digest' AS digest, doc->>'classification' AS classification, (doc->>'bytes')::bigint AS bytes,
       doc->>'kind' AS artifact_kind, (doc->>'expires_at')::timestamptz AS expires_at, (doc->>'created_at')::timestamptz AS created_at
FROM objects WHERE kind = 'artifact';

CREATE VIEW findings AS
SELECT project_id, id, doc->>'reconciliation_id' AS reconciliation_id, doc->>'logical_id' AS logical_id, doc->>'entity_type' AS entity_type,
       doc->>'rule_id' AS rule_id, (doc->>'rule_version')::integer AS rule_version, (doc->>'revision')::integer AS revision,
       doc->>'signature' AS signature, doc->>'category' AS category, doc->>'status' AS status, doc->>'severity' AS severity,
       coalesce((doc->>'superseded')::boolean, false) AS superseded, doc->>'superseded_by' AS superseded_by,
       (doc->>'created_at')::timestamptz AS created_at
FROM objects WHERE kind = 'finding';

-- One row per stored finding record: every reconciliation in which a signature occurred.
CREATE VIEW finding_occurrences AS
SELECT project_id, doc->>'signature' AS signature, id AS finding_id, doc->>'reconciliation_id' AS reconciliation_id,
       (doc->>'revision')::integer AS revision, doc->>'category' AS category, (doc->>'created_at')::timestamptz AS observed_at
FROM objects WHERE kind = 'finding';

CREATE VIEW approvals AS
SELECT project_id, id, doc->>'subject_kind' AS subject_kind, doc->>'subject_id' AS subject_id, doc->>'input_hash' AS input_hash,
       doc->>'reviewer' AS reviewer, doc->>'decision' AS decision, doc->>'scope' AS scope,
       (doc->>'expires_at')::timestamptz AS expires_at, (doc->>'created_at')::timestamptz AS created_at
FROM objects WHERE kind = 'approval';

CREATE VIEW schedules AS
SELECT project_id, id, doc->>'ruleset_id' AS ruleset_id, (doc->>'interval_seconds')::integer AS interval_seconds,
       (doc->>'budget_runs')::integer AS budget_runs, (doc->>'runs_used')::integer AS runs_used,
       coalesce((doc->>'approved')::boolean, false) AS approved, doc->>'approved_by' AS approved_by,
       coalesce((doc->>'revoked')::boolean, false) AS revoked, (doc->>'next_run')::timestamptz AS next_run, doc->>'signature' AS signature
FROM objects WHERE kind = 'schedule';

CREATE VIEW jobs AS
SELECT doc->>'project_id' AS project_id, id, doc->>'kind' AS kind, doc->>'state' AS state, (doc->>'attempts')::integer AS attempts,
       doc->>'lease_owner' AS lease_owner, (doc->>'created_at')::timestamptz AS created_at, (doc->>'updated_at')::timestamptz AS updated_at
FROM objects WHERE kind = 'job' AND project_id = '_global';

CREATE VIEW worker_leases AS
SELECT name, owner, expires FROM leases;

-- +goose Down
DROP VIEW worker_leases;
DROP VIEW jobs;
DROP VIEW schedules;
DROP VIEW approvals;
DROP VIEW finding_occurrences;
DROP VIEW findings;
DROP VIEW artifacts;
DROP VIEW quarantine_refs;
DROP VIEW ingest_batches;
DROP VIEW watermarks;
DROP VIEW checkpoints;
DROP VIEW schema_versions;
DROP VIEW source_connections;
DROP VIEW memberships;
DROP VIEW projects;
DROP INDEX audit_project_action;
ALTER TABLE audit_events DROP COLUMN action, DROP COLUMN actor;
DROP TABLE audit_checkpoint;
DROP TABLE outbox_consumers;
DROP TABLE outbox;
DROP TRIGGER objects_crosswalk_drop ON objects;
DROP TRIGGER objects_crosswalk_sync ON objects;
DROP FUNCTION sf_sync_crosswalk();
DROP TABLE crosswalk_entries;
DROP FUNCTION sf_crosswalk_instant(text);
