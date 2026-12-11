-- Phase 1: directory, file and version operations, and sync.

-- +goose Up

-- Seq of the event that created the item, so a retried create can return
-- its original seq (PROTOCOL.md §6). 0 for library roots, which are
-- created without an event.
ALTER TABLE directories ADD COLUMN created_seq bigint NOT NULL DEFAULT 0;
ALTER TABLE files ADD COLUMN created_seq bigint NOT NULL DEFAULT 0;

-- Child listings with include_deleted, subtree deletes and restores read
-- tombstones too; the live-name indexes only cover live rows.
CREATE INDEX directories_parent_id_idx ON directories (parent_id);
CREATE INDEX files_parent_id_idx ON files (parent_id);

-- +goose Down

DROP INDEX files_parent_id_idx;
DROP INDEX directories_parent_id_idx;
ALTER TABLE files DROP COLUMN created_seq;
ALTER TABLE directories DROP COLUMN created_seq;
