-- Starred files and folders: each user's own bookmarks (api/PROTOCOL.md
-- §12). They aren't library data: starring writes no event and changes
-- no Merkle hash, so stars never sync to the library's other members.

-- +goose Up

CREATE TABLE stars (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY, -- listing order, newest first
    user_id      uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    library_id   uuid        NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
    directory_id uuid,
    file_id      uuid        REFERENCES files (id) ON DELETE CASCADE,
    created_at   timestamptz NOT NULL DEFAULT now(),
    -- A starred folder must be in the star's library. (The service checks
    -- the same for files.)
    FOREIGN KEY (directory_id, library_id) REFERENCES directories (id, library_id) ON DELETE CASCADE,
    CHECK ((directory_id IS NULL) <> (file_id IS NULL))
);
CREATE UNIQUE INDEX stars_user_directory ON stars (user_id, directory_id) WHERE directory_id IS NOT NULL;
CREATE UNIQUE INDEX stars_user_file ON stars (user_id, file_id) WHERE file_id IS NOT NULL;
CREATE INDEX stars_user_id_idx ON stars (user_id, id);

-- +goose Down

DROP TABLE stars;
