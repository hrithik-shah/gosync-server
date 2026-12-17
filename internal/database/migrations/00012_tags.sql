-- Tags on libraries, directories and files (api/PROTOCOL.md §19). They
-- are library data: every member sees them. A tag with neither
-- directory_id nor file_id is on the library itself.
--
-- Tags on directories and files change through events (dir_tagged,
-- file_untagged, …), so they sync like renames. They are not part of any
-- Merkle hash, and changing them leaves the item's updated_seq alone.

-- +goose Up

CREATE TABLE tags (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY, -- the order tags were added
    library_id   uuid        NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
    directory_id uuid,
    file_id      uuid        REFERENCES files (id) ON DELETE CASCADE,
    name         text        NOT NULL CHECK (name <> ''),
    created_at   timestamptz NOT NULL DEFAULT now(),
    -- A tagged directory must be in the tag's library. (The service
    -- checks the same for files.)
    FOREIGN KEY (directory_id, library_id) REFERENCES directories (id, library_id) ON DELETE CASCADE,
    CHECK (directory_id IS NULL OR file_id IS NULL)
);
-- The service also keeps an item's tags distinct when case is ignored.
CREATE UNIQUE INDEX tags_on_library ON tags (library_id, name) WHERE directory_id IS NULL AND file_id IS NULL;
CREATE UNIQUE INDEX tags_on_directory ON tags (directory_id, name) WHERE directory_id IS NOT NULL;
CREATE UNIQUE INDEX tags_on_file ON tags (file_id, name) WHERE file_id IS NOT NULL;
-- Listing a library's tags, and finding how it already spells one.
CREATE INDEX tags_library_name ON tags (library_id, lower(name));

ALTER TABLE events DROP CONSTRAINT events_type_check;
ALTER TABLE events ADD CONSTRAINT events_type_check CHECK (type IN (
    'dir_created', 'dir_renamed', 'dir_moved', 'dir_deleted', 'dir_restored',
    'file_created', 'file_renamed', 'file_moved', 'file_deleted', 'file_restored',
    'version_created',
    'dir_tagged', 'dir_untagged', 'file_tagged', 'file_untagged'));

-- +goose Down

-- Tag events stay in the log: removing them would leave gaps in seq. NOT
-- VALID keeps the old list for new rows without checking those.
ALTER TABLE events DROP CONSTRAINT events_type_check;
ALTER TABLE events ADD CONSTRAINT events_type_check CHECK (type IN (
    'dir_created', 'dir_renamed', 'dir_moved', 'dir_deleted', 'dir_restored',
    'file_created', 'file_renamed', 'file_moved', 'file_deleted', 'file_restored',
    'version_created')) NOT VALID;

DROP TABLE tags;
