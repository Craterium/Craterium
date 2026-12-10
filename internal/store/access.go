package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// Per-server rights. Their ids are stable: they are stored in server_members
// and used by the API, the UI and other features. A user's rights on a server
// are what the global role gives (internal/httpapi/access.go) plus the grants
// an admin added for that server; grants only add.
const (
	RightView       = "view"
	RightConsole    = "console"
	RightChat       = "chat" // send in-game chat from the panel (reading needs view)
	RightPower      = "power"
	RightFilesRead  = "files.read"
	RightFilesWrite = "files.write"
	// RightSecrets: see secret files and unmasked passwords in config files,
	// download folders and backups. files.write implies it.
	RightSecrets   = "secrets"
	RightConfig    = "config"
	RightPlayers   = "players"
	RightPlugins   = "plugins"
	RightBackups   = "backups"
	RightSchedules = "schedules"
	RightSettings  = "settings"
	// RightResources: change the server's memory and CPU limit.
	RightResources = "resources"
	RightSFTP      = "sftp"
	RightDatabase  = "database"
)

// Rights lists every right in display order.
var Rights = []string{
	RightView, RightConsole, RightChat, RightPower, RightFilesRead, RightFilesWrite, RightSecrets, RightConfig,
	RightPlayers, RightPlugins, RightBackups, RightSchedules, RightSettings, RightResources, RightSFTP, RightDatabase,
}

// ValidRight reports whether r is a known right id.
func ValidRight(r string) bool { return slices.Contains(Rights, r) }

// NormalizeRights drops unknown ids and duplicates and sorts the rest in the
// order of Rights.
func NormalizeRights(in []string) []string {
	out := []string{}
	for _, r := range Rights {
		if slices.Contains(in, r) {
			out = append(out, r)
		}
	}
	return out
}

func parseRights(s string) []string {
	return NormalizeRights(strings.Split(s, ","))
}

// Grant is the extra rights of one user on one server.
type Grant struct {
	ServerID  string    `json:"server_id"`
	UserID    string    `json:"user_id"`
	Rights    []string  `json:"rights"`
	UpdatedAt time.Time `json:"updated_at"`
}

// GrantFor returns the extra rights of user on server (nil: none).
func (s *Store) GrantFor(ctx context.Context, serverID, userID string) ([]string, error) {
	var p string
	err := s.db.QueryRowContext(ctx, `SELECT permissions FROM server_members WHERE server_id = ? AND user_id = ?`, serverID, userID).Scan(&p)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return parseRights(p), nil
}

// SetGrant replaces the extra rights of user on server; an empty list removes
// the grant. rights must already be normalised.
func (s *Store) SetGrant(ctx context.Context, serverID, userID string, rights []string) error {
	if len(rights) == 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM server_members WHERE server_id = ? AND user_id = ?`, serverID, userID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO server_members (server_id, user_id, permissions, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (server_id, user_id) DO UPDATE SET permissions = excluded.permissions, updated_at = excluded.updated_at`,
		serverID, userID, strings.Join(rights, ","), now())
	return err
}

// Grants lists grants, all of them or (with a non-empty filter) those of one
// server or one user.
func (s *Store) Grants(ctx context.Context, serverID, userID string) ([]Grant, error) {
	q := `SELECT server_id, user_id, permissions, updated_at FROM server_members WHERE 1 = 1`
	var args []any
	if serverID != "" {
		q += ` AND server_id = ?`
		args = append(args, serverID)
	}
	if userID != "" {
		q += ` AND user_id = ?`
		args = append(args, userID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY server_id, user_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		var p string
		var at int64
		if err := rows.Scan(&g.ServerID, &g.UserID, &p, &at); err != nil {
			return nil, err
		}
		g.Rights = parseRights(p)
		g.UpdatedAt = time.Unix(at, 0).UTC()
		if len(g.Rights) > 0 {
			out = append(out, g)
		}
	}
	return out, rows.Err()
}
