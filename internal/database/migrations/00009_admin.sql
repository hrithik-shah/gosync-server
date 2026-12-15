-- Accounts and administration (PROTOCOL.md §18).
--
-- users.role is the site-wide role: 'user', or 'admin', who manages
-- accounts and libraries but gets no access to their contents.
-- users.quota_bytes caps the storage of the libraries a user owns: NULL
-- uses the server's USER_QUOTA, 0 is unlimited. A disabled account can't
-- sign in, and its sessions end.

-- +goose Up

UPDATE users SET role = 'user';
ALTER TABLE users
    ALTER COLUMN role SET DEFAULT 'user',
    ADD CONSTRAINT users_role_check CHECK (role IN ('user', 'admin')),
    ADD COLUMN quota_bytes bigint CHECK (quota_bytes >= 0),
    ADD COLUMN disabled_at timestamptz;

-- Finding each library's owner of record (its earliest owner).
CREATE INDEX library_members_owner_idx ON library_members (library_id, created_at, user_id) WHERE role = 'owner';

-- +goose Down

DROP INDEX library_members_owner_idx;
ALTER TABLE users
    DROP COLUMN disabled_at,
    DROP COLUMN quota_bytes,
    DROP CONSTRAINT users_role_check,
    ALTER COLUMN role SET DEFAULT 'USER';
UPDATE users SET role = 'USER';
