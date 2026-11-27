CREATE TABLE images (
    id           uuid PRIMARY KEY,
    s3_key       text NOT NULL UNIQUE,
    filename     text,
    content_type text,
    size_bytes   bigint,
    status       text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'indexed', 'failed')),
    model        text,          -- embedding model of the vector currently in Qdrant
    error        text,          -- last failure reason when status = 'failed'
    created_at   timestamptz NOT NULL DEFAULT now(),
    indexed_at   timestamptz
);

CREATE INDEX images_status_idx ON images (status);
