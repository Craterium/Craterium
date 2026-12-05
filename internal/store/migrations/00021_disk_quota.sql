-- +goose Up
-- Disk quota of a server's folder in MB (0 = unlimited), and minutes a running
-- server may stay over it before the panel stops it (0 = never stop it; only
-- notify and refuse starts). See internal/quota.
ALTER TABLE servers ADD COLUMN disk_quota_mb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN disk_stop_minutes INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE servers DROP COLUMN disk_stop_minutes;
ALTER TABLE servers DROP COLUMN disk_quota_mb;
