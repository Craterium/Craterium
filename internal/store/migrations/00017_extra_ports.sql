-- +goose Up
-- Ports a server opens besides its game port (a plugin's web map, voice
-- chat, ...), as JSON [{"port":8123,"protocol":"tcp","name":"Dynmap"}].
-- Docker publishes them on the host; native servers open them themselves.
ALTER TABLE servers ADD COLUMN extra_ports TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE servers DROP COLUMN extra_ports;
