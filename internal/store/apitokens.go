package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// Token scopes. A token never has more rights than its user: read keeps only
// RightView and RightFilesRead of them, full keeps them all.
const (
	ScopeRead = "read"
	ScopeFull = "full"
)

// readRights are what a read-only token keeps of its user's rights.
var readRights = []string{RightView, RightFilesRead}

// APIToken is a personal access token. The secret itself is never stored.
type APIToken struct {
	ID     string `json:"id"`
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	// Prefix is the start of the token, to recognise it ("crt_AbC123").
	Prefix    string `json:"prefix"`
	TokenHash []byte `json:"-"`
	Scope     string `json:"scope"`
	// Servers limits the token to these servers; empty = every server.
	Servers    []string   `json:"servers"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
}

// Expired reports whether the token's expiry has passed.
func (t *APIToken) Expired(now time.Time) bool {
	return t.ExpiresAt != nil && !now.Before(*t.ExpiresAt)
}

// ReadOnly reports whether the token only reads.
func (t *APIToken) ReadOnly() bool { return t.Scope != ScopeFull }

// AllowsServer reports whether the token may be used on server id at all.
func (t *APIToken) AllowsServer(id string) bool {
	return len(t.Servers) == 0 || slices.Contains(t.Servers, id)
}

// Allows reports whether the token lets its user use right on server id. It
// only narrows: the user must have the right as well.
func (t *APIToken) Allows(serverID, right string) bool {
	if !t.AllowsServer(serverID) {
		return false
	}
	return !t.ReadOnly() || slices.Contains(readRights, right)
}

const tokenCols = `id, user_id, name, prefix, token_hash, scope, servers, created_at, last_used_at, expires_at`

func scanToken(row interface{ Scan(...any) error }) (*APIToken, error) {
	var t APIToken
	var servers string
	var created int64
	var used, exp sql.NullInt64
	err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &t.TokenHash, &t.Scope, &servers, &created, &used, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.Servers = []string{}
	if servers != "" {
		t.Servers = strings.Split(servers, ",")
	}
	t.CreatedAt = time.Unix(created, 0).UTC()
	if used.Valid {
		at := time.Unix(used.Int64, 0).UTC()
		t.LastUsedAt = &at
	}
	if exp.Valid {
		at := time.Unix(exp.Int64, 0).UTC()
		t.ExpiresAt = &at
	}
	return &t, nil
}

// CreateAPIToken stores t, filling in its id and creation time.
func (s *Store) CreateAPIToken(ctx context.Context, t *APIToken) error {
	t.ID = NewID()
	t.CreatedAt = time.Now().UTC().Truncate(time.Second)
	if t.Servers == nil {
		t.Servers = []string{}
	}
	var exp any
	if t.ExpiresAt != nil {
		exp = t.ExpiresAt.Unix()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens (`+tokenCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)`,
		t.ID, t.UserID, t.Name, t.Prefix, t.TokenHash, t.Scope, strings.Join(t.Servers, ","), t.CreatedAt.Unix(), exp)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// APITokenByHash returns the token with this hash, expired or not.
func (s *Store) APITokenByHash(ctx context.Context, hash []byte) (*APIToken, error) {
	return scanToken(s.db.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE token_hash = ?`, hash))
}

// APIToken returns one token by id.
func (s *Store) APIToken(ctx context.Context, id string) (*APIToken, error) {
	return scanToken(s.db.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE id = ?`, id))
}

// APITokens lists the tokens of a user ("" = everyone's), newest first.
func (s *Store) APITokens(ctx context.Context, userID string) ([]*APIToken, error) {
	q := `SELECT ` + tokenCols + ` FROM api_tokens`
	var args []any
	if userID != "" {
		q += ` WHERE user_id = ?`
		args = append(args, userID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at DESC, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*APIToken{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountAPITokens counts a user's tokens.
func (s *Store) CountAPITokens(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}

// TouchAPIToken records that the token was used now.
func (s *Store) TouchAPIToken(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, now(), id)
	return err
}

// DeleteAPIToken revokes a token.
func (s *Store) DeleteAPIToken(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM api_tokens WHERE id = ?`, id)
}

// ---- audit: how an action was done ----

type auditViaKey struct{}

// WithAuditVia marks every audit entry written with ctx as done via, e.g.
// "token Backup bot" for a request authenticated with an API token.
func WithAuditVia(ctx context.Context, via string) context.Context {
	return context.WithValue(ctx, auditViaKey{}, via)
}

func auditVia(ctx context.Context) string {
	v, _ := ctx.Value(auditViaKey{}).(string)
	return v
}

// actorName is the user's name with how they acted, e.g. "Alice (token CI)".
func actorName(name, via string) string {
	if name == "" {
		// no local user: another panel through a share ("share Friends (Panel B, Alice)")
		return via
	}
	if via == "" {
		return name
	}
	return name + " (" + via + ")"
}
