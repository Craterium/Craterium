-- +goose Up
-- A restricted user sees only the servers an admin assigned to them (a row in
-- server_members); their role's rights count on those servers only. Admins
-- are never restricted.
ALTER TABLE users ADD COLUMN restricted INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE users DROP COLUMN restricted;
