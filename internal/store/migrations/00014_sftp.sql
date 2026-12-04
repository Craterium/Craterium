-- +goose Up
-- SFTP access per server (opt-in), with its own login: a generated username,
-- an argon2id hash of a generated password, and optional SSH public keys.
-- managed_by is who turned it on or last changed the credentials; logins
-- stop working when that user could no longer turn it on (role, runtime).
-- version goes up with every change, so open sessions can be closed.
CREATE TABLE sftp_accounts (
    server_id       TEXT PRIMARY KEY REFERENCES servers (id) ON DELETE CASCADE,
    username        TEXT NOT NULL UNIQUE,
    password_hash   TEXT NOT NULL DEFAULT '',
    authorized_keys TEXT NOT NULL DEFAULT '',
    enabled         INTEGER NOT NULL DEFAULT 0,
    managed_by      TEXT REFERENCES users (id) ON DELETE SET NULL,
    version         INTEGER NOT NULL DEFAULT 1,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);

-- +goose Down
DROP TABLE sftp_accounts;
