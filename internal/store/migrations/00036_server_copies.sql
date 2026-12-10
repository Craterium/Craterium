-- +goose Up
-- Test copies, mirrors and moves (see docs/decisions.md "Copies, test mirrors
-- and moves"). copy_of names the server a test copy was cloned from; it is not
-- a foreign key, so deleting the main server keeps the copy (its refresh then
-- says the source is gone).
ALTER TABLE servers ADD COLUMN copy_of TEXT NOT NULL DEFAULT '';

-- Long copy jobs on servers: clone (server_id is the new server), refresh
-- (server_id is the test copy) and move (server_id is the moved server).
CREATE TABLE server_transfers (
    id          TEXT PRIMARY KEY,
    server_id   TEXT    NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    kind        TEXT    NOT NULL, -- clone, refresh, move
    source_id   TEXT    NOT NULL DEFAULT '', -- clone, refresh: the server copied from
    from_node   TEXT    NOT NULL DEFAULT '',
    to_node     TEXT    NOT NULL DEFAULT '',
    options     TEXT    NOT NULL DEFAULT '{}',
    status      TEXT    NOT NULL, -- running, done, failed
    error       TEXT    NOT NULL DEFAULT '',
    -- the job's steps and warnings, as JSON (see httpapi/transfer.go)
    report      TEXT    NOT NULL DEFAULT '{}',
    created_by  TEXT REFERENCES users (id) ON DELETE SET NULL,
    created_at  INTEGER NOT NULL,
    finished_at INTEGER
);
CREATE INDEX server_transfers_server ON server_transfers (server_id, created_at);

-- +goose Down
DROP TABLE server_transfers;
ALTER TABLE servers DROP COLUMN copy_of;
