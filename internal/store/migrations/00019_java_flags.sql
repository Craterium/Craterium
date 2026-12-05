-- +goose Up
-- Java flags: a preset (aikar, zgc, velocity; '' = only the heap size) and
-- extra flags an admin typed, space separated.
ALTER TABLE servers ADD COLUMN java_preset TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN java_extra TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE servers DROP COLUMN java_extra;
ALTER TABLE servers DROP COLUMN java_preset;
