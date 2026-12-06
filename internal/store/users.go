package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"
)

// Roles. Admins manage the instance, operators manage servers they are members of,
// viewers can only look.
const (
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	RoleViewer   = "viewer"
)

func ValidRole(r string) bool { return r == RoleAdmin || r == RoleOperator || r == RoleViewer }

type User struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	// Restricted users see only the servers they are assigned to (a grant);
	// their role's rights apply on those servers only. Never set on admins.
	Restricted     bool      `json:"restricted"`
	PasswordHash   string    `json:"-"`
	WebAuthnHandle []byte    `json:"-"`
	TOTPSecret     string    `json:"-"`
	TOTPLastStep   int64     `json:"-"`
	CreatedAt      time.Time `json:"created_at"`
}

func (u *User) TOTPEnabled() bool { return u.TOTPSecret != "" }

const userCols = `id, username, display_name, role, restricted, password_hash, webauthn_handle, COALESCE(totp_secret, ''), totp_last_step, created_at`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var created int64
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.Restricted, &u.PasswordHash, &u.WebAuthnHandle, &u.TOTPSecret, &u.TOTPLastStep, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.CreatedAt = time.Unix(created, 0).UTC()
	return &u, nil
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// NewUser fills in id and WebAuthn handle.
func NewUser(username, displayName, role, passwordHash string) *User {
	h := make([]byte, 32)
	rand.Read(h)
	return &User{ID: NewID(), Username: username, DisplayName: displayName, Role: role, PasswordHash: passwordHash, WebAuthnHandle: h, CreatedAt: time.Now().UTC()}
}

func (s *Store) CreateUser(ctx context.Context, u *User) error {
	return s.createUser(ctx, s.db, u)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Store) createUser(ctx context.Context, db execer, u *User) error {
	t := u.CreatedAt.Unix()
	_, err := db.ExecContext(ctx, `INSERT INTO users (id, username, display_name, password_hash, role, restricted, webauthn_handle, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, u.ID, u.Username, u.DisplayName, u.PasswordHash, u.Role, u.Restricted, u.WebAuthnHandle, t, t)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// CreateFirstAdmin creates the initial admin and saves settings in one transaction.
// It fails with ErrConflict if any user already exists, so setup cannot run twice.
func (s *Store) CreateFirstAdmin(ctx context.Context, u *User, settings map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrConflict
	}
	if err := s.createUser(ctx, tx, u); err != nil {
		return err
	}
	if err := setSettingsTx(ctx, tx, settings); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UserByID(ctx context.Context, id string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (s *Store) UserByUsername(ctx context.Context, username string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username = ? COLLATE NOCASE`, username))
}

func (s *Store) UserByWebAuthnHandle(ctx context.Context, h []byte) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE webauthn_handle = ?`, h))
}

func (s *Store) ListUsers(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpdateUserRole sets the role and whether the user is restricted to their
// assigned servers.
func (s *Store) UpdateUserRole(ctx context.Context, id, role string, restricted bool) error {
	return s.execOne(ctx, `UPDATE users SET role = ?, restricted = ?, updated_at = ? WHERE id = ?`, role, restricted, now(), id)
}

func (s *Store) UpdatePassword(ctx context.Context, id, hash string) error {
	return s.execOne(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`, hash, now(), id)
}

func (s *Store) SetTOTP(ctx context.Context, id, secret string, lastStep int64) error {
	var sec any
	if secret != "" {
		sec = secret
	}
	return s.execOne(ctx, `UPDATE users SET totp_secret = ?, totp_last_step = ?, updated_at = ? WHERE id = ?`, sec, lastStep, now(), id)
}

// UseTOTPStep records step as used. It returns false if step is not newer than the
// last used one, which blocks replaying a code within its validity window.
func (s *Store) UseTOTPStep(ctx context.Context, id string, step int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?`, step, id, step)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) DeleteUser(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM users WHERE id = ?`, id)
}

func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&n)
	return n, err
}

func (s *Store) execOne(ctx context.Context, q string, args ...any) error {
	res, err := s.db.ExecContext(ctx, q, args...)
	if isUnique(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
