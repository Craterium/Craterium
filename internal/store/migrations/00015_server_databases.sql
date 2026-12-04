-- +goose Up
-- A server's own MariaDB (pkg/serverdb): one container per server that opts
-- in. The row stays while the database is off (enabled = 0), so turning it on
-- again finds its data with the same credentials; "delete data" removes it.
-- Passwords are stored like the other panel secrets (the database file is
-- 0600) and only sent to users with the database right.
CREATE TABLE server_databases (
    server_id     TEXT PRIMARY KEY REFERENCES servers (id) ON DELETE CASCADE,
    enabled       INTEGER NOT NULL DEFAULT 1,
    host_port     INTEGER NOT NULL,
    db_name       TEXT NOT NULL,
    db_user       TEXT NOT NULL,
    password      TEXT NOT NULL,
    root_password TEXT NOT NULL,
    image         TEXT NOT NULL,
    image_digest  TEXT NOT NULL DEFAULT '',
    memory_mb     INTEGER NOT NULL DEFAULT 512,
    backup        INTEGER NOT NULL DEFAULT 1,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

-- +goose Down
DROP TABLE server_databases;
