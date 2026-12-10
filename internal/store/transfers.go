package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Transfer kinds and states (migration 00037).
const (
	TransferClone   = "clone"
	TransferRefresh = "refresh"
	TransferMove    = "move"

	TransferRunning = "running"
	TransferDone    = "done"
	TransferFailed  = "failed"
)

// ServerTransfer records a copy job on a server: a clone (ServerID is the new
// server), a test-copy refresh (ServerID is the test copy) or a move to
// another node.
type ServerTransfer struct {
	ID         string     `json:"id"`
	ServerID   string     `json:"server_id"`
	Kind       string     `json:"kind"`
	SourceID   string     `json:"source_id"`
	FromNode   string     `json:"from_node"`
	ToNode     string     `json:"to_node"`
	Options    string     `json:"-"` // JSON, owned by the panel's API
	Status     string     `json:"status"`
	Error      string     `json:"error"`
	Report     string     `json:"-"` // JSON, owned by the panel's API
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

const transferCols = `id, server_id, kind, source_id, from_node, to_node, options, status, error, report, COALESCE(created_by, ''), created_at, finished_at`

func scanTransfer(row interface{ Scan(...any) error }) (*ServerTransfer, error) {
	var t ServerTransfer
	var created int64
	var finished sql.NullInt64
	err := row.Scan(&t.ID, &t.ServerID, &t.Kind, &t.SourceID, &t.FromNode, &t.ToNode, &t.Options, &t.Status, &t.Error, &t.Report, &t.CreatedBy, &created, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.CreatedAt = time.Unix(created, 0).UTC()
	t.FinishedAt = nullTime(finished)
	return &t, nil
}

// CreateTransfer inserts t (ID and CreatedAt are filled in unless set).
func (s *Store) CreateTransfer(ctx context.Context, t *ServerTransfer) error {
	if t.ID == "" {
		t.ID = NewID()
	}
	t.CreatedAt = time.Now().UTC().Truncate(time.Second)
	if t.Report == "" {
		t.Report = "{}"
	}
	if t.Options == "" {
		t.Options = "{}"
	}
	var by any
	if t.CreatedBy != "" {
		by = t.CreatedBy
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO server_transfers (id, server_id, kind, source_id, from_node, to_node, options, status, error, report, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ServerID, t.Kind, t.SourceID, t.FromNode, t.ToNode, t.Options, t.Status, t.Error, t.Report, by, t.CreatedAt.Unix())
	return err
}

// UpdateTransfer saves the status, error and report of t; a status other
// than running sets the finish time.
func (s *Store) UpdateTransfer(ctx context.Context, t *ServerTransfer) error {
	var fin any
	if t.Status != TransferRunning {
		at := time.Now().UTC().Truncate(time.Second)
		t.FinishedAt = &at
		fin = at.Unix()
	}
	return s.execOne(ctx, `UPDATE server_transfers SET status = ?, error = ?, report = ?, finished_at = ? WHERE id = ?`,
		t.Status, t.Error, t.Report, fin, t.ID)
}

// LatestTransfer returns a server's newest transfer, or ErrNotFound.
func (s *Store) LatestTransfer(ctx context.Context, serverID string) (*ServerTransfer, error) {
	return scanTransfer(s.db.QueryRowContext(ctx, `SELECT `+transferCols+` FROM server_transfers WHERE server_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, serverID))
}

// RunningTransfers returns the transfers that were running (when the panel
// stopped, at start).
func (s *Store) RunningTransfers(ctx context.Context) ([]*ServerTransfer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+transferCols+` FROM server_transfers WHERE status = ?`, TransferRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ServerTransfer
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CopiesOf returns the servers that are test copies of id.
func (s *Store) CopiesOf(ctx context.Context, id string) ([]*Server, error) {
	return s.queryServers(ctx, `SELECT `+serverCols+` FROM servers WHERE copy_of = ? ORDER BY name`, id)
}
