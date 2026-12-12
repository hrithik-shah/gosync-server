-- +goose Up
-- Rate-limit token buckets every server instance shares, so running more
-- instances doesn't multiply the limits. UNLOGGED: no write-ahead log, so
-- updates are cheap; a database crash empties the table, which only
-- refills everyone's buckets.
CREATE UNLOGGED TABLE rate_limits (
    key        text PRIMARY KEY,
    tokens     double precision NOT NULL,
    updated_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE rate_limits;
