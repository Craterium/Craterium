-- +goose Up
-- Personal API tokens (docs/decisions.md, "API tokens and MCP"). Only the
-- sha256 of a token is stored; prefix is its first characters, shown in lists
-- to tell tokens apart. A token never has more than its user: scope 'read'
-- narrows the user's rights to view and files.read, servers (comma-separated
-- ids, '' = all) narrows them to some servers. Rights are checked at each
-- request.
CREATE TABLE api_tokens (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    prefix       TEXT NOT NULL,
    token_hash   BLOB NOT NULL UNIQUE,
    scope        TEXT NOT NULL CHECK (scope IN ('read', 'full')),
    servers      TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER,
    expires_at   INTEGER
);
CREATE INDEX api_tokens_user ON api_tokens (user_id);

-- what an action was done with besides the user's own session, e.g.
-- "token Backup bot"; '' = the panel UI
ALTER TABLE audit_log ADD COLUMN via TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE audit_log DROP COLUMN via;
DROP TABLE api_tokens;
