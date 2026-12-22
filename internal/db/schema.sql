-- FTP search engine schema. PostgreSQL 14+.
-- Uses FTS (tsvector) + pg_trgm for filename/path search, no ES required.

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE IF NOT EXISTS servers (
    id              BIGSERIAL PRIMARY KEY,
    host            TEXT NOT NULL,
    port            INT NOT NULL DEFAULT 21,
    anonymous_ok    BOOLEAN NOT NULL DEFAULT FALSE,
    banner          TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending',
    file_count      BIGINT NOT NULL DEFAULT 0,
    last_seen_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_crawled_at TIMESTAMPTZ,
    error           TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (host, port)
);
CREATE INDEX IF NOT EXISTS idx_servers_status ON servers (status);
CREATE INDEX IF NOT EXISTS idx_servers_last_crawled ON servers (last_crawled_at NULLS FIRST);

CREATE TABLE IF NOT EXISTS files (
    id          BIGSERIAL PRIMARY KEY,
    server_id   BIGINT NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    filename    TEXT NOT NULL,
    full_path   TEXT NOT NULL,
    size        BIGINT NOT NULL DEFAULT 0,
    modified_at TIMESTAMPTZ,
    is_dir      BOOLEAN NOT NULL DEFAULT FALSE,
    extension   TEXT NOT NULL DEFAULT '',
    search_vector tsvector GENERATED ALWAYS AS (
        to_tsvector('english', coalesce(filename,'') || ' ' || coalesce(full_path,''))
    ) STORED,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (server_id, full_path)
);
CREATE INDEX IF NOT EXISTS idx_files_server ON files (server_id);
CREATE INDEX IF NOT EXISTS idx_files_search ON files USING GIN (search_vector);
CREATE INDEX IF NOT EXISTS idx_files_filename_trgm ON files USING GIN (filename gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_files_path_trgm ON files USING GIN (full_path gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_files_modified ON files (modified_at DESC);
