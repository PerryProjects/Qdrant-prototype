-- Desired state of the database. This file is the single source of truth: `task db:diff` lets Atlas
-- derive the next versioned migration (db/migrations) from it, and `task gen:db` generates the gorm
-- models and typed queries from the migrated database.

CREATE TABLE users (
    id            uuid PRIMARY KEY,
    email         text        NOT NULL,                 -- stored lower-case
    password_hash text        NOT NULL,
    role          text        NOT NULL CHECK (role IN ('admin', 'user')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    disabled_at   timestamptz
);
CREATE UNIQUE INDEX users_email_key ON users (email);

CREATE TABLE refresh_tokens (
    id          uuid PRIMARY KEY,
    user_id     uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash  text        NOT NULL,                   -- hex SHA-256 of the opaque token
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    revoked_at  timestamptz,
    replaced_by uuid
);
CREATE UNIQUE INDEX refresh_tokens_token_hash_key ON refresh_tokens (token_hash);
CREATE INDEX refresh_tokens_user_idx    ON refresh_tokens (user_id);
CREATE INDEX refresh_tokens_expires_idx ON refresh_tokens (expires_at);

CREATE TABLE images (
    id           uuid PRIMARY KEY,
    owner_id     uuid REFERENCES users (id) ON DELETE SET NULL,
    s3_key       text        NOT NULL,
    filename     text        NOT NULL DEFAULT '',
    content_type text        NOT NULL DEFAULT '',
    size_bytes   bigint      NOT NULL DEFAULT 0,
    status       text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'indexed', 'failed')),
    model        text        NOT NULL DEFAULT '',       -- embedding model of the vector currently in Qdrant
    error        text        NOT NULL DEFAULT '',       -- last failure reason when status = 'failed'
    created_at   timestamptz NOT NULL DEFAULT now(),
    indexed_at   timestamptz,
    queued_at    timestamptz                            -- last time the housekeeping re-queued it (stuck pending images)
);
CREATE UNIQUE INDEX images_s3_key_key ON images (s3_key);
-- the housekeeping's search for pending images whose job never arrived
CREATE INDEX images_pending_idx ON images (created_at) WHERE status = 'pending';
-- keyset pagination of a user's library view (every user sees only their own images)
CREATE INDEX images_owner_created_idx ON images (owner_id, created_at DESC, id DESC);

-- Fixed-window request counters shared by all API replicas (login/refresh rate limit). The window comes from the
-- database clock (the default), so replicas with skewed clocks still agree.
CREATE TABLE rate_limits (
    key          text        NOT NULL,
    window_start timestamptz NOT NULL DEFAULT date_trunc('minute', now()),
    hits         integer     NOT NULL,
    PRIMARY KEY (key, window_start)
);
