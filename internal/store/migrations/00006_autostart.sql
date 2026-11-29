-- +goose Up
-- Start the server when the panel starts (if it is not running already).
ALTER TABLE servers ADD COLUMN autostart INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE servers DROP COLUMN autostart;
