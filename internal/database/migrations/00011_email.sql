-- +goose Up
-- Email (PROTOCOL.md §18.5). An account's address counts as confirmed
-- when the account was made from an emailed link or by an admin, or once
-- a link sent to it is opened. Accounts that already exist count as
-- confirmed.
ALTER TABLE users
    ADD COLUMN email_verified_at timestamptz,
    ADD COLUMN two_factor        boolean NOT NULL DEFAULT false;
UPDATE users SET email_verified_at = created_at;

-- A sign-up by email is an invitation the person asked for themselves.
ALTER TABLE invitations ADD COLUMN self_signup boolean NOT NULL DEFAULT false;

-- Links that confirm an address: the account's own, or a new one an admin
-- gave it, which replaces the old one only once it's confirmed. One per
-- account and address; the token's SHA-256 is stored, as for refresh
-- tokens.
CREATE TABLE email_confirmations (
    id         uuid PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    email      text NOT NULL,
    token_hash text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    UNIQUE (user_id, email)
);

-- A sign-in waiting for the code emailed to the account (§18.6). The
-- client holds the challenge token, and the code's hash is keyed with it,
-- so this table alone can't complete a sign-in.
CREATE TABLE sign_in_challenges (
    id         uuid PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash text NOT NULL UNIQUE,
    code_hash  text NOT NULL,
    attempts   integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX sign_in_challenges_user_id ON sign_in_challenges (user_id);

-- +goose Down
DROP TABLE sign_in_challenges;
DROP TABLE email_confirmations;
ALTER TABLE invitations DROP COLUMN self_signup;
ALTER TABLE users DROP COLUMN two_factor, DROP COLUMN email_verified_at;
