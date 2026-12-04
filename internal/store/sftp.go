package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SFTPAccount is the SFTP login of one server (migration 00013).
type SFTPAccount struct {
	ServerID     string
	Username     string
	PasswordHash string // argon2id; "" = no password login
	// AuthorizedKeys holds OpenSSH public keys, one per line.
	AuthorizedKeys string
	Enabled        bool
	// ManagedBy is the user who turned SFTP on or last changed the
	// credentials ("" when that user was deleted).
	ManagedBy string
	// Version changes with every update, so sessions opened before can be told apart.
	Version   int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

const sftpCols = `server_id, username, password_hash, authorized_keys, enabled, managed_by, version, created_at, updated_at`

func scanSFTP(row interface{ Scan(...any) error }) (*SFTPAccount, error) {
	var a SFTPAccount
	var by sql.NullString
	var created, updated int64
	err := row.Scan(&a.ServerID, &a.Username, &a.PasswordHash, &a.AuthorizedKeys, &a.Enabled, &by, &a.Version, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.ManagedBy = by.String
	a.CreatedAt = time.Unix(created, 0).UTC()
	a.UpdatedAt = time.Unix(updated, 0).UTC()
	return &a, nil
}

// SFTPAccount returns a server's SFTP login, or ErrNotFound.
func (s *Store) SFTPAccount(ctx context.Context, serverID string) (*SFTPAccount, error) {
	return scanSFTP(s.db.QueryRowContext(ctx, `SELECT `+sftpCols+` FROM sftp_accounts WHERE server_id = ?`, serverID))
}

// SFTPAccountByUsername finds a login by its username, or ErrNotFound.
func (s *Store) SFTPAccountByUsername(ctx context.Context, username string) (*SFTPAccount, error) {
	return scanSFTP(s.db.QueryRowContext(ctx, `SELECT `+sftpCols+` FROM sftp_accounts WHERE username = ?`, username))
}

// SaveSFTPAccount creates or replaces a server's login and bumps its
// Version. A username taken by another server is ErrConflict.
func (s *Store) SaveSFTPAccount(ctx context.Context, a *SFTPAccount) error {
	now := time.Now().UTC()
	var by any
	if a.ManagedBy != "" {
		by = a.ManagedBy
	}
	row := s.db.QueryRowContext(ctx, `INSERT INTO sftp_accounts (`+sftpCols+`) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT (server_id) DO UPDATE SET username = excluded.username, password_hash = excluded.password_hash,
			authorized_keys = excluded.authorized_keys, enabled = excluded.enabled, managed_by = excluded.managed_by,
			version = sftp_accounts.version + 1, updated_at = excluded.updated_at
		RETURNING version, created_at`,
		a.ServerID, a.Username, a.PasswordHash, a.AuthorizedKeys, a.Enabled, by, now.Unix(), now.Unix())
	var created int64
	if err := row.Scan(&a.Version, &created); err != nil {
		if isUnique(err) {
			return ErrConflict
		}
		return err
	}
	a.CreatedAt = time.Unix(created, 0).UTC()
	a.UpdatedAt = now
	return nil
}
