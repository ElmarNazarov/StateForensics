-- Signed audit head anchors (§11, SF-NFR-15). The audit hash chain is tamper-evident only
-- against someone who cannot write this database: with write access every event can be
-- edited and every later hash recomputed. The service periodically signs the chain head
-- with the deployment's Ed25519 key, which the database never holds, and stores the anchor
-- here; verification checks the chain against the anchors.

-- +goose Up
CREATE TABLE audit_anchors (
    id         bigserial   PRIMARY KEY,
    seq        bigint      NOT NULL,
    doc        jsonb       NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_anchors_seq ON audit_anchors (seq);

-- +goose Down
DROP TABLE audit_anchors;
