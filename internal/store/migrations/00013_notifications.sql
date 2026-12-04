-- +goose Up
-- Notification channels: where events go (in-panel bell, Discord, ntfy, a
-- generic webhook, email). events and servers are JSON arrays of event types
-- and server ids (servers [] = every server). config holds the settings that
-- may be shown again; secrets (webhook URLs, tokens, passwords, the HMAC key)
-- are never sent back to the browser.
CREATE TABLE notify_channels (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    type            TEXT NOT NULL,
    enabled         INTEGER NOT NULL DEFAULT 1,
    events          TEXT NOT NULL DEFAULT '[]',
    servers         TEXT NOT NULL DEFAULT '[]',
    config          TEXT NOT NULL DEFAULT '{}',
    secrets         TEXT NOT NULL DEFAULT '{}',
    allow_private   INTEGER NOT NULL DEFAULT 0,  -- may reach loopback/private addresses
    last_attempt_at INTEGER,
    last_success_at INTEGER,
    last_error      TEXT NOT NULL DEFAULT '',
    last_error_at   INTEGER,
    sent            INTEGER NOT NULL DEFAULT 0,
    failed          INTEGER NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    CHECK (type IN ('panel', 'discord', 'ntfy', 'webhook', 'email'))
);

-- The in-panel inbox: one row per user and notification, bounded by age and
-- count (see store.PurgeNotifications).
CREATE TABLE notifications (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    type       TEXT NOT NULL,
    severity   TEXT NOT NULL,
    title      TEXT NOT NULL,
    body       TEXT NOT NULL DEFAULT '',
    server_id  TEXT NOT NULL DEFAULT '',
    node_id    TEXT NOT NULL DEFAULT '',
    link       TEXT NOT NULL DEFAULT '',
    count      INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    read_at    INTEGER
);
CREATE INDEX notifications_user ON notifications (user_id, created_at);
CREATE INDEX notifications_unread ON notifications (user_id, read_at);

-- One-time events already delivered (an update available, by version).
CREATE TABLE notify_once (
    key TEXT PRIMARY KEY,
    at  INTEGER NOT NULL
);

-- "Sign-in from a new address" looks up earlier sign-ins of a user.
CREATE INDEX audit_log_user_action ON audit_log (user_id, action);

-- +goose Down
DROP INDEX audit_log_user_action;
DROP TABLE notify_once;
DROP INDEX notifications_unread;
DROP INDEX notifications_user;
DROP TABLE notifications;
DROP TABLE notify_channels;
