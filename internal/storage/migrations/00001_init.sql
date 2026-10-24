-- +goose Up
CREATE TABLE objects (
    kind        text        NOT NULL,
    project_id  text        NOT NULL,
    id          text        NOT NULL,
    doc         jsonb       NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (kind, project_id, id)
);
CREATE INDEX objects_kind_project_updated ON objects (kind, project_id, updated_at);
CREATE INDEX objects_state ON objects (kind, project_id, (doc->>'state'));
CREATE INDEX objects_status ON objects (kind, project_id, (doc->>'status'));

CREATE TABLE events (
    seq            bigserial   PRIMARY KEY,
    project_id     text        NOT NULL,
    source         text        NOT NULL,
    partition      text        NOT NULL,
    "offset"       text,
    event_id       text        NOT NULL,
    content_digest text        NOT NULL,
    digest         text        NOT NULL,
    entity_type    text        NOT NULL,
    observed_time  text        NOT NULL,
    batch_id       text        NOT NULL,
    redelivery     boolean     NOT NULL DEFAULT false,
    doc            jsonb       NOT NULL
);
-- One logical event per source event id; one delivery per partition offset.
CREATE UNIQUE INDEX events_event_id ON events (project_id, source, event_id) WHERE NOT redelivery;
CREATE UNIQUE INDEX events_offset ON events (project_id, source, partition, "offset") WHERE "offset" IS NOT NULL;
CREATE INDEX events_project_seq ON events (project_id, seq);

CREATE TABLE leases (
    name     text PRIMARY KEY,
    owner    text NOT NULL,
    expires  timestamptz NOT NULL
);

CREATE TABLE audit_events (
    seq        bigserial PRIMARY KEY,
    project_id text NOT NULL,
    doc        jsonb NOT NULL,
    hash       text NOT NULL
);
CREATE INDEX audit_project ON audit_events (project_id, seq);

CREATE TABLE idempotency (
    scope      text NOT NULL,
    key        text NOT NULL,
    input_hash text NOT NULL,
    job_id     text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (scope, key)
);

-- +goose Down
DROP TABLE idempotency;
DROP TABLE audit_events;
DROP TABLE leases;
DROP TABLE events;
DROP TABLE objects;
