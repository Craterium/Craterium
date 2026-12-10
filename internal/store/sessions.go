package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Session struct {
	TokenHash  []byte
	UserID     string
	MFAPending bool
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	UserAgent  string
	IP         string
	// Method is how it was signed in: password, passkey, oidc, ldap ("" for
	// setup and dev sign-ins). A pending second factor keeps it.
	Method string
}

func (s *Store) CreateSession(ctx context.Context, ss *Session) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, mfa_pending, created_at, last_seen_at, expires_at, user_agent, ip, method)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ss.TokenHash, ss.UserID, ss.MFAPending, ss.CreatedAt.Unix(), ss.LastSeenAt.Unix(), ss.ExpiresAt.Unix(), ss.UserAgent, ss.IP, ss.Method)
	return err
}

// SessionByHash returns a non-expired session.
func (s *Store) SessionByHash(ctx context.Context, h []byte) (*Session, error) {
	var ss Session
	var created, seen, exp int64
	err := s.db.QueryRowContext(ctx, `SELECT token_hash, user_id, mfa_pending, created_at, last_seen_at, expires_at, user_agent, ip, method
		FROM sessions WHERE token_hash = ? AND expires_at > ?`, h, now()).
		Scan(&ss.TokenHash, &ss.UserID, &ss.MFAPending, &created, &seen, &exp, &ss.UserAgent, &ss.IP, &ss.Method)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	ss.CreatedAt, ss.LastSeenAt, ss.ExpiresAt = time.Unix(created, 0), time.Unix(seen, 0), time.Unix(exp, 0)
	return &ss, nil
}

// TouchSession slides the expiry forward.
func (s *Store) TouchSession(ctx context.Context, h []byte, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ?, expires_at = ? WHERE token_hash = ?`, now(), expires.Unix(), h)
	return err
}

func (s *Store) CompleteMFA(ctx context.Context, h []byte) error {
	return s.execOne(ctx, `UPDATE sessions SET mfa_pending = 0 WHERE token_hash = ?`, h)
}

func (s *Store) DeleteSession(ctx context.Context, h []byte) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, h)
	return err
}

// DeleteUserSessions logs a user out everywhere except the session keep (may be nil).
func (s *Store) DeleteUserSessions(ctx context.Context, userID string, keep []byte) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, userID, keep)
	return err
}

func (s *Store) PurgeExpiredSessions(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
