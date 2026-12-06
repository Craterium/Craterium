package store

import (
	"context"
	"strings"
	"time"
)

// SignInActions are the audit entries that hold a (truncated) IP address.
var SignInActions = []string{"login", "login.failed", "login.totp_failed"}

// PurgeAudit deletes audit entries older than before: only those whose
// action is in actions, or all but those when except is true.
func (s *Store) PurgeAudit(ctx context.Context, before time.Time, actions []string, except bool) (int64, error) {
	q := `DELETE FROM audit_log WHERE at < ?`
	args := []any{before.Unix()}
	if len(actions) > 0 {
		in := `action IN (?` + strings.Repeat(", ?", len(actions)-1) + `)`
		if except {
			in = `NOT ` + in
		}
		q += ` AND ` + in
		for _, a := range actions {
			args = append(args, a)
		}
	}
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// AnonymizeUserAudit removes what identifies a deleted user from the audit
// log: the addresses of their sign-ins and their username in the entries
// about the account. What they did stays, under their (now meaningless) id.
func (s *Store) AnonymizeUserAudit(ctx context.Context, userID, username string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	in := `(?` + strings.Repeat(", ?", len(SignInActions)-1) + `)`
	args := []any{userID}
	for _, a := range SignInActions {
		args = append(args, a)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE audit_log SET detail = '' WHERE user_id = ? AND action IN `+in, args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE audit_log SET detail = '(deleted user)' WHERE target = ? AND action LIKE 'user.%'`, userID); err != nil {
		return err
	}
	// grants name the user in the detail ("alice: view,console")
	if _, err := tx.ExecContext(ctx, `UPDATE audit_log SET detail = '(deleted user)' || substr(detail, length(?) + 1)
		WHERE action = 'server.access' AND substr(detail, 1, length(?) + 1) = ? || ':'`, username, username, username); err != nil {
		return err
	}
	return tx.Commit()
}

// SessionInfo is one sign-in session as its user may see it.
type SessionInfo struct {
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	UserAgent  string    `json:"user_agent"`
	IP         string    `json:"ip"` // truncated
}

// UserSessions lists the user's sessions that have not expired.
func (s *Store) UserSessions(ctx context.Context, userID string) ([]SessionInfo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT created_at, last_seen_at, expires_at, user_agent, ip FROM sessions
		WHERE user_id = ? AND expires_at > ? ORDER BY created_at`, userID, now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var si SessionInfo
		var c, l, e int64
		if err := rows.Scan(&c, &l, &e, &si.UserAgent, &si.IP); err != nil {
			return nil, err
		}
		si.CreatedAt, si.LastSeenAt, si.ExpiresAt = time.Unix(c, 0).UTC(), time.Unix(l, 0).UTC(), time.Unix(e, 0).UTC()
		out = append(out, si)
	}
	return out, rows.Err()
}

// AuditByUser lists what the user did (newest first, at most limit), and
// the entries about their account.
func (s *Store) AuditByUser(ctx context.Context, userID string, limit int) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, action, target, detail, via FROM audit_log
		WHERE user_id = ? OR (target = ? AND action LIKE 'user.%') ORDER BY at DESC, rowid DESC LIMIT ?`, userID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&at, &e.Action, &e.Target, &e.Detail, &e.Via); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}
