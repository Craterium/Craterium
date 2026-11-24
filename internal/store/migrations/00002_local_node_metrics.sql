-- +goose Up
-- the panel host itself, managed without a separate agent
ALTER TABLE nodes ADD COLUMN local INTEGER NOT NULL DEFAULT 0;

-- raw 10 s samples; rollups (1 min, 1 h) follow with server metrics
CREATE TABLE node_metrics (
    node_id    TEXT    NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    at         INTEGER NOT NULL,
    cpu        REAL    NOT NULL,
    mem_used   INTEGER NOT NULL,
    mem_total  INTEGER NOT NULL,
    disk_used  INTEGER NOT NULL,
    disk_total INTEGER NOT NULL,
    PRIMARY KEY (node_id, at)
);

-- +goose Down
DROP TABLE node_metrics;
ALTER TABLE nodes DROP COLUMN local;
