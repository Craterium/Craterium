-- +goose Up
-- The file name of a backup a user uploaded (a Craterium backup from another
-- panel, or a zip or tarball of a server folder); '' = taken by this panel.
-- Uploaded backups are manual backups otherwise.
ALTER TABLE backups ADD COLUMN upload_name TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE backups DROP COLUMN upload_name;
