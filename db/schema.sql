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

-- Groups of similar e-mail templates, found by clustering their vectors (`imgsearch templates analyse` replaces them).
CREATE TABLE template_groups (
    id    integer PRIMARY KEY,                           -- 1 = the largest group
    label text    NOT NULL,                              -- the most telling categories of its members
    size  integer NOT NULL
);

-- Marketing e-mail templates, shared by all users (imported from a crawl with `imgsearch templates import`). Only what
-- search and the chat need is kept: no submitter names, notes or raw HTML, and e-mail addresses in the text are masked.
CREATE TABLE email_templates (
    id                uuid PRIMARY KEY,                  -- the crawl's ID, so a re-import updates the row
    slug              text        NOT NULL DEFAULT '',
    subject           text        NOT NULL DEFAULT '',
    preheader         text        NOT NULL DEFAULT '',
    company           text        NOT NULL DEFAULT '',
    body              text        NOT NULL DEFAULT '',   -- plain text of the e-mail
    first_cta         text        NOT NULL DEFAULT '',
    summary           text        NOT NULL DEFAULT '',
    primary_category  text        NOT NULL DEFAULT '',
    categories        jsonb       NOT NULL DEFAULT '[]', -- JSON arrays of strings
    tags              jsonb       NOT NULL DEFAULT '[]',
    tonality          jsonb       NOT NULL DEFAULT '[]',
    target_audience   text        NOT NULL DEFAULT '',
    published_at      timestamptz,
    source_screenshot text        NOT NULL DEFAULT '',   -- URL of the desktop screenshot in the crawl
    screenshot_key    text        NOT NULL DEFAULT '',   -- its copy in our object store; '' until copied
    status            text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'indexed', 'failed')),
    text_model        text        NOT NULL DEFAULT '',   -- models of the vectors in Qdrant
    image_model       text        NOT NULL DEFAULT '',
    error             text        NOT NULL DEFAULT '',
    imported_at       timestamptz NOT NULL DEFAULT now(),
    indexed_at        timestamptz,
    -- written by `imgsearch templates analyse` from the vectors (NULL until it ran):
    group_id          integer REFERENCES template_groups (id) ON DELETE SET NULL,
    group_score       real,                              -- cosine to the group's centre; typical members first
    duplicate_group   uuid,                              -- the same for all near-duplicates: the oldest one's ID
    duplicate_score   real                               -- similarity to the closest other member of that group
);
-- the indexer's search for templates that still need vectors or a copy of their screenshot
CREATE INDEX email_templates_unindexed_idx ON email_templates (id)
    WHERE status <> 'indexed' OR (screenshot_key = '' AND source_screenshot <> '');
CREATE INDEX email_templates_group_idx ON email_templates (group_id, group_score DESC) WHERE group_id IS NOT NULL;
CREATE INDEX email_templates_duplicate_idx ON email_templates (duplicate_group) WHERE duplicate_group IS NOT NULL;

-- Boards collect templates and images, e.g. for a campaign. Every user has one favourites board. A shared board can
-- be read by every signed-in user who has its link (including the owner's images on it); only the owner changes it.
CREATE TABLE boards (
    id         uuid PRIMARY KEY,
    owner_id   uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name       text        NOT NULL,
    favorites  boolean     NOT NULL DEFAULT false,
    shared     boolean     NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX boards_favorites_idx ON boards (owner_id) WHERE favorites;
CREATE INDEX boards_owner_idx ON boards (owner_id, created_at);

-- What is on a board: a template or an image (no foreign key, as it is one of two tables; reads drop missing ones).
CREATE TABLE board_items (
    board_id uuid        NOT NULL REFERENCES boards (id) ON DELETE CASCADE,
    kind     text        NOT NULL CHECK (kind IN ('template', 'image')),
    item_id  uuid        NOT NULL,
    added_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (board_id, kind, item_id)
);
