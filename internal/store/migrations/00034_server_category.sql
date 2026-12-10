-- +goose Up
-- A free-text category per server ("" = none); the server list groups by it.
ALTER TABLE servers ADD COLUMN category TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE servers DROP COLUMN category;
