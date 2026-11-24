-- Keep SQL portable between SQLite and PostgreSQL: TEXT ids, INTEGER unix seconds,
-- BLOB is mapped to BYTEA when the Postgres migrations are added.

-- +goose Up
CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE users (
    id              TEXT PRIMARY KEY,
    username        TEXT NOT NULL UNIQUE,
    display_name    TEXT NOT NULL DEFAULT '',
    password_hash   TEXT NOT NULL,
    role            TEXT NOT NULL CHECK (role IN ('admin', 'operator', 'viewer')),
    -- random 32 bytes, the WebAuthn user handle; never the database id
    webauthn_handle BLOB NOT NULL UNIQUE,
    totp_secret     TEXT,
    totp_last_step  INTEGER NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);

CREATE TABLE passkeys (
    id            TEXT PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    credential_id BLOB NOT NULL UNIQUE,
    -- webauthn.Credential as JSON
    data          TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    last_used_at  INTEGER
);
CREATE INDEX passkeys_user ON passkeys (user_id);

CREATE TABLE sessions (
    -- sha256 of the cookie value; the raw token is never stored
    token_hash   BLOB PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- 1 while the second factor is still missing
    mfa_pending  INTEGER NOT NULL DEFAULT 0,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    user_agent   TEXT NOT NULL DEFAULT '',
    -- truncated (IPv4 /24, IPv6 /48)
    ip           TEXT NOT NULL DEFAULT ''
);
CREATE INDEX sessions_user ON sessions (user_id);
CREATE INDEX sessions_expires ON sessions (expires_at);

CREATE TABLE nodes (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL UNIQUE,
    -- sha256 of the agent token
    token_hash    BLOB NOT NULL UNIQUE,
    created_at    INTEGER NOT NULL,
    last_seen_at  INTEGER,
    agent_version TEXT NOT NULL DEFAULT '',
    -- last protocol.AgentHello as JSON
    info          TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE servers (
    id         TEXT PRIMARY KEY,
    node_id    TEXT NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    name       TEXT NOT NULL,
    runtime    TEXT NOT NULL CHECK (runtime IN ('docker', 'native')),
    software   TEXT NOT NULL,
    mc_version TEXT NOT NULL,
    build      TEXT NOT NULL DEFAULT 'latest',
    memory_mb  INTEGER NOT NULL,
    port       INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX servers_node ON servers (node_id);

-- per-server access for operators and viewers; admins can always do everything
CREATE TABLE server_members (
    server_id   TEXT NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    user_id     TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    permissions TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (server_id, user_id)
);

CREATE TABLE audit_log (
    id      TEXT PRIMARY KEY,
    at      INTEGER NOT NULL,
    user_id TEXT,
    action  TEXT NOT NULL,
    target  TEXT NOT NULL DEFAULT '',
    detail  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX audit_log_at ON audit_log (at);

-- +goose Down
DROP TABLE audit_log;
DROP TABLE server_members;
DROP TABLE servers;
DROP TABLE nodes;
DROP TABLE sessions;
DROP TABLE passkeys;
DROP TABLE users;
DROP TABLE settings;
