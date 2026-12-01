package store

import (
	"context"
	"strings"
	"time"
)

// AuditEntry is one row of the audit log, with the acting user's name.
type AuditEntry struct {
	At       time.Time `json:"at"`
	UserID   string    `json:"user_id"` // "" = the panel itself (proxy wake/sleep, schedules)
	UserName string    `json:"user_name"`
	Action   string    `json:"action"`
	Target   string    `json:"target"`
	Detail   string    `json:"detail"`
}

// RecentAudit returns the newest audit entries whose action is one of actions,
// newest first (entries within the same second come in no set order).
func (s *Store) RecentAudit(ctx context.Context, actions []string, limit int) ([]AuditEntry, error) {
	if len(actions) == 0 || limit <= 0 {
		return nil, nil
	}
	args := make([]any, 0, len(actions)+1)
	for _, a := range actions {
		args = append(args, a)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT a.at, COALESCE(a.user_id, ''), COALESCE(NULLIF(u.display_name, ''), u.username, ''), a.action, a.target, a.detail
		FROM audit_log a LEFT JOIN users u ON u.id = a.user_id
		WHERE a.action IN (?`+strings.Repeat(", ?", len(actions)-1)+`)
		ORDER BY a.at DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&at, &e.UserID, &e.UserName, &e.Action, &e.Target, &e.Detail); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}
