-- +goose Up
-- Bedrock players through the panel's Geyser: the server has Floodgate (with
-- the panel's shared key) and the proxy lets Geyser's connections in.
ALTER TABLE servers ADD COLUMN bedrock INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE servers DROP COLUMN bedrock;
