-- +goose Up
-- APNs tokens (PROTOCOL.md §15). A device has at most one token of each
-- kind: fileprovider (PushKit, wakes the File Provider extension) or app
-- (a silent notification to the app).
CREATE TABLE push_tokens (
    device_id   uuid        NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
    kind        text        NOT NULL CHECK (kind IN ('fileprovider', 'app')),
    token       text        NOT NULL,
    environment text        NOT NULL CHECK (environment IN ('sandbox', 'production')),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, kind)
);
-- A token belongs to one install of the app: registering it for another
-- device (after signing in again) takes it from the old one.
CREATE UNIQUE INDEX push_tokens_token_idx ON push_tokens (kind, token);

-- Pushes waiting to be sent: one row per device and library. A library
-- write raises head_seq for every other device with a token; a sender
-- pushes when head_seq is past sent_seq and due_at has come, then sets
-- due_at one PUSH_INTERVAL ahead, so writes in between share one push.
-- Senders on every instance claim rows with a lease (lease_until).
CREATE TABLE push_outbox (
    device_id   uuid        NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
    library_id  uuid        NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
    head_seq    bigint      NOT NULL,
    sent_seq    bigint      NOT NULL DEFAULT 0,
    due_at      timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz,
    attempts    integer     NOT NULL DEFAULT 0,
    PRIMARY KEY (device_id, library_id)
);
CREATE INDEX push_outbox_due_idx ON push_outbox (due_at) WHERE head_seq > sent_seq;

-- +goose Down
DROP TABLE push_outbox;
DROP TABLE push_tokens;
