-- Phase 4: chunked versions, squashing and content checks
-- (api/PROTOCOL.md §10, §13). version_chunks already holds chunk lists.

-- +goose Up

ALTER TABLE file_versions
    -- A squashed version was replaced by a newer one from the same device
    -- (PROTOCOL.md §13.5). Its row stays, without content, so IDs other
    -- devices hold keep resolving.
    ADD COLUMN squashed_at   timestamptz,
    ADD COLUMN squashed_into uuid REFERENCES file_versions (id),
    -- The background check that the chunks hash to content_hash
    -- (PROTOCOL.md §13.4). content_ok is null until checked, and for
    -- versions with no stored content.
    ADD COLUMN verified_at        timestamptz,
    ADD COLUMN content_ok         boolean,
    ADD COLUMN verify_lease_until timestamptz,
    ADD CONSTRAINT file_versions_squash_check CHECK ((squashed_at IS NULL) = (squashed_into IS NULL));

-- Every existing version is a single whole-file chunk, whose hash was
-- checked as it was uploaded, or has no content at all.
UPDATE file_versions v SET verified_at = now(),
    content_ok = CASE WHEN EXISTS (SELECT 1 FROM version_chunks c WHERE c.version_id = v.id) THEN true END;

-- The checker's queue.
CREATE INDEX file_versions_unverified_idx ON file_versions (created_at)
    WHERE verified_at IS NULL AND squashed_at IS NULL;
-- The version-rate limit looks up a device's latest version of a file.
CREATE INDEX file_versions_file_device_idx ON file_versions (file_id, device_id, created_at DESC);

-- +goose Down

DROP INDEX file_versions_file_device_idx;
DROP INDEX file_versions_unverified_idx;
ALTER TABLE file_versions
    DROP CONSTRAINT file_versions_squash_check,
    DROP COLUMN verify_lease_until,
    DROP COLUMN content_ok,
    DROP COLUMN verified_at,
    DROP COLUMN squashed_into,
    DROP COLUMN squashed_at;
