-- +goose Up
-- Where players wait in the limbo: void (the empty world, as before), room (a
-- small built room) or custom (a structure uploaded for the server, kept in
-- the panel's data dir).
ALTER TABLE servers ADD COLUMN limbo_world TEXT NOT NULL DEFAULT 'void';

-- +goose Down
ALTER TABLE servers DROP COLUMN limbo_world;
