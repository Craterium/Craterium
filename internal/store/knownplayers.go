package store

import (
	"context"
	"strings"
	"sync/atomic"
	"time"
)

// KnownPlayer is a player the built-in proxy saw join a server (migration
// 00032). "Under attack" mode lets only known players in.
type KnownPlayer struct {
	ServerID  string    `json:"server_id"`
	Name      string    `json:"name"`
	UUID      string    `json:"uuid"` // as the client sent it; "" before 1.19.1
	Bedrock   bool      `json:"bedrock"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// knownGen counts deletions of known players, so caches of them (the proxy's)
// notice an erase or a purge without being wired to it. Package level, as
// the Store struct is shared by every package; a spurious reload in tests
// with several stores costs nothing.
var knownGen atomic.Int64

// KnownPlayersGen changes whenever known players were deleted.
func KnownPlayersGen() int64 { return knownGen.Load() }

// SeeKnownPlayer records that the player joined serverID at at (insert, or
// a new last_seen and name spelling).
func (s *Store) SeeKnownPlayer(ctx context.Context, p KnownPlayer) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO known_players (server_id, name_key, name, uuid, bedrock, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (server_id, name_key, uuid) DO UPDATE SET name = excluded.name, bedrock = excluded.bedrock, last_seen = excluded.last_seen`,
		p.ServerID, strings.ToLower(p.Name), p.Name, strings.ToLower(p.UUID), p.Bedrock, p.LastSeen.Unix(), p.LastSeen.Unix())
	return err
}

// KnownPlayers lists every known player (all servers), oldest first. Used to
// fill the proxy's cache; one row per server the player joined.
func (s *Store) KnownPlayers(ctx context.Context) ([]KnownPlayer, error) {
	return s.queryKnown(ctx, ``)
}

// KnownPlayersMatching lists the rows of the given names (any case) or UUIDs
// (with dashes, any case), for a player data export.
func (s *Store) KnownPlayersMatching(ctx context.Context, names, uuids []string) ([]KnownPlayer, error) {
	where, args := knownMatch(names, uuids)
	if where == "" {
		return []KnownPlayer{}, nil
	}
	return s.queryKnown(ctx, `WHERE `+where, args...)
}

func (s *Store) queryKnown(ctx context.Context, where string, args ...any) ([]KnownPlayer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT server_id, name, uuid, bedrock, first_seen, last_seen FROM known_players `+where+` ORDER BY first_seen, rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KnownPlayer{}
	for rows.Next() {
		var p KnownPlayer
		var f, l int64
		if err := rows.Scan(&p.ServerID, &p.Name, &p.UUID, &p.Bedrock, &f, &l); err != nil {
			return nil, err
		}
		p.FirstSeen, p.LastSeen = time.Unix(f, 0).UTC(), time.Unix(l, 0).UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}

func knownMatch(names, uuids []string) (string, []any) {
	var parts []string
	var args []any
	if len(names) > 0 {
		parts = append(parts, `name_key IN (?`+strings.Repeat(", ?", len(names)-1)+`)`)
		for _, n := range names {
			args = append(args, strings.ToLower(n))
		}
	}
	if len(uuids) > 0 {
		parts = append(parts, `uuid IN (?`+strings.Repeat(", ?", len(uuids)-1)+`)`)
		for _, u := range uuids {
			args = append(args, strings.ToLower(u))
		}
	}
	return strings.Join(parts, " OR "), args
}

// DeleteKnownPlayers removes every row of the given names or UUIDs (a
// player data erase) and returns how many went.
func (s *Store) DeleteKnownPlayers(ctx context.Context, names, uuids []string) (int64, error) {
	where, args := knownMatch(names, uuids)
	if where == "" {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM known_players WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if n > 0 {
		knownGen.Add(1)
	}
	return n, err
}

// PurgeKnownPlayers removes players not seen since before (retention).
func (s *Store) PurgeKnownPlayers(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM known_players WHERE last_seen < ?`, before.Unix())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if n > 0 {
		knownGen.Add(1)
	}
	return n, err
}
