package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Server metrics: raw samples every 10 s (server_metrics), rolled up into
// 1 min (server_metrics_1m) and 1 h (server_metrics_1h) buckets. See
// docs/decisions.md, Stats.

// Retention of each resolution.
const (
	KeepServerRaw = 24 * time.Hour
	KeepServer1m  = 7 * 24 * time.Hour
	KeepServer1h  = 365 * 24 * time.Hour
)

// Resolutions of server metrics, the tables they are stored in.
const (
	ResRaw = "raw" // 10 s samples
	Res1m  = "1m"
	Res1h  = "1h"
)

var serverMetricTables = map[string]string{ResRaw: "server_metrics", Res1m: "server_metrics_1m", Res1h: "server_metrics_1h"}

// ServerSample is one raw sample of a running server. nil fields were not
// measured.
type ServerSample struct {
	ServerID string   `json:"-"`
	At       int64    `json:"t"`
	CPU      *float64 `json:"cpu"`       // percent of one core
	MemUsed  *int64   `json:"mem_used"`  // bytes
	MemLimit *int64   `json:"mem_limit"` // bytes
	Players  *int64   `json:"players"`
}

// ServerMetric is a point of a server chart: averages over a bucket of the
// query's step, with the peaks within it. Missing values are nil.
type ServerMetric struct {
	At         int64    `json:"t"`
	CPU        *float64 `json:"cpu"`
	CPUMax     *float64 `json:"cpu_max"`
	MemUsed    *int64   `json:"mem_used"`
	MemMax     *int64   `json:"mem_max"`
	MemLimit   *int64   `json:"mem_limit"`
	Players    *float64 `json:"players"`
	PlayersMax *int64   `json:"players_max"`
}

// AddServerSamples stores one round of samples in a single transaction.
func (s *Store) AddServerSamples(ctx context.Context, samples []ServerSample) error {
	if len(samples) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO server_metrics (server_id, at, cpu, mem_used, mem_limit, players)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (server_id, at) DO NOTHING`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, m := range samples {
		// a server deleted since the round began fails its foreign key: skip it
		if _, err := stmt.ExecContext(ctx, m.ServerID, m.At, m.CPU, m.MemUsed, m.MemLimit, m.Players); err != nil && !isForeignKey(err) {
			return err
		}
	}
	return tx.Commit()
}

// RollupServerMetrics (re)computes the 1 min buckets from the raw samples
// since the given time, and the 1 h buckets from the 1 min ones, including
// the current, unfinished buckets. It is idempotent: call it every minute
// with a few minutes of overlap.
func (s *Store) RollupServerMetrics(ctx context.Context, since time.Time) error {
	from := since.Unix()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO server_metrics_1m
			(server_id, at, cpu, cpu_max, mem_used, mem_max, mem_limit, players, players_max)
		SELECT server_id, (at / 60) * 60 AS b, AVG(cpu), MAX(cpu), CAST(AVG(mem_used) AS INTEGER), MAX(mem_used), MAX(mem_limit), AVG(players), MAX(players)
		FROM server_metrics WHERE at >= ? GROUP BY server_id, b
		ON CONFLICT (server_id, at) DO UPDATE SET cpu = excluded.cpu, cpu_max = excluded.cpu_max,
			mem_used = excluded.mem_used, mem_max = excluded.mem_max, mem_limit = excluded.mem_limit,
			players = excluded.players, players_max = excluded.players_max`, from-from%60); err != nil {
		return fmt.Errorf("1 min rollup: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO server_metrics_1h
			(server_id, at, cpu, cpu_max, mem_used, mem_max, mem_limit, players, players_max)
		SELECT server_id, (at / 3600) * 3600 AS b, AVG(cpu), MAX(cpu_max), CAST(AVG(mem_used) AS INTEGER), MAX(mem_max), MAX(mem_limit), AVG(players), MAX(players_max)
		FROM server_metrics_1m WHERE at >= ? GROUP BY server_id, b
		ON CONFLICT (server_id, at) DO UPDATE SET cpu = excluded.cpu, cpu_max = excluded.cpu_max,
			mem_used = excluded.mem_used, mem_max = excluded.mem_max, mem_limit = excluded.mem_limit,
			players = excluded.players, players_max = excluded.players_max`, from-from%3600); err != nil {
		return fmt.Errorf("1 h rollup: %w", err)
	}
	return nil
}

// PurgeServerMetrics drops what is older than each resolution keeps.
func (s *Store) PurgeServerMetrics(ctx context.Context, now time.Time) error {
	for _, p := range []struct {
		table string
		keep  time.Duration
	}{{"server_metrics", KeepServerRaw}, {"server_metrics_1m", KeepServer1m}, {"server_metrics_1h", KeepServer1h}} {
		// by server, so the primary key serves the range
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+p.table+` WHERE server_id IN (SELECT id FROM servers) AND at < ?`,
			now.Add(-p.keep).Unix()); err != nil {
			return err
		}
	}
	return nil
}

// ServerMetrics returns a server's points since the given time from one
// resolution (ResRaw, Res1m, Res1h), merged into buckets of step seconds.
func (s *Store) ServerMetrics(ctx context.Context, serverID, res string, since time.Time, step int64) ([]ServerMetric, error) {
	table, ok := serverMetricTables[res]
	if !ok {
		return nil, fmt.Errorf("unknown resolution %q", res)
	}
	if step < 1 {
		step = 1
	}
	cols := `AVG(cpu), MAX(cpu_max), AVG(mem_used), MAX(mem_max), MAX(mem_limit), AVG(players), MAX(players_max)`
	if res == ResRaw {
		cols = `AVG(cpu), MAX(cpu), AVG(mem_used), MAX(mem_used), MAX(mem_limit), AVG(players), MAX(players)`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT (at / ?) * ? AS b, `+cols+`
		FROM `+table+` WHERE server_id = ? AND at >= ? GROUP BY b ORDER BY b`, step, step, serverID, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServerMetric{}
	for rows.Next() {
		var m ServerMetric
		var cpu, cpuMax, mem, players sql.NullFloat64
		// whole numbers scanned as floats too: SQLite keeps what it is given
		var memMax, memLimit, playersMax sql.NullFloat64
		if err := rows.Scan(&m.At, &cpu, &cpuMax, &mem, &memMax, &memLimit, &players, &playersMax); err != nil {
			return nil, err
		}
		m.CPU, m.CPUMax, m.Players = nullFloat(cpu), nullFloat(cpuMax), nullFloat(players)
		m.MemUsed, m.MemMax, m.MemLimit, m.PlayersMax = floatInt(mem), floatInt(memMax), floatInt(memLimit), floatInt(playersMax)
		out = append(out, m)
	}
	return out, rows.Err()
}

func isForeignKey(err error) bool {
	return err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}

func nullFloat(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

func floatInt(v sql.NullFloat64) *int64 {
	if !v.Valid {
		return nil
	}
	n := int64(v.Float64)
	return &n
}
