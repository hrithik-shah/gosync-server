-- Phase 2: file content (api/PROTOCOL.md §10).

-- +goose Up

-- Each distinct content stored, once, whichever libraries hold it.
-- storage_key is unique per upload ("sha256/ab/<hash>/<uuid>"), so
-- collecting an old copy can never delete a newer upload of the same hash.
-- Invariant: a row exists only while its object does (objects are written
-- before the row and deleted after it).
CREATE TABLE blobs (
    hash         text        PRIMARY KEY CHECK (hash ~ '^[0-9a-f]{64}$'),
    size         bigint      NOT NULL CHECK (size >= 0),
    storage_key  text        NOT NULL UNIQUE,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now()
);

-- Content a library may use: a library gets a hash only by uploading the
-- bytes itself (PROTOCOL.md §10.2). Rows no version uses are collected
-- once last_used_at is older than the grace period.
CREATE TABLE library_blobs (
    library_id   uuid        NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
    hash         text        NOT NULL REFERENCES blobs (hash),
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (library_id, hash)
);
CREATE INDEX library_blobs_hash_idx ON library_blobs (hash);
CREATE INDEX library_blobs_last_used_at_idx ON library_blobs (last_used_at);

-- A version's manifest: its content as an ordered list of chunks. Phase 2
-- writes one chunk per version, the whole file; Phase 4 splits files
-- without changing this table. Versions from before Phase 2 have none.
-- The foreign key to blobs is a safety net: content a version uses can't
-- be collected.
CREATE TABLE version_chunks (
    version_id uuid   NOT NULL REFERENCES file_versions (id) ON DELETE CASCADE,
    idx        int    NOT NULL CHECK (idx >= 0),
    chunk_hash text   NOT NULL REFERENCES blobs (hash),
    start      bigint NOT NULL CHECK (start >= 0), -- offset in the file
    size       bigint NOT NULL CHECK (size >= 0),
    PRIMARY KEY (version_id, idx)
);
CREATE INDEX version_chunks_chunk_hash_idx ON version_chunks (chunk_hash);

-- Total size of the distinct content in library_blobs (PROTOCOL.md §10.5).
ALTER TABLE libraries ADD COLUMN bytes_used bigint NOT NULL DEFAULT 0 CHECK (bytes_used >= 0);

-- +goose Down

ALTER TABLE libraries DROP COLUMN bytes_used;
DROP TABLE version_chunks;
DROP TABLE library_blobs;
DROP TABLE blobs;
