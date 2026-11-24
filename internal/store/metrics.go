package store

import (
	"context"
	"time"
)

// NodeMetric is one resource sample of a node.
type NodeMetric struct {
	At        int64   `json:"t"`
	CPU       float64 `json:"cpu"`
	MemUsed   uint64  `json:"mem_used"`
	MemTotal  uint64  `json:"mem_total"`
	DiskUsed  uint64  `json:"disk_used"`
	DiskTotal uint64  `json:"disk_total"`
}

func (s *Store) AddNodeMetric(ctx context.Context, nodeID string, m NodeMetric) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO node_metrics (node_id, at, cpu, mem_used, mem_total, disk_used, disk_total)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (node_id, at) DO NOTHING`,
		nodeID, m.At, m.CPU, m.MemUsed, m.MemTotal, m.DiskUsed, m.DiskTotal)
	return err
}

// NodeMetrics returns samples since the given time, averaged into buckets of step seconds.
func (s *Store) NodeMetrics(ctx context.Context, nodeID string, since time.Time, step int64) ([]NodeMetric, error) {
	if step < 1 {
		step = 1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT (at / ?) * ? AS b, AVG(cpu), AVG(mem_used), MAX(mem_total), AVG(disk_used), MAX(disk_total)
		FROM node_metrics WHERE node_id = ? AND at >= ? GROUP BY b ORDER BY b`, step, step, nodeID, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NodeMetric{}
	for rows.Next() {
		var m NodeMetric
		var mu, du float64
		if err := rows.Scan(&m.At, &m.CPU, &mu, &m.MemTotal, &du, &m.DiskTotal); err != nil {
			return nil, err
		}
		m.MemUsed, m.DiskUsed = uint64(mu), uint64(du)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) PurgeNodeMetrics(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM node_metrics WHERE at < ?`, before.Unix())
	return err
}
