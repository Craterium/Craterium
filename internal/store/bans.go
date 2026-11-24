package store

import (
	"context"
	"database/sql"
	"time"
)

// IPBan is enforced by the built-in proxy before any traffic reaches a server.
type IPBan struct {
	ID        string     `json:"id"`
	ServerID  string     `json:"server_id"` // "" = every server
	CIDR      string     `json:"cidr"`      // what the admin entered, e.g. 203.0.113.7/32
	IPHash    []byte     `json:"-"`         // keyed hash when banning a connected player's IP
	Reason    string     `json:"reason"`
	ExpiresAt *time.Time `json:"expires_at"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
}

// ActiveIPBans returns bans that have not expired.
func (s *Store) ActiveIPBans(ctx context.Context) ([]*IPBan, error) {
	return s.queryBans(ctx, `WHERE expires_at IS NULL OR expires_at > ?`, now())
}

// IPBans returns every ban, newest first, including expired ones.
func (s *Store) IPBans(ctx context.Context) ([]*IPBan, error) {
	return s.queryBans(ctx, ``)
}

func (s *Store) queryBans(ctx context.Context, where string, args ...any) ([]*IPBan, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, COALESCE(server_id, ''), cidr, ip_hash, reason, expires_at, COALESCE(created_by, ''), created_at
		FROM ip_bans `+where+` ORDER BY created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*IPBan
	for rows.Next() {
		var b IPBan
		var exp sql.NullInt64
		var created int64
		if err := rows.Scan(&b.ID, &b.ServerID, &b.CIDR, &b.IPHash, &b.Reason, &exp, &b.CreatedBy, &created); err != nil {
			return nil, err
		}
		if exp.Valid {
			t := time.Unix(exp.Int64, 0).UTC()
			b.ExpiresAt = &t
		}
		b.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, &b)
	}
	return out, rows.Err()
}

func (s *Store) CreateIPBan(ctx context.Context, b *IPBan) error {
	b.ID = NewID()
	b.CreatedAt = time.Now().UTC()
	var server, by, exp any
	if b.ServerID != "" {
		server = b.ServerID
	}
	if b.CreatedBy != "" {
		by = b.CreatedBy
	}
	if b.ExpiresAt != nil {
		exp = b.ExpiresAt.Unix()
	}
	var hash any
	if len(b.IPHash) > 0 {
		hash = b.IPHash
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO ip_bans (id, server_id, cidr, ip_hash, reason, expires_at, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, b.ID, server, b.CIDR, hash, b.Reason, exp, by, b.CreatedAt.Unix())
	return err
}

func (s *Store) DeleteIPBan(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM ip_bans WHERE id = ?`, id)
}
