-- +goose Up
-- sleep: stop after idle_minutes with no players, start again when someone joins
ALTER TABLE servers ADD COLUMN sleep INTEGER NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN wake_mode TEXT NOT NULL DEFAULT 'limbo'; -- limbo, hold, kick
ALTER TABLE servers ADD COLUMN idle_minutes INTEGER NOT NULL DEFAULT 30;
ALTER TABLE servers ADD COLUMN offline_motd TEXT NOT NULL DEFAULT '';   -- server list text while stopped; '' = default

-- IP bans enforced by the built-in proxy. Holds exactly what an admin entered
-- (an IP or CIDR), or a keyed hash when banning a connected player's IP.
CREATE TABLE ip_bans (
    id         TEXT PRIMARY KEY,
    server_id  TEXT REFERENCES servers (id) ON DELETE CASCADE, -- NULL = every server
    cidr       TEXT NOT NULL DEFAULT '',
    ip_hash    BLOB,
    reason     TEXT NOT NULL DEFAULT '',
    expires_at INTEGER,                                         -- NULL = permanent
    created_by TEXT REFERENCES users (id) ON DELETE SET NULL,
    created_at INTEGER NOT NULL,
    CHECK ((cidr <> '') <> (ip_hash IS NOT NULL))
);
CREATE INDEX ip_bans_server ON ip_bans (server_id);

-- +goose Down
DROP INDEX ip_bans_server;
DROP TABLE ip_bans;
ALTER TABLE servers DROP COLUMN offline_motd;
ALTER TABLE servers DROP COLUMN idle_minutes;
ALTER TABLE servers DROP COLUMN wake_mode;
ALTER TABLE servers DROP COLUMN sleep;
