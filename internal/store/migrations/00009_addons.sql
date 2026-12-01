-- +goose Up
-- Plugins and mods installed through the panel (Modrinth or Hangar). Jars are
-- matched to these rows by hash, so a renamed or toggled file stays known;
-- Hangar has no lookup by hash, so this is how its plugins get update checks.
CREATE TABLE addon_installs (
    server_id    TEXT NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    dir          TEXT NOT NULL,                 -- plugins, mods
    file         TEXT NOT NULL,                 -- jar name as installed (without .disabled)
    source       TEXT NOT NULL,                 -- modrinth, hangar
    project_id   TEXT NOT NULL,                 -- Modrinth project id, Hangar slug
    version_id   TEXT NOT NULL,                 -- Modrinth version id, Hangar version name
    version_name TEXT NOT NULL DEFAULT '',
    sha512       TEXT NOT NULL DEFAULT '',
    sha256       TEXT NOT NULL DEFAULT '',
    installed_by TEXT REFERENCES users (id) ON DELETE SET NULL,
    installed_at INTEGER NOT NULL,
    PRIMARY KEY (server_id, dir, file),
    CHECK (source IN ('modrinth', 'hangar'))
);

-- +goose Down
DROP TABLE addon_installs;
