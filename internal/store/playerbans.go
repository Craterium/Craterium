package store

import (
	"context"
	"strings"
	"time"
)

// Kinds of BanExpiry.
const (
	BanKindPlayer = "player"
	BanKindIP     = "ip"
)

// BanExpiry is a timed Minecraft ban the panel lifts when it is due (see
// migration 00010).
type BanExpiry struct {
	ServerID  string
	Kind      string // player, ip
	Target    string // lower-case name or canonical IP
	ExpiresAt time.Time
}

func banTarget(kind, target string) string {
	if kind == BanKindPlayer {
		return strings.ToLower(target)
	}
	return target
}

// SetBanExpiry records when the panel should lift a ban.
func (s *Store) SetBanExpiry(ctx context.Context, serverID, kind, target string, at time.Time, by string) error {
	var uid any
	if by != "" {
		uid = by
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO player_ban_expiry (server_id, kind, target, expires_at, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (server_id, kind, target) DO UPDATE SET expires_at = excluded.expires_at, created_by = excluded.created_by, created_at = excluded.created_at`,
		serverID, kind, banTarget(kind, target), at.Unix(), uid, now())
	return err
}

// DeleteBanExpiry forgets a timed ban (lifted, replaced or made permanent).
func (s *Store) DeleteBanExpiry(ctx context.Context, serverID, kind, target string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM player_ban_expiry WHERE server_id = ? AND kind = ? AND target = ?`,
		serverID, kind, banTarget(kind, target))
	return err
}

// BanExpiries returns the timed bans of one server, keyed by kind and target.
func (s *Store) BanExpiries(ctx context.Context, serverID string) (map[[2]string]time.Time, error) {
	list, err := s.queryBanExpiry(ctx, `WHERE server_id = ?`, serverID)
	if err != nil {
		return nil, err
	}
	out := map[[2]string]time.Time{}
	for _, b := range list {
		out[[2]string{b.Kind, b.Target}] = b.ExpiresAt
	}
	return out, nil
}

// DueBanExpiries returns timed bans that are due at t.
func (s *Store) DueBanExpiries(ctx context.Context, t time.Time) ([]BanExpiry, error) {
	return s.queryBanExpiry(ctx, `WHERE expires_at <= ?`, t.Unix())
}

func (s *Store) queryBanExpiry(ctx context.Context, where string, args ...any) ([]BanExpiry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT server_id, kind, target, expires_at FROM player_ban_expiry `+where+` ORDER BY expires_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BanExpiry
	for rows.Next() {
		var b BanExpiry
		var at int64
		if err := rows.Scan(&b.ServerID, &b.Kind, &b.Target, &at); err != nil {
			return nil, err
		}
		b.ExpiresAt = time.Unix(at, 0).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// AuditFor returns the newest audit entries about target, newest first.
func (s *Store) AuditFor(ctx context.Context, target string, limit int) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, COALESCE(user_id, ''), action, target, detail, via FROM audit_log
		WHERE target = ? ORDER BY at DESC, rowid DESC LIMIT ?`, target, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&at, &e.UserID, &e.Action, &e.Target, &e.Detail, &e.Via); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// PlayerSkins reports whether the panel fetches player skins from Mojang
// (on unless an admin turned it off).
func (s *Store) PlayerSkins(ctx context.Context) bool {
	kv, err := s.Settings(ctx)
	return err != nil || kv[SettingPlayerSkins] != "off"
}

// SettingPlayerSkins: "off" stops the panel from fetching skins from Mojang;
// heads are then drawn from the UUID in the browser.
const SettingPlayerSkins = "player_skins"
