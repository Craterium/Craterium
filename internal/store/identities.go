package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Identity providers.
const (
	ProviderOIDC = "oidc"
	ProviderLDAP = "ldap"
)

// Identity links a user to an account on an identity server (OIDC or LDAP).
type Identity struct {
	ID       string `json:"id"`
	UserID   string `json:"user_id"`
	Provider string `json:"provider"`
	Issuer   string `json:"issuer"`
	Subject  string `json:"subject"`
	// last values the identity server sent; for display only
	Username    string     `json:"username"`
	Email       string     `json:"email"`
	CreatedAt   time.Time  `json:"created_at"`
	LastLoginAt *time.Time `json:"last_login_at"`
}

const identityCols = `id, user_id, provider, issuer, subject, username, email, created_at, last_login_at`

func scanIdentity(row interface{ Scan(...any) error }) (*Identity, error) {
	var i Identity
	var created int64
	var last sql.NullInt64
	err := row.Scan(&i.ID, &i.UserID, &i.Provider, &i.Issuer, &i.Subject, &i.Username, &i.Email, &created, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	i.CreatedAt = time.Unix(created, 0).UTC()
	i.LastLoginAt = nullTime(last)
	return &i, nil
}

// IdentityBySubject finds the identity an identity server's answer names.
func (s *Store) IdentityBySubject(ctx context.Context, provider, issuer, subject string) (*Identity, error) {
	return scanIdentity(s.db.QueryRowContext(ctx, `SELECT `+identityCols+` FROM user_identities
		WHERE provider = ? AND issuer = ? AND subject = ?`, provider, issuer, subject))
}

// Identities lists a user's identities ("" = everyone's), oldest first.
func (s *Store) Identities(ctx context.Context, userID string) ([]*Identity, error) {
	q := `SELECT ` + identityCols + ` FROM user_identities`
	var args []any
	if userID != "" {
		q += ` WHERE user_id = ?`
		args = append(args, userID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Identity{}
	for rows.Next() {
		i, err := scanIdentity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// LinkIdentity stores a new identity. ErrConflict: the identity is linked to
// someone already, or the user has one for this issuer.
func (s *Store) LinkIdentity(ctx context.Context, i *Identity) error {
	if i.ID == "" {
		i.ID = NewID()
	}
	if i.CreatedAt.IsZero() {
		i.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO user_identities (id, user_id, provider, issuer, subject, username, email, created_at, last_login_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, i.ID, i.UserID, i.Provider, i.Issuer, i.Subject, i.Username, i.Email, i.CreatedAt.Unix(), unixOrNil(i.LastLoginAt))
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// TouchIdentity records a sign-in and the names the identity server sent.
func (s *Store) TouchIdentity(ctx context.Context, id, username, email string) error {
	return s.execOne(ctx, `UPDATE user_identities SET username = ?, email = ?, last_login_at = ? WHERE id = ?`, username, email, now(), id)
}

// UnlinkIdentity removes one of a user's identities.
func (s *Store) UnlinkIdentity(ctx context.Context, userID, id string) error {
	return s.execOne(ctx, `DELETE FROM user_identities WHERE id = ? AND user_id = ?`, id, userID)
}

// CreateSSOUser creates a user and links the identity in one transaction (a
// user without a password, who signs in through the identity server).
func (s *Store) CreateSSOUser(ctx context.Context, u *User, i *Identity) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.createUser(ctx, tx, u); err != nil {
		return err
	}
	i.UserID = u.ID
	if i.ID == "" {
		i.ID = NewID()
	}
	if i.CreatedAt.IsZero() {
		i.CreatedAt = time.Now().UTC()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO user_identities (id, user_id, provider, issuer, subject, username, email, created_at, last_login_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, i.ID, i.UserID, i.Provider, i.Issuer, i.Subject, i.Username, i.Email, i.CreatedAt.Unix(), unixOrNil(i.LastLoginAt))
	if isUnique(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ---- invitations ----

// SSOInvite returns the invitation of a user ("" = none).
func (s *Store) SSOInvite(ctx context.Context, userID string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM user_sso_invites WHERE user_id = ?`, userID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SSOInvites maps user ids to their invitation.
func (s *Store) SSOInvites(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, value FROM user_sso_invites`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, v string
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// SetSSOInvite invites a user ("" removes the invitation). ErrConflict: another
// user has this value.
func (s *Store) SetSSOInvite(ctx context.Context, userID, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM user_sso_invites WHERE user_id = ?`, userID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO user_sso_invites (user_id, value, created_at) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET value = excluded.value, created_at = excluded.created_at`, userID, value, now())
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// ClaimSSOInvite links i to the user invited under one of values (verified
// email, username), removing the invitation in the same transaction, so an
// invitation is used once. ErrNotFound: no invitation matches.
func (s *Store) ClaimSSOInvite(ctx context.Context, values []string, i *Identity) (*User, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var userID string
	for _, v := range values {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		err = tx.QueryRowContext(ctx, `SELECT user_id FROM user_sso_invites WHERE value = ?`, v).Scan(&userID)
		if err == nil {
			break
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if userID == "" {
		return nil, ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_sso_invites WHERE user_id = ?`, userID); err != nil {
		return nil, err
	}
	i.UserID = userID
	if i.ID == "" {
		i.ID = NewID()
	}
	if i.CreatedAt.IsZero() {
		i.CreatedAt = time.Now().UTC()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO user_identities (id, user_id, provider, issuer, subject, username, email, created_at, last_login_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, i.ID, i.UserID, i.Provider, i.Issuer, i.Subject, i.Username, i.Email, i.CreatedAt.Unix(), unixOrNil(i.LastLoginAt))
	if isUnique(err) {
		return nil, ErrConflict
	}
	if err != nil {
		return nil, err
	}
	u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, userID))
	if err != nil {
		return nil, err
	}
	return u, tx.Commit()
}

// CountAdminsWithLocalSignIn counts admins who can sign in without an
// identity server: with a password or a passkey.
func (s *Store) CountAdminsWithLocalSignIn(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users u WHERE u.role = 'admin'
		AND (u.password_hash != '' OR EXISTS (SELECT 1 FROM passkeys p WHERE p.user_id = u.id))`).Scan(&n)
	return n, err
}
