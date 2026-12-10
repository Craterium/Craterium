package store

import (
	"context"
	"strings"
	"time"
)

// PlayerSession is one stay of a player on a server as the built-in proxy
// saw it (migration 00039): from the forwarded login to the disconnect.
type PlayerSession struct {
	ID       int64     `json:"-"`
	ServerID string    `json:"server_id"`
	Name     string    `json:"name"`
	UUID     string    `json:"uuid"` // as the client sent it; "" before 1.19.1
	Bedrock  bool      `json:"bedrock"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
}

// AddPlayerSession records a finished session.
func (s *Store) AddPlayerSession(ctx context.Context, p PlayerSession) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO player_sessions (server_id, name_key, name, uuid, bedrock, started_at, ended_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		p.ServerID, strings.ToLower(p.Name), p.Name, strings.ToLower(p.UUID), p.Bedrock, p.Start.Unix(), p.End.Unix())
	return err
}

// sessionMatch is the WHERE clause for the sessions of the given names or
// UUIDs, limited to servers when servers is not nil.
func sessionMatch(names, uuids, servers []string) (string, []any) {
	where, args := knownMatch(names, uuids)
	if where == "" {
		return "", nil
	}
	where = "(" + where + ")"
	if servers != nil {
		if len(servers) == 0 {
			return "", nil
		}
		where += ` AND server_id IN (?` + strings.Repeat(", ?", len(servers)-1) + `)`
		for _, id := range servers {
			args = append(args, id)
		}
	}
	return where, args
}

// PlayerSessionsMatching lists the sessions of the given names (any case) or
// UUIDs on servers (nil: every server), newest first, at most limit (0: all).
func (s *Store) PlayerSessionsMatching(ctx context.Context, names, uuids, servers []string, limit int) ([]PlayerSession, error) {
	where, args := sessionMatch(names, uuids, servers)
	out := []PlayerSession{}
	if where == "" {
		return out, nil
	}
	q := `SELECT id, server_id, name, uuid, bedrock, started_at, ended_at FROM player_sessions WHERE ` + where + ` ORDER BY ended_at DESC, id DESC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p PlayerSession
		var a, b int64
		if err := rows.Scan(&p.ID, &p.ServerID, &p.Name, &p.UUID, &p.Bedrock, &a, &b); err != nil {
			return nil, err
		}
		p.Start, p.End = time.Unix(a, 0).UTC(), time.Unix(b, 0).UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePlayerSessions removes the sessions with the given ids (a player
// data erase picks them) and returns how many went.
func (s *Store) DeletePlayerSessions(ctx context.Context, ids []int64) (int64, error) {
	var n int64
	for len(ids) > 0 {
		chunk := ids[:min(len(ids), 500)]
		ids = ids[len(chunk):]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		res, err := s.db.ExecContext(ctx, `DELETE FROM player_sessions WHERE id IN (?`+strings.Repeat(", ?", len(chunk)-1)+`)`, args...)
		if err != nil {
			return n, err
		}
		k, _ := res.RowsAffected()
		n += k
	}
	return n, nil
}

// PurgePlayerSessions removes sessions that ended before before (retention).
func (s *Store) PurgePlayerSessions(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM player_sessions WHERE ended_at < ?`, before.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
