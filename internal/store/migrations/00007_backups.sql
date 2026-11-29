-- +goose Up
-- Schedules: timed backups, restarts and console commands per server. cron is a
-- 5-field expression evaluated in the panel's schedule time zone.
CREATE TABLE schedules (
    id           TEXT PRIMARY KEY,
    server_id    TEXT NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    name         TEXT NOT NULL DEFAULT '',
    kind         TEXT NOT NULL,                 -- backup, restart, command
    cron         TEXT NOT NULL,
    payload      TEXT NOT NULL DEFAULT '',      -- command: one console command per line
    warn_seconds INTEGER NOT NULL DEFAULT 0,    -- restart: in-game countdown before stopping
    keep         INTEGER NOT NULL DEFAULT 0,    -- backup: newest backups of this schedule to keep; 0 = no limit
    enabled      INTEGER NOT NULL DEFAULT 1,
    last_run     INTEGER,
    last_status  TEXT NOT NULL DEFAULT '',      -- '', ok, failed, skipped
    last_error   TEXT NOT NULL DEFAULT '',
    next_run     INTEGER,                       -- NULL while disabled
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL,
    CHECK (kind IN ('backup', 'restart', 'command'))
);
CREATE INDEX schedules_server ON schedules (server_id);
CREATE INDEX schedules_due ON schedules (enabled, next_run);

-- Backups: tar.zst archives of a server folder, on the node disk
-- (<data>/backups/<server id>/<file>) and/or in S3-compatible storage (remote_key).
CREATE TABLE backups (
    id          TEXT PRIMARY KEY,
    server_id   TEXT NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    schedule_id TEXT REFERENCES schedules (id) ON DELETE SET NULL,
    kind        TEXT NOT NULL,                  -- manual, scheduled, safety
    status      TEXT NOT NULL,                  -- running, done, failed
    file        TEXT NOT NULL DEFAULT '',       -- '' = not on the node disk
    remote_key  TEXT NOT NULL DEFAULT '',       -- '' = not uploaded
    size        INTEGER NOT NULL DEFAULT 0,
    sha256      TEXT NOT NULL DEFAULT '',
    note        TEXT NOT NULL DEFAULT '',
    error       TEXT NOT NULL DEFAULT '',
    warnings    TEXT NOT NULL DEFAULT '',       -- newline separated
    created_by  TEXT REFERENCES users (id) ON DELETE SET NULL,
    created_at  INTEGER NOT NULL,
    finished_at INTEGER,
    CHECK (kind IN ('manual', 'scheduled', 'safety')),
    CHECK (status IN ('running', 'done', 'failed'))
);
CREATE INDEX backups_server ON backups (server_id, created_at);
CREATE INDEX backups_schedule ON backups (schedule_id);

-- Per-server backup options: paths left out of every backup (one pattern per line).
CREATE TABLE backup_options (
    server_id TEXT PRIMARY KEY REFERENCES servers (id) ON DELETE CASCADE,
    ignore    TEXT NOT NULL DEFAULT ''
);

-- +goose Down
DROP TABLE backup_options;
DROP INDEX backups_schedule;
DROP INDEX backups_server;
DROP TABLE backups;
DROP INDEX schedules_due;
DROP INDEX schedules_server;
DROP TABLE schedules;
