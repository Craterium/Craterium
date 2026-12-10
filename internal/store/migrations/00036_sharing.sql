-- +goose Up
-- Shared servers (docs/decisions.md, "Shared servers").

-- On the panel that runs the server: one row per share code handed out.
-- Only hashes of the code secret and of the credential are kept. Before the
-- claim code_hash is set and credential_hash is NULL; the claim clears the
-- one and sets the other in one statement, so a code works once.
CREATE TABLE shares (
    id                TEXT PRIMARY KEY,
    server_id         TEXT NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    label             TEXT NOT NULL,
    rights            TEXT NOT NULL,
    code_hash         BLOB,
    code_expires_at   INTEGER,
    credential_hash   BLOB UNIQUE,
    credential_prefix TEXT NOT NULL DEFAULT '',
    expires_at        INTEGER,
    paused            INTEGER NOT NULL DEFAULT 0,
    remote_name       TEXT NOT NULL DEFAULT '',
    remote_url        TEXT NOT NULL DEFAULT '',
    remote_user       TEXT NOT NULL DEFAULT '',
    claimed_at        INTEGER,
    last_used_at      INTEGER,
    created_by        TEXT REFERENCES users (id) ON DELETE SET NULL,
    created_at        INTEGER NOT NULL
);
CREATE INDEX shares_server ON shares (server_id);

-- On the panel that shows a server shared by another one. credential is
-- the bearer secret for the owner's API: kept in plain text like the
-- notification secrets, since the panel has to send it.
CREATE TABLE remote_servers (
    id              TEXT PRIMARY KEY,
    owner_url       TEXT NOT NULL,
    owner_name      TEXT NOT NULL DEFAULT '',
    owner_version   TEXT NOT NULL DEFAULT '',
    remote_id       TEXT NOT NULL,
    share_id        TEXT NOT NULL,
    credential      TEXT NOT NULL,
    credential_hint TEXT NOT NULL DEFAULT '',
    allow_private   INTEGER NOT NULL DEFAULT 0,
    rights          TEXT NOT NULL DEFAULT '',
    name            TEXT NOT NULL DEFAULT '',
    category        TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'ok',
    status_detail   TEXT NOT NULL DEFAULT '',
    last_ok_at      INTEGER,
    created_by      TEXT REFERENCES users (id) ON DELETE SET NULL,
    created_at      INTEGER NOT NULL,
    UNIQUE (owner_url, share_id)
);

-- Which local users see a shared server, with which rights (never more than
-- the owner shares; admins see every shared server).
CREATE TABLE remote_server_members (
    remote_id   TEXT NOT NULL REFERENCES remote_servers (id) ON DELETE CASCADE,
    user_id     TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    permissions TEXT NOT NULL,
    updated_at  INTEGER NOT NULL,
    PRIMARY KEY (remote_id, user_id)
);

-- +goose Down
DROP TABLE remote_server_members;
DROP TABLE remote_servers;
DROP TABLE shares;
