-- Phase 0 schema. See DEVELOPMENT_PLAN.md §0.1 (in the gosync repo) and api/PROTOCOL.md §1.
--
-- A library is the unit of sync: it owns one root directory, one event
-- sequence (event_seq) and one Merkle root (its root directory's hash).

-- +goose Up

CREATE TABLE users (
    id            uuid        PRIMARY KEY,
    name          text        NOT NULL,
    email         text        NOT NULL UNIQUE, -- stored lowercased by the service
    password_hash text        NOT NULL,
    role          text        NOT NULL DEFAULT 'USER',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

-- Refresh tokens are opaque random strings; only their SHA-256 is stored.
CREATE TABLE refresh_tokens (
    id         uuid        PRIMARY KEY,
    user_id    uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash text        NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX refresh_tokens_user_id_idx ON refresh_tokens (user_id);

CREATE TABLE libraries (
    id               uuid        PRIMARY KEY,
    name             text        NOT NULL CHECK (name <> ''),
    -- Last seq handed out. Writers allocate with
    -- UPDATE libraries SET event_seq = event_seq + n ... RETURNING event_seq,
    -- which also serializes writes to the library (PROTOCOL.md §3.1).
    event_seq        bigint      NOT NULL DEFAULT 0 CHECK (event_seq >= 0),
    -- Oldest seq still stored; advanced by event pruning (PROTOCOL.md §3.4).
    min_retained_seq bigint      NOT NULL DEFAULT 1 CHECK (min_retained_seq >= 1),
    created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE library_members (
    library_id uuid        NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
    user_id    uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role       text        NOT NULL CHECK (role IN ('owner', 'writer', 'reader')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (library_id, user_id)
);
CREATE INDEX library_members_user_id_idx ON library_members (user_id);

CREATE TABLE devices (
    id           uuid        PRIMARY KEY, -- client-generated
    user_id      uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         text        NOT NULL CHECK (name <> ''),
    platform     text        NOT NULL CHECK (platform IN ('macos', 'ios', 'web', 'cli', 'other')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz,
    revoked_at   timestamptz
);
CREATE INDEX devices_user_id_idx ON devices (user_id);

-- How far each device has applied each library (PUT /devices/{id}/sync-state).
CREATE TABLE device_sync_states (
    device_id  uuid        NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
    library_id uuid        NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
    acked_seq  bigint      NOT NULL CHECK (acked_seq >= 0),
    root_hash  text        NOT NULL CHECK (root_hash ~ '^[0-9a-f]{64}$'),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, library_id)
);

-- Directories are mutable rows; their history lives in the event log.
-- The library root is the one directory with parent_id NULL and name ''.
CREATE TABLE directories (
    id          uuid        PRIMARY KEY, -- client-generated
    library_id  uuid        NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
    parent_id   uuid,
    name        text        NOT NULL,
    merkle_hash text        NOT NULL CHECK (merkle_hash ~ '^[0-9a-f]{64}$'),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_seq bigint      NOT NULL DEFAULT 0,
    deleted_at  timestamptz,
    -- seq of the event that deleted it; restore brings back exactly the
    -- subtree tombstoned by that event.
    deleted_seq bigint,
    UNIQUE (id, library_id),
    -- A parent must be in the same library. (MATCH SIMPLE skips the check
    -- for the root, whose parent_id is NULL.)
    FOREIGN KEY (parent_id, library_id) REFERENCES directories (id, library_id),
    CHECK ((parent_id IS NULL) = (name = '')),
    CHECK ((deleted_at IS NULL) = (deleted_seq IS NULL)),
    CHECK (parent_id IS NOT NULL OR deleted_at IS NULL) -- the root is never deleted
);
CREATE UNIQUE INDEX directories_one_root_per_library ON directories (library_id) WHERE parent_id IS NULL;
CREATE UNIQUE INDEX directories_live_name ON directories (parent_id, name) WHERE deleted_at IS NULL;

-- Name and placement are on the identity row; content is on file_versions.
CREATE TABLE files (
    id          uuid        PRIMARY KEY, -- client-generated
    library_id  uuid        NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
    parent_id   uuid        NOT NULL,
    name        text        NOT NULL CHECK (name <> ''),
    merkle_hash text        NOT NULL CHECK (merkle_hash ~ '^[0-9a-f]{64}$'),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_seq bigint      NOT NULL DEFAULT 0,
    deleted_at  timestamptz,
    deleted_seq bigint,
    FOREIGN KEY (parent_id, library_id) REFERENCES directories (id, library_id),
    CHECK ((deleted_at IS NULL) = (deleted_seq IS NULL))
);
CREATE INDEX files_library_id_idx ON files (library_id);
CREATE UNIQUE INDEX files_live_name ON files (parent_id, name) WHERE deleted_at IS NULL;

-- Immutable content versions. Together with file_version_parents they form
-- a DAG per file (PROTOCOL.md §2).
CREATE TABLE file_versions (
    id           uuid        PRIMARY KEY, -- client-generated
    file_id      uuid        NOT NULL REFERENCES files (id) ON DELETE CASCADE,
    size         bigint      NOT NULL CHECK (size >= 0),
    content_hash text        NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    mtime        timestamptz NOT NULL,
    device_id    uuid        REFERENCES devices (id) ON DELETE SET NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    seq          bigint      NOT NULL -- seq of the version_created/file_created event
);
CREATE INDEX file_versions_file_id_idx ON file_versions (file_id);

CREATE TABLE file_version_parents (
    version_id uuid NOT NULL REFERENCES file_versions (id) ON DELETE CASCADE,
    parent_id  uuid NOT NULL REFERENCES file_versions (id) ON DELETE CASCADE,
    PRIMARY KEY (version_id, parent_id),
    CHECK (version_id <> parent_id)
);
CREATE INDEX file_version_parents_parent_id_idx ON file_version_parents (parent_id);

-- Current DAG heads. More than one row for a file means it is in conflict.
CREATE TABLE file_heads (
    file_id    uuid NOT NULL REFERENCES files (id) ON DELETE CASCADE,
    version_id uuid NOT NULL REFERENCES file_versions (id) ON DELETE CASCADE,
    PRIMARY KEY (file_id, version_id)
);

-- The per-library event log. No foreign keys to files, directories or
-- devices: the log outlives purged items.
CREATE TABLE events (
    library_id uuid        NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
    seq        bigint      NOT NULL CHECK (seq >= 1),
    type       text        NOT NULL CHECK (type IN (
                   'dir_created', 'dir_renamed', 'dir_moved', 'dir_deleted', 'dir_restored',
                   'file_created', 'file_renamed', 'file_moved', 'file_deleted', 'file_restored',
                   'version_created')),
    file_id    uuid,
    dir_id     uuid,
    version_id uuid,
    device_id  uuid,
    payload    jsonb       NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (library_id, seq),
    CHECK ((file_id IS NULL) <> (dir_id IS NULL))
);

-- +goose Down

DROP TABLE events;
DROP TABLE file_heads;
DROP TABLE file_version_parents;
DROP TABLE file_versions;
DROP TABLE files;
DROP TABLE directories;
DROP TABLE device_sync_states;
DROP TABLE devices;
DROP TABLE library_members;
DROP TABLE libraries;
DROP TABLE refresh_tokens;
DROP TABLE users;
