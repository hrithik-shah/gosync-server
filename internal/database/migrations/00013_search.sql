-- Searching by name, tag and file type (api/PROTOCOL.md §20). Trigram
-- indexes make "name contains" fast; an expression index finds files by
-- extension. pg_trgm comes with Postgres and is a trusted extension, so
-- the database's owner can create it without being a superuser.

-- +goose Up

CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- Search returns live items only.
CREATE INDEX directories_name_trgm ON directories USING gin (name gin_trgm_ops) WHERE deleted_at IS NULL;
CREATE INDEX files_name_trgm ON files USING gin (name gin_trgm_ops) WHERE deleted_at IS NULL;
-- A file's extension: what follows its last dot, lowercased. A name whose
-- only dot comes first (".bashrc") has none. The search service uses this
-- exact expression (service.extensionOf), so the planner can use the index.
CREATE INDEX files_extension ON files (library_id, lower(substring(name FROM '.\.([^.]+)$'))) WHERE deleted_at IS NULL;

-- +goose Down

DROP INDEX files_extension;
DROP INDEX files_name_trgm;
DROP INDEX directories_name_trgm;
-- pg_trgm stays: something else in the database may use it.
