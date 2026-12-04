-- +goose Up
-- A message the user sees after the next sign-in (e.g. "an admin reset your
-- authenticator app"); '' = none. Dismissed by the user.
ALTER TABLE users ADD COLUMN security_notice TEXT NOT NULL DEFAULT '';

-- Bytes of a backup's files before compression, for the free-space check of a
-- restore; 0 = unknown (backups taken before this, or by an older agent).
ALTER TABLE backups ADD COLUMN unpacked INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE backups DROP COLUMN unpacked;
ALTER TABLE users DROP COLUMN security_notice;
