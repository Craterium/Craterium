-- +goose Up
-- Changes of a server's software or Minecraft version ("Change version or
-- software"): what it ran before (to switch the record back when the backup
-- taken first is restored), what it changed to, and how it went.
CREATE TABLE server_migrations (
    id            TEXT PRIMARY KEY,
    server_id     TEXT    NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    status        TEXT    NOT NULL, -- running, done, failed
    from_software TEXT    NOT NULL,
    from_kind     TEXT    NOT NULL,
    from_version  TEXT    NOT NULL,
    from_build    TEXT    NOT NULL,
    from_java     INTEGER NOT NULL DEFAULT 0,
    from_launch   TEXT    NOT NULL DEFAULT '',
    to_software   TEXT    NOT NULL,
    to_kind       TEXT    NOT NULL,
    to_version    TEXT    NOT NULL,
    to_build      TEXT    NOT NULL,
    backup_id     TEXT    NOT NULL DEFAULT '',
    error         TEXT    NOT NULL DEFAULT '',
    -- the job's steps and the plugin results, as JSON (see httpapi/migrate.go)
    report        TEXT    NOT NULL DEFAULT '{}',
    created_by    TEXT REFERENCES users (id) ON DELETE SET NULL,
    created_at    INTEGER NOT NULL,
    finished_at   INTEGER
);
CREATE INDEX server_migrations_server ON server_migrations (server_id, created_at);

-- +goose Down
DROP TABLE server_migrations;
