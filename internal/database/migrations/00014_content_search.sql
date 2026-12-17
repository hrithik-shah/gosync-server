-- Searching inside files (api/PROTOCOL.md §20.3). The indexer
-- (cmd/indexer) reads each distinct content once and stores its text,
-- with a full-text index. One row per content hash: the same bytes in many
-- files or libraries are read once. The table is also the indexer's queue.

-- +goose Up

CREATE TABLE content_text (
    content_hash text        PRIMARY KEY CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    -- pending: waiting for the indexer. done: read. skipped: not a format
    -- it reads, or too large. failed: it couldn't read it, after retries.
    state        text        NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'done', 'skipped', 'failed')),
    attempts     int         NOT NULL DEFAULT 0,
    lease_until  timestamptz, -- an indexer is reading it until then
    -- The indexer's extractor version that last read it: a newer indexer
    -- reads again what an older one wrote.
    extractor    int         NOT NULL DEFAULT 0,
    format       text,        -- what it was read as: text, html, pdf, docx, …
    note         text,        -- why it was skipped or failed
    body         text,        -- the text, up to INDEX_MAX_TEXT
    tsv          tsvector,
    created_at   timestamptz NOT NULL DEFAULT now(),
    indexed_at   timestamptz,
    -- Content waiting to be read again keeps its old text meanwhile.
    CHECK (state <> 'done' OR tsv IS NOT NULL)
);
CREATE INDEX content_text_pending ON content_text (created_at) WHERE state = 'pending';
CREATE INDEX content_text_tsv ON content_text USING gin (tsv);

-- From matching text to the files that have it.
CREATE INDEX file_versions_content_hash ON file_versions (content_hash);
CREATE INDEX file_heads_version_id ON file_heads (version_id);

-- Everything already stored waits for the indexer.
INSERT INTO content_text (content_hash)
SELECT DISTINCT v.content_hash FROM file_heads h JOIN file_versions v ON v.id = h.version_id
ON CONFLICT DO NOTHING;

-- +goose Down

DROP INDEX file_heads_version_id;
DROP INDEX file_versions_content_hash;
DROP TABLE content_text;
