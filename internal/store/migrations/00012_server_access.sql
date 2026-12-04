-- +goose Up
-- Per-server grants (docs/decisions.md, "Per-server permissions"). The
-- server_members table from the initial schema was never written by the panel;
-- it now holds the extra rights an admin gives a user on one server, on top of
-- the user's global role. permissions is a comma-separated list of right ids
-- (view, console, power, files.read, ...); unknown ids are ignored when read.
-- Rows go with their server or user (ON DELETE CASCADE from 00001).
ALTER TABLE server_members ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;
-- normalise whatever an older tool may have stored: spaces and semicolons
-- become commas; rows that grant nothing are dropped
UPDATE server_members SET permissions = TRIM(REPLACE(REPLACE(permissions, ' ', ','), ';', ','), ',');
DELETE FROM server_members WHERE permissions = '';
CREATE INDEX server_members_user ON server_members (user_id);

-- +goose Down
DROP INDEX server_members_user;
ALTER TABLE server_members DROP COLUMN updated_at;
