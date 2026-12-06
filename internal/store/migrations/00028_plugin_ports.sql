-- +goose Up
-- Whether the ports a plugin opens in the server's Docker container are
-- forwarded from the host (see pkg/serverrt/forward.go); on by default.
ALTER TABLE servers ADD COLUMN plugin_ports INTEGER NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE servers DROP COLUMN plugin_ports;
