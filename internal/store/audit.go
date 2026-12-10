package store

import (
	"context"
	"fmt"
	"strconv"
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
	// Via: how the user acted besides the panel UI, e.g. "token CI"; UserName
	// already includes it ("Alice (token CI)").
	Via string `json:"via,omitempty"`

	// Cursor marks this entry's place in the log; pass it as AuditQuery.Before
	// to get the entries after it.
	Cursor string `json:"-"`
}

// AuditQuery selects audit entries, newest first.
type AuditQuery struct {
	Actions []string // only these actions (this or ActionPrefixes is required)
	// ActionPrefixes: actions starting with one of these ("" matches every action)
	ActionPrefixes []string
	Target         string // "" = any target
	// Targets, when not nil, limits the entries to these targets (empty:
	// none at all)
	Targets []string
	Before  string // a Cursor: only entries older than that one
	Limit   int
}

// RecentAudit returns the newest audit entries whose action is one of actions,
// newest first.
func (s *Store) RecentAudit(ctx context.Context, actions []string, limit int) ([]AuditEntry, error) {
	return s.QueryAudit(ctx, AuditQuery{Actions: actions, Limit: limit})
}

// parseCursor reads "<unix seconds>.<rowid>".
func parseCursor(c string) (at, row int64, err error) {
	a, b, ok := strings.Cut(c, ".")
	if !ok {
		return 0, 0, fmt.Errorf("bad cursor %q", c)
	}
	if at, err = strconv.ParseInt(a, 10, 64); err == nil {
		row, err = strconv.ParseInt(b, 10, 64)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("bad cursor %q", c)
	}
	return at, row, nil
}

// ValidAuditCursor reports whether c is a cursor QueryAudit accepts.
func ValidAuditCursor(c string) bool {
	_, _, err := parseCursor(c)
	return err == nil
}

// QueryAudit returns audit entries matching q, newest first (by time, then by
// insertion order, so paging with Before is stable within one second).
func (s *Store) QueryAudit(ctx context.Context, q AuditQuery) ([]AuditEntry, error) {
	if len(q.Actions) == 0 && len(q.ActionPrefixes) == 0 || q.Limit <= 0 {
		return nil, nil
	}
	args := make([]any, 0, len(q.Actions)+2*len(q.ActionPrefixes)+5)
	var or []string
	if len(q.Actions) > 0 {
		for _, a := range q.Actions {
			args = append(args, a)
		}
		or = append(or, `a.action IN (?`+strings.Repeat(", ?", len(q.Actions)-1)+`)`)
	}
	for _, p := range q.ActionPrefixes {
		if p == "" {
			or = append(or, `1`)
			continue
		}
		// substr, not LIKE: action names contain "_", a LIKE wildcard
		or = append(or, `substr(a.action, 1, ?) = ?`)
		args = append(args, len(p), p)
	}
	where := `(` + strings.Join(or, ` OR `) + `)`
	if q.Target != "" {
		where += ` AND a.target = ?`
		args = append(args, q.Target)
	}
	if q.Targets != nil {
		if len(q.Targets) == 0 {
			return []AuditEntry{}, nil
		}
		where += ` AND a.target IN (?` + strings.Repeat(", ?", len(q.Targets)-1) + `)`
		for _, t := range q.Targets {
			args = append(args, t)
		}
	}
	if q.Before != "" {
		at, row, err := parseCursor(q.Before)
		if err != nil {
			return nil, err
		}
		where += ` AND (a.at < ? OR (a.at = ? AND a.rowid < ?))`
		args = append(args, at, at, row)
	}
	args = append(args, q.Limit)
	rows, err := s.db.QueryContext(ctx, `SELECT a.rowid, a.at, COALESCE(a.user_id, ''), COALESCE(NULLIF(u.display_name, ''), u.username, ''), a.action, a.target, a.detail, a.via
		FROM audit_log a LEFT JOIN users u ON u.id = a.user_id
		WHERE `+where+`
		ORDER BY a.at DESC, a.rowid DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at, row int64
		if err := rows.Scan(&row, &at, &e.UserID, &e.UserName, &e.Action, &e.Target, &e.Detail, &e.Via); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0).UTC()
		e.UserName = actorName(e.UserName, e.Via)
		e.Cursor = strconv.FormatInt(at, 10) + "." + strconv.FormatInt(row, 10)
		out = append(out, e)
	}
	return out, rows.Err()
}
