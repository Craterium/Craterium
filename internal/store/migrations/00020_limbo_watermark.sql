-- +goose Up
-- The limbo shows "craterium.app" in the tab list and its dialog. On unless
-- turned off.
ALTER TABLE servers ADD COLUMN limbo_watermark INTEGER NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE servers DROP COLUMN limbo_watermark;
