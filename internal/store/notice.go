package store

import (
	"context"
	"database/sql"
	"errors"
)

// SecurityNotice returns the message a user sees after signing in ("" = none).
func (s *Store) SecurityNotice(ctx context.Context, userID string) (string, error) {
	var n string
	err := s.db.QueryRowContext(ctx, `SELECT security_notice FROM users WHERE id = ?`, userID).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return n, err
}

// SetSecurityNotice sets (or with "" clears) the message a user sees after
// signing in.
func (s *Store) SetSecurityNotice(ctx context.Context, userID, notice string) error {
	return s.execOne(ctx, `UPDATE users SET security_notice = ? WHERE id = ?`, notice, userID)
}

// ResetTOTP turns a user's authenticator app off and leaves notice for them,
// in one step (an admin reset for a lost phone).
func (s *Store) ResetTOTP(ctx context.Context, userID, notice string) error {
	return s.execOne(ctx, `UPDATE users SET totp_secret = NULL, totp_last_step = 0, security_notice = ?, updated_at = ? WHERE id = ?`,
		notice, now(), userID)
}

// DeleteAllUserSessions signs a user out everywhere.
func (s *Store) DeleteAllUserSessions(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}
