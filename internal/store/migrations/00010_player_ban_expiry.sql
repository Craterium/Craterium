-- +goose Up
-- Timed bans the panel lifts itself. Minecraft's ban and ban-ip commands have
-- no expiry, so a timed ban of a running server is a permanent ban in the
-- server's list plus a row here; when it is due, the panel runs pardon (or
-- edits the list of a stopped server). Bans written while the server is
-- stopped carry the expiry in the file and need no row.
CREATE TABLE player_ban_expiry (
    server_id  TEXT NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,              -- player, ip
    target     TEXT NOT NULL,              -- lower-case player name, or canonical IP
    expires_at INTEGER NOT NULL,
    created_by TEXT REFERENCES users (id) ON DELETE SET NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (server_id, kind, target),
    CHECK (kind IN ('player', 'ip'))
);
CREATE INDEX player_ban_expiry_due ON player_ban_expiry (expires_at);

-- +goose Down
DROP INDEX player_ban_expiry_due;
DROP TABLE player_ban_expiry;
