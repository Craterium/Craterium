-- +goose Up
-- Play sessions the built-in proxy saw (docs/decisions.md, "Player
-- profile"): one row per forwarded login that stayed connected at least as
-- long as a known player's (20 s), written when it ends. name_key is the
-- lower-case name, uuid what the client sent ('' before 1.19.1). No
-- addresses. Rows go with their server, are purged after the privacy
-- retention period (ended_at) and removed by a player data erase.
CREATE TABLE player_sessions (
    id         INTEGER PRIMARY KEY,
    server_id  TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    name_key   TEXT NOT NULL,
    name       TEXT NOT NULL,
    uuid       TEXT NOT NULL DEFAULT '',
    bedrock    INTEGER NOT NULL DEFAULT 0,
    started_at INTEGER NOT NULL,
    ended_at   INTEGER NOT NULL
);
CREATE INDEX player_sessions_name ON player_sessions (name_key);
CREATE INDEX player_sessions_uuid ON player_sessions (uuid);
CREATE INDEX player_sessions_ended ON player_sessions (ended_at);

-- +goose Down
DROP TABLE player_sessions;
