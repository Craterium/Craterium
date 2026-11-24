package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type nullInt struct{ sql.NullInt64 }

type Node struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	CreatedAt    time.Time       `json:"created_at"`
	LastSeenAt   *time.Time      `json:"last_seen_at"`
	AgentVersion string          `json:"agent_version"`
	Info         json.RawMessage `json:"info"`
	// Local is the panel host itself, managed in-process without an agent.
	Local bool `json:"local"`
}

const nodeCols = `id, name, created_at, last_seen_at, agent_version, info, local`

func scanNode(row interface{ Scan(...any) error }) (*Node, error) {
	var n Node
	var created int64
	var seen nullInt
	var info string
	err := row.Scan(&n.ID, &n.Name, &created, &seen, &n.AgentVersion, &info, &n.Local)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	n.CreatedAt = time.Unix(created, 0).UTC()
	n.LastSeenAt = nullTime(seen.NullInt64)
	n.Info = json.RawMessage(info)
	return &n, nil
}

func (s *Store) CreateNode(ctx context.Context, name string, tokenHash []byte) (*Node, error) {
	n := &Node{ID: NewID(), Name: name, CreatedAt: time.Now().UTC(), Info: json.RawMessage("{}")}
	_, err := s.db.ExecContext(ctx, `INSERT INTO nodes (id, name, token_hash, created_at) VALUES (?, ?, ?, ?)`,
		n.ID, n.Name, tokenHash, n.CreatedAt.Unix())
	if isUnique(err) {
		return nil, ErrConflict
	}
	return n, err
}

// EnsureLocalNode returns the local node, creating it with name if missing.
func (s *Store) EnsureLocalNode(ctx context.Context, name string, tokenHash []byte) (*Node, error) {
	n, err := scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE local = 1`))
	if !errors.Is(err, ErrNotFound) {
		return n, err
	}
	n = &Node{ID: NewID(), Name: name, CreatedAt: time.Now().UTC(), Info: json.RawMessage("{}"), Local: true}
	_, err = s.db.ExecContext(ctx, `INSERT INTO nodes (id, name, token_hash, created_at, local) VALUES (?, ?, ?, ?, 1)`,
		n.ID, n.Name, tokenHash, n.CreatedAt.Unix())
	if isUnique(err) {
		return nil, fmt.Errorf("a node named %q already exists; set local_node.name to another name", name)
	}
	return n, err
}

func (s *Store) Nodes(ctx context.Context) ([]*Node, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+nodeCols+` FROM nodes ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Node{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) Node(ctx context.Context, id string) (*Node, error) {
	return scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE id = ?`, id))
}

func (s *Store) NodeByTokenHash(ctx context.Context, h []byte) (*Node, error) {
	return scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE token_hash = ? AND local = 0`, h))
}

func (s *Store) RotateNodeToken(ctx context.Context, id string, tokenHash []byte) error {
	return s.execOne(ctx, `UPDATE nodes SET token_hash = ? WHERE id = ?`, tokenHash, id)
}

func (s *Store) RenameNode(ctx context.Context, id, name string) error {
	return s.execOne(ctx, `UPDATE nodes SET name = ? WHERE id = ?`, name, id)
}

// NodeSeen stores what the agent reported in its hello.
func (s *Store) NodeSeen(ctx context.Context, id, agentVersion string, info []byte) error {
	return s.execOne(ctx, `UPDATE nodes SET last_seen_at = ?, agent_version = ?, info = ? WHERE id = ?`, now(), agentVersion, string(info), id)
}

func (s *Store) TouchNode(ctx context.Context, id string) error {
	return s.execOne(ctx, `UPDATE nodes SET last_seen_at = ? WHERE id = ?`, now(), id)
}

// DeleteNode fails with ErrConflict while servers still live on the node.
func (s *Store) DeleteNode(ctx context.Context, id string) error {
	err := s.execOne(ctx, `DELETE FROM nodes WHERE id = ?`, id)
	if err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		return ErrConflict
	}
	return err
}
