-- +goose Up
-- Per-server resource and player samples (see docs/decisions.md, Stats).
-- Raw samples every 10 s, kept 24 h. NULL: not measured (an agent too old to
-- report usage, or no proxy to count players).
-- cpu: percent of one core (250 = two and a half cores); memory in bytes.
CREATE TABLE server_metrics (
    server_id TEXT    NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at        INTEGER NOT NULL,
    cpu       REAL,
    mem_used  INTEGER,
    mem_limit INTEGER,
    players   INTEGER,
    PRIMARY KEY (server_id, at)
);

-- Rollups: 1 min buckets kept 7 days, 1 h buckets kept 1 year. at is the
-- bucket's start; averages plus the peak within the bucket.
CREATE TABLE server_metrics_1m (
    server_id   TEXT    NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at          INTEGER NOT NULL,
    cpu         REAL,
    cpu_max     REAL,
    mem_used    INTEGER,
    mem_max     INTEGER,
    mem_limit   INTEGER,
    players     REAL,
    players_max INTEGER,
    PRIMARY KEY (server_id, at)
);

CREATE TABLE server_metrics_1h (
    server_id   TEXT    NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at          INTEGER NOT NULL,
    cpu         REAL,
    cpu_max     REAL,
    mem_used    INTEGER,
    mem_max     INTEGER,
    mem_limit   INTEGER,
    players     REAL,
    players_max INTEGER,
    PRIMARY KEY (server_id, at)
);

-- +goose Down
DROP TABLE server_metrics_1h;
DROP TABLE server_metrics_1m;
DROP TABLE server_metrics;
