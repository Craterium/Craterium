-- +goose Up
-- Players the built-in proxy has seen join a server (docs/decisions.md,
-- "Bot protection"). "Under attack" mode lets only these in. A row is written
-- once a forwarded login stayed connected for a while; name_key is the
-- lower-case name, uuid what the client sent ('' before 1.19.1). No
-- addresses. Rows go with their server, are purged after the privacy
-- retention period (last_seen) and removed by a player data erase.
CREATE TABLE known_players (
    server_id  TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    name_key   TEXT NOT NULL,
    name       TEXT NOT NULL,
    uuid       TEXT NOT NULL DEFAULT '',
    bedrock    INTEGER NOT NULL DEFAULT 0,
    first_seen INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL,
    PRIMARY KEY (server_id, name_key, uuid)
);
CREATE INDEX known_players_name ON known_players (name_key);
CREATE INDEX known_players_uuid ON known_players (uuid);
CREATE INDEX known_players_last_seen ON known_players (last_seen);

-- +goose Down
DROP TABLE known_players;
