-- +goose Up
-- Pushover as a notification channel type. SQLite cannot change a CHECK
-- constraint, so the table is copied (nothing references it).
CREATE TABLE notify_channels_new (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    type            TEXT NOT NULL,
    enabled         INTEGER NOT NULL DEFAULT 1,
    events          TEXT NOT NULL DEFAULT '[]',
    servers         TEXT NOT NULL DEFAULT '[]',
    config          TEXT NOT NULL DEFAULT '{}',
    secrets         TEXT NOT NULL DEFAULT '{}',
    allow_private   INTEGER NOT NULL DEFAULT 0,
    last_attempt_at INTEGER,
    last_success_at INTEGER,
    last_error      TEXT NOT NULL DEFAULT '',
    last_error_at   INTEGER,
    sent            INTEGER NOT NULL DEFAULT 0,
    failed          INTEGER NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    CHECK (type IN ('panel', 'discord', 'ntfy', 'webhook', 'email', 'pushover'))
);
INSERT INTO notify_channels_new SELECT id, name, type, enabled, events, servers, config, secrets, allow_private,
    last_attempt_at, last_success_at, last_error, last_error_at, sent, failed, created_at, updated_at FROM notify_channels;
DROP TABLE notify_channels;
ALTER TABLE notify_channels_new RENAME TO notify_channels;

-- +goose Down
DELETE FROM notify_channels WHERE type = 'pushover';
