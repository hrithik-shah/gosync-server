-- Folder sizes (PROTOCOL.md §17).
--
-- files.size is the size of the file's newest head (the one with the
-- highest seq). A directory's size and file_count total the live files
-- below it, at any depth. They are kept like merkle_hash: a write
-- recomputes the directories it touched and their ancestors (§5.2), and a
-- tombstone keeps the totals it had when it was deleted.

-- +goose Up

ALTER TABLE files ADD COLUMN size bigint NOT NULL DEFAULT 0 CHECK (size >= 0);
ALTER TABLE directories
    ADD COLUMN size       bigint NOT NULL DEFAULT 0 CHECK (size >= 0),
    ADD COLUMN file_count bigint NOT NULL DEFAULT 0 CHECK (file_count >= 0);

UPDATE files f SET size = newest.size
FROM (
    SELECT DISTINCT ON (h.file_id) h.file_id, v.size
    FROM file_heads h JOIN file_versions v ON v.id = h.version_id
    ORDER BY h.file_id, v.seq DESC, v.id DESC
) newest
WHERE newest.file_id = f.id;

-- Each file counts toward the directories above it that were deleted
-- with it, or that are live along with it: it climbs while the next
-- directory has the same deleted_seq (NULL for live items). A file
-- deleted on its own counts nowhere; one deleted with its folder counts
-- toward that folder's tombstone and the tombstones below it.
WITH RECURSIVE up AS (
    SELECT f.size, d.id AS dir_id, d.parent_id, f.deleted_seq AS del
    FROM files f JOIN directories d ON d.id = f.parent_id AND d.deleted_seq IS NOT DISTINCT FROM f.deleted_seq
    UNION ALL
    SELECT up.size, d.id, d.parent_id, up.del
    FROM up JOIN directories d ON d.id = up.parent_id AND d.deleted_seq IS NOT DISTINCT FROM up.del
)
UPDATE directories d SET size = t.size, file_count = t.n
FROM (SELECT dir_id, sum(size) AS size, count(*) AS n FROM up GROUP BY dir_id) t
WHERE d.id = t.dir_id;

-- +goose Down

ALTER TABLE directories DROP COLUMN file_count, DROP COLUMN size;
ALTER TABLE files DROP COLUMN size;
