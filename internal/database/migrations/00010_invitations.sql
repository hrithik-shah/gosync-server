-- +goose Up
-- Admins invite people by email (PROTOCOL.md §18.4). The link carries a
-- random token; only its SHA-256 is stored, as with refresh tokens. One
-- pending invitation per email: inviting again replaces it. Accepting
-- deletes it.
CREATE TABLE invitations (
    id          uuid PRIMARY KEY,
    email       text NOT NULL UNIQUE,
    token_hash  text NOT NULL UNIQUE,
    role        text NOT NULL DEFAULT 'user' CHECK (role IN ('user', 'admin')),
    quota_bytes bigint CHECK (quota_bytes >= 0),
    invited_by  uuid REFERENCES users (id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL
);

-- +goose Down
DROP TABLE invitations;
