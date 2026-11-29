-- +goose Up
-- Docker runtime: optional CPU limit (cores, 0 = unlimited), image override
-- ('' = Craterium's image for the server's Java) and relaxed hardening
-- (writable root filesystem and default capabilities; still non-root)
ALTER TABLE servers ADD COLUMN cpu_limit REAL NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN docker_image TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN docker_relaxed INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE servers DROP COLUMN docker_relaxed;
ALTER TABLE servers DROP COLUMN docker_image;
ALTER TABLE servers DROP COLUMN cpu_limit;
